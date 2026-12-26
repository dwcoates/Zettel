package heldingress

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/workspacestate"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/changesignal"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/heldsubmit"
	"zettel/daemon/internal/hostshortage"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/prompthandler"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/recordlock"
	"zettel/daemon/internal/resolve/holds"
	"zettel/logging/clock/clocktest"
	"zettel/logging/kernelevent"
)

func TestNewRefusesAMissingCollaborator(t *testing.T) {
	full := func() Deps {
		w := newWorld(t)
		return Deps{
			Dir:             w.dir,
			WorkspaceByDir:  w.ingressLookup(),
			Prompts:         w.handler,
			Pending:         w.pending,
			PublishHost:     func(ids.WorkspaceID) {},
			Serves:          func() bool { return true },
			ServesWorkspace: func(ids.WorkspaceID) bool { return true },
			IntakeChanged:   func() <-chan struct{} { return nil },
			ServingChanged:  func() <-chan struct{} { return nil },
			FleetChanges:    func(context.Context) (<-chan struct{}, func()) { return nil, func() {} },
			Log:             w.log,
		}
	}
	if _, err := New(full()); err != nil {
		t.Fatalf("New with every collaborator = %v, want none missing", err)
	}
	tests := []struct {
		name   string
		mutate func(*Deps)
	}{
		{name: "no directory", mutate: func(d *Deps) { d.Dir = "" }},
		{name: "no workspace lookup", mutate: func(d *Deps) { d.WorkspaceByDir = nil }},
		{name: "no prompt submission", mutate: func(d *Deps) { d.Prompts = nil }},
		{name: "no held section", mutate: func(d *Deps) { d.Pending = nil }},
		{name: "no host publisher", mutate: func(d *Deps) { d.PublishHost = nil }},
		{name: "no log surfaces", mutate: func(d *Deps) { d.Log = nil }},
		{name: "no serving answer", mutate: func(d *Deps) { d.Serves = nil }},
		{name: "no workspace serving answer", mutate: func(d *Deps) { d.ServesWorkspace = nil }},
		{name: "no change signal of the serving answer", mutate: func(d *Deps) { d.ServingChanged = nil }},
		{name: "no change signal of the intake", mutate: func(d *Deps) { d.IntakeChanged = nil }},
		{name: "no change signal of the fleet", mutate: func(d *Deps) { d.FleetChanges = nil }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			deps := full()
			tc.mutate(&deps)

			// Act
			_, err := New(deps)

			// Assert
			if err == nil {
				t.Fatalf("New(%s) = nil error, want a refusal", tc.name)
			}
		})
	}
}

func TestSweepIngestsEveryEntryInNameOrderUnderItsOwnKeyAndOrigin(t *testing.T) {
	// Arrange
	w := newWorld(t)
	w.write("held_20260928T120002_b.json", "/work/one", "k-2", "second")
	w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")

	// Act
	w.sweep(w.ingress())

	// Assert
	if got := w.keys(); !reflect.DeepEqual(got, []string{"k-1", "k-2"}) {
		t.Fatalf("submitted keys = %v, want the name order [k-1 k-2]", got)
	}
	for _, c := range w.handler.calls {
		if c.WS != "ws-one" || c.Origin != conversationv1.PromptOrigin_PROMPT_ORIGIN_USER_SENT {
			t.Fatalf("submission = %+v, want ws-one under the written origin", c)
		}
	}
	if left := w.entries(); len(left) != 0 {
		t.Fatalf("entries left = %v, want every ingested entry removed", left)
	}
	if got := len(w.records("info", opIngest)); got != 2 {
		t.Fatalf("INFO %s records = %d, want one per ingested entry", opIngest, got)
	}
}

func TestSweepPublishesTheHostOnlyAfterTheEntryIsRemoved(t *testing.T) {
	// Arrange
	w := newWorld(t)
	w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")

	// Act
	w.sweep(w.ingress())

	// Assert
	if !reflect.DeepEqual(w.published, []ids.WorkspaceID{"ws-one"}) {
		t.Fatalf("published = %v, want ws-one once", w.published)
	}
	if w.publishedSaw[0] != 0 {
		t.Fatalf("entries present at the publish = %d, want 0 (the removal precedes the push)", w.publishedSaw[0])
	}
}

func TestSweepRecordsAnAnsweredEntryOnlyOnceItIsRemoved(t *testing.T) {
	tests := []struct {
		name      string
		accepted  bool
		operation string
	}{
		{name: "an ingested entry", operation: opIngest},
		{name: "a deduplicated entry", accepted: true, operation: opDedupe},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the removal notes how many answer records already stand.
			w := newWorld(t)
			w.handler.accepted["k-1"] = tt.accepted
			w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")
			recordedAtRemoval := -1
			w.remove = func(path string) error {
				recordedAtRemoval = len(w.records("info", tt.operation))
				return removeFile(path)
			}

			// Act
			w.sweep(w.ingress())

			// Assert: a reader waiting on the record finds the entry gone.
			if recordedAtRemoval != 0 {
				t.Fatalf("INFO %s records at the removal = %d, want 0 (the record follows the removal)", tt.operation, recordedAtRemoval)
			}
			if got := len(w.records("info", tt.operation)); got != 1 {
				t.Fatalf("INFO %s records = %d, want 1", tt.operation, got)
			}
		})
	}
}

func TestSweepDoesNotDeliverAPromptTheDaemonAlreadyAcceptedUnderItsKey(t *testing.T) {
	// Arrange: the SubmitPrompt the client gave up on DID land.
	w := newWorld(t)
	w.handler.accepted["k-landed"] = true
	w.write("held_20260928T120001_a.json", "/work/one", "k-landed", "already in")

	// Act
	w.sweep(w.ingress())

	// Assert
	if got := w.handler.delivered("k-landed"); got != 0 {
		t.Fatalf("deliveries = %d, want 0 (the earlier acceptance stands)", got)
	}
	if left := w.entries(); len(left) != 0 {
		t.Fatalf("entries left = %v, want the answered entry removed", left)
	}
	if got := len(w.records("info", opDedupe)); got != 1 {
		t.Fatalf("INFO %s records = %d, want 1", opDedupe, got)
	}
}

func TestACrashBetweenTheAcceptanceAndTheRemovalNeitherLosesNorDuplicates(t *testing.T) {
	// Arrange: the first daemon accepts the prompt and dies before its file
	// is removed -- the removal never happens.
	w := newWorld(t)
	w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")
	w.remove = func(string) error { return errors.New("the process died here") }
	w.sweep(w.ingress())

	// Act: a restarted daemon sweeps the same directory against the same
	// durable claim.
	w.remove = nil
	w.sweep(w.ingress())

	// Assert
	if got := w.handler.delivered("k-1"); got != 1 {
		t.Fatalf("deliveries = %d, want exactly 1", got)
	}
	if left := w.entries(); len(left) != 0 {
		t.Fatalf("entries left = %v, want the entry removed by the restart", left)
	}
}

func TestACrashBeforeTheSubmissionLeavesTheEntryForTheNextSweep(t *testing.T) {
	// Arrange: the sweep is cut off before it reaches the entry.
	w := newWorld(t)
	w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := w.ingress().Sweep(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled Sweep = %v, want context.Canceled", err)
	}

	// Act
	w.sweep(w.ingress())

	// Assert
	if got := w.handler.delivered("k-1"); got != 1 {
		t.Fatalf("deliveries = %d, want exactly 1", got)
	}
	if left := w.entries(); len(left) != 0 {
		t.Fatalf("entries left = %v, want none", left)
	}
}

func TestARefusedEntryStaysAndHoldsBackItsWorkspacesLaterEntries(t *testing.T) {
	// Arrange
	w := newWorld(t)
	w.handler.refuse["k-1"] = promptqueue.ErrMerging
	w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")
	w.write("held_20260928T120002_b.json", "/work/one", "k-2", "second")
	w.write("held_20260928T120003_c.json", "/work/two", "k-3", "elsewhere")

	// Act
	w.sweep(w.ingress())

	// Assert
	if got := w.keys(); !reflect.DeepEqual(got, []string{"k-1", "k-3"}) {
		t.Fatalf("submitted keys = %v, want k-1 (refused) and k-3 (another workspace), never k-2 ahead of k-1", got)
	}
	if left := len(w.entries()); left != 2 {
		t.Fatalf("entries left = %d, want the refused entry and the one behind it", left)
	}
}

// A SUBMISSION THAT NEVER ANSWERS ENDS AT ITS BOUND (2026-10-20: a re-driven
// /compact waited with no end, holding its workspace's one shim call and every
// sweep after it).
func TestASubmissionThatNeverAnswersEndsAtItsBoundAndStays(t *testing.T) {
	// Arrange
	w := newWorld(t)
	w.submitBound = time.Millisecond
	w.handler.hang["k-1"] = true
	w.write("held_20260928T120001_a.json", "/work/one", "k-1", "/compact")
	w.write("held_20260928T120002_b.json", "/work/two", "k-2", "elsewhere")

	// Act
	w.sweep(w.ingress())

	// Assert
	if got := w.keys(); !reflect.DeepEqual(got, []string{"k-1", "k-2"}) {
		t.Fatalf("submitted keys = %v, want the hung k-1 ended and k-2 of another workspace after it", got)
	}
	if left := len(w.entries()); left != 1 {
		t.Fatalf("entries left = %d, want the hung entry kept for a later sweep", left)
	}
}

func TestARefusalIsRecordedOnceAtInfoAndItsRetriesAtDebug(t *testing.T) {
	tests := []struct {
		name      string
		refusal   error
		wantLevel string
	}{
		{name: "a merge in flight", refusal: promptqueue.ErrMerging, wantLevel: "info"},
		{name: "a cold gate", refusal: &promptqueue.ColdGateRefusal{Detail: "answer the gate"}, wantLevel: "info"},
		{name: "no session", refusal: promptqueue.ErrNoSession, wantLevel: "info"},
		{name: "a move sealed toward another daemon", refusal: fmt.Errorf("session act: %w", bounce.ErrMovedAway), wantLevel: "info"},
		{name: "an unexpected fault", refusal: errors.New("the database is locked"), wantLevel: "error"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			w := newWorld(t)
			w.handler.refuse["k-1"] = tc.refusal
			w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")
			in := w.ingress()

			// Act: the first refusal, then a retry once it is due.
			w.sweep(in)
			w.sweep(in)

			// Assert
			if got := len(w.records(tc.wantLevel, opDefer)); got != 1 {
				t.Fatalf("%s %s records = %d, want exactly 1", tc.wantLevel, opDefer, got)
			}
			if got := len(w.records("debug", opDefer)); got < 1 {
				t.Fatalf("debug %s records = %d, want the retry recorded at debug", opDefer, got)
			}
		})
	}
}

func TestEachRefusalKindAnEntryMeetsIsRecordedOnceAtInfo(t *testing.T) {
	tests := []struct {
		name     string
		refusals []error
		wantInfo int
	}{
		{name: "one standing condition is stated once", refusals: []error{promptqueue.ErrMerging, promptqueue.ErrMerging, promptqueue.ErrMerging}, wantInfo: 1},
		{name: "a condition that changes is stated again", refusals: []error{promptqueue.ErrMerging, &promptqueue.ColdGateRefusal{Detail: "answer the gate"}}, wantInfo: 2},
		{name: "a condition that returns is not stated twice", refusals: []error{promptqueue.ErrMerging, promptqueue.ErrNoSession, promptqueue.ErrMerging}, wantInfo: 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			w := newWorld(t)
			w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")
			in := w.ingress()

			// Act: one sweep per refusal, each once its retry is due.
			for _, refusal := range tc.refusals {
				w.handler.refuse["k-1"] = refusal
				w.sweep(in)
			}

			// Assert
			if got := len(w.records("info", opDefer)); got != tc.wantInfo {
				t.Fatalf("info %s records = %d, want %d", opDefer, got, tc.wantInfo)
			}
		})
	}
}

func TestARefusedEntryIsSubmittedAgainAtTheNextSweep(t *testing.T) {
	// Arrange
	w := newWorld(t)
	w.handler.refuse["k-1"] = promptqueue.ErrMerging
	w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")
	in := w.ingress()
	w.sweep(in)
	delete(w.handler.refuse, "k-1")

	// Act: the very next sweep, with no delay between.
	w.sweep(in)

	// Assert
	if got := w.handler.delivered("k-1"); got != 1 {
		t.Fatalf("deliveries at the next sweep = %d, want 1", got)
	}
}

func TestAnEntryForAnUnregisteredDirectoryWaitsAndIsWarnedOnce(t *testing.T) {
	// Arrange
	w := newWorld(t)
	w.write("held_20260928T120001_a.json", "/work/unknown", "k-1", "first")
	in := w.ingress()

	// Act
	w.sweep(in)
	w.sweep(in)

	// Assert
	if len(w.handler.calls) != 0 {
		t.Fatalf("submissions = %v, want none for an unregistered directory", w.handler.calls)
	}
	if left := len(w.entries()); left != 1 {
		t.Fatalf("entries left = %d, want the entry kept", left)
	}
	if got := len(w.records("warn", opDefer)); got != 1 {
		t.Fatalf("WARN %s records = %d, want exactly 1", opDefer, got)
	}
}

func TestAnUnregisteredDirectoryIsIngestedOnceItIsRegistered(t *testing.T) {
	// Arrange
	w := newWorld(t)
	w.write("held_20260928T120001_a.json", "/work/late", "k-1", "first")
	in := w.ingress()
	w.sweep(in)

	// Act
	w.byDir["/work/late"] = w.byDir["/work/one"]
	w.sweep(in)

	// Assert
	if got := w.handler.delivered("k-1"); got != 1 {
		t.Fatalf("deliveries = %d, want 1 once the workspace is registered", got)
	}
}

func TestAMalformedEntryIsQuarantinedWithAWarning(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "unparseable json", body: `{"version":1`},
		{name: "a version this daemon does not read", body: `{"version":7}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			w := newWorld(t)
			w.writeRaw("held_20260928T120001_a.json", tt.body)

			// Act
			w.sweep(w.ingress())

			// Assert
			if left := len(w.entries()); left != 0 {
				t.Fatalf("entries left = %d, want the malformed one moved aside", left)
			}
			if _, err := os.Stat(filepath.Join(w.dir, "quarantine", "held_20260928T120001_a.json")); err != nil {
				t.Fatalf("quarantined file: %v, want it readable in quarantine/", err)
			}
			if got := len(w.records("warn", opQuarantine)); got != 1 {
				t.Fatalf("WARN %s records = %d, want 1", opQuarantine, got)
			}
			if len(w.handler.calls) != 0 {
				t.Fatalf("submissions = %v, want none for a quarantined entry", w.handler.calls)
			}
		})
	}
}

func TestAQuarantineThatCannotMoveTheEntryIsAnErrorNotAWarning(t *testing.T) {
	// Arrange: a plain file where the quarantine directory belongs.
	w := newWorld(t)
	w.writeRaw("held_20260928T120001_a.json", `{"version":1`)
	if err := os.WriteFile(filepath.Join(w.dir, "quarantine"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	w.sweep(w.ingress())

	// Assert
	if got := len(w.records("warn", opQuarantine)); got != 0 {
		t.Fatalf("WARN %s records = %d, want 0: the entry never moved", opQuarantine, got)
	}
	if got := len(w.records("error", opQuarantine)); got != 1 {
		t.Fatalf("ERROR %s records = %d, want 1", opQuarantine, got)
	}
}

func TestATemporaryFileIsNeverRead(t *testing.T) {
	// Arrange: a producer still writing, under its dot-prefixed temp name.
	w := newWorld(t)
	if err := os.WriteFile(filepath.Join(w.dir, ".held_20260928T120001_a.json.tmp"), []byte(`{"vers`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	w.sweep(w.ingress())

	// Assert
	if len(w.handler.calls) != 0 || len(w.records("warn", opQuarantine)) != 0 {
		t.Fatalf("a temp file was read: calls=%v", w.handler.calls)
	}
}

func TestAFailedRemovalIsAnErrorAndTheNextSweepDedupesIt(t *testing.T) {
	// Arrange
	w := newWorld(t)
	w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")
	w.remove = func(string) error { return errors.New("permission denied") }
	in := w.ingress()

	// Act
	w.sweep(in)

	// Assert
	if got := len(w.records("error", opRemove)); got != 1 {
		t.Fatalf("ERROR %s records = %d, want 1", opRemove, got)
	}
	if got := w.handler.delivered("k-1"); got != 1 {
		t.Fatalf("deliveries = %d, want 1", got)
	}
}

// runWorld is a world whose ingress Run drives, with every signal Run waits
// on in the test's hands.
type runWorld struct {
	*world
	// dir is the ingress directory, which a case may leave unmade.
	dir string
	// calls receives every submission's key, and published every workspace
	// whose host was republished, as they happen.
	calls     chan string
	published chan ids.WorkspaceID
	// refusals is how many submissions of any key are refused before the
	// next is accepted.
	refusals atomic.Int32
	// running, while set, answers every submission that its first try runs.
	running atomic.Pointer[prompthandler.InFlightError]
	serves  atomic.Bool
	// intake is told when the intake's answer changed. unserved is whether
	// ws-one is another daemon's, and serving is told when that changed.
	intake   changesignal.Signal
	unserved atomic.Bool
	serving  servingSignal
	fleet    chan struct{}
	// fleetAcks receives once per fleet change Run acknowledged.
	fleetAcks chan struct{}
	// ackedAtSubmit is how many fleet changes were acked when the latest
	// submission arrived.
	ackedAtSubmit atomic.Int32
	// adjust, when set, changes the ingress before Run starts.
	adjust func(*ingress)
}

// servingSignal is the change signal of what ServesWorkspace answers.
type servingSignal struct {
	changesignal.Signal
	// asked receives once per channel Run took, nil for a test that does not
	// follow them.
	asked chan struct{}
}

func (s *servingSignal) Changed() <-chan struct{} {
	changed := s.Signal.Changed()
	if s.asked != nil {
		s.asked <- struct{}{}
	}
	return changed
}

// adopt makes this daemon serve ws-one and says so.
func (r *runWorld) adopt() {
	r.unserved.Store(false)
	r.serving.Notify()
}

// ackFleet is the fleet change's ack Run calls.
func (r *runWorld) ackFleet() { r.fleetAcks <- struct{}{} }

// runHandler is a submission safe to call from Run's goroutine while the test
// reads: it refuses while refusals stand, then accepts.
type runHandler struct {
	w *runWorld
}

func (h runHandler) SubmitHeld(_ context.Context, p heldsubmit.Prompt) (heldsubmit.Answer, error) {
	key := p.Key
	running := h.w.running.Load()
	h.w.ackedAtSubmit.Store(int32(len(h.w.fleetAcks)))
	h.w.calls <- key
	if running != nil {
		return heldsubmit.Answer{}, running
	}
	if h.w.refusals.Add(-1) >= 0 {
		return heldsubmit.Answer{}, promptqueue.ErrMerging
	}
	return heldsubmit.Answer{Outcome: prompthandler.Outcome{Turn: ids.TurnID("turn-" + key)}}, nil
}

func newRunWorld(t *testing.T, dir string) *runWorld {
	t.Helper()
	r := &runWorld{
		world: newWorld(t), dir: dir,
		calls: make(chan string, 16), published: make(chan ids.WorkspaceID, 16),
		fleet: make(chan struct{}), fleetAcks: make(chan struct{}, 8),
	}
	r.serves.Store(true)
	return r
}

// openIntake makes the daemon serve and says so.
func (r *runWorld) openIntake() {
	r.serves.Store(true)
	r.intake.Notify()
}

// run starts Run, answering its end.
func (r *runWorld) run(t *testing.T) (cancel func(), done <-chan error) {
	t.Helper()
	in, err := New(Deps{
		Dir:             r.dir,
		WorkspaceByDir:  r.ingressLookup(),
		Prompts:         runHandler{w: r},
		Pending:         nopPending{},
		PublishHost:     func(ws ids.WorkspaceID) { r.published <- ws },
		Serves:          r.serves.Load,
		ServesWorkspace: func(ids.WorkspaceID) bool { return !r.unserved.Load() },
		IntakeChanged:   r.intake.Changed,
		ServingChanged:  r.serving.Changed,
		FleetChanges:    func(context.Context) (<-chan struct{}, func()) { return r.fleet, r.ackFleet },
		Log:             r.log,
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.adjust != nil {
		r.adjust(in.(*ingress))
	}
	ctx, stop := context.WithCancel(context.Background())
	ended, finished := make(chan error, 1), make(chan struct{})
	go func() {
		ended <- in.Run(ctx)
		close(finished)
	}()
	t.Cleanup(func() {
		stop()
		select {
		case <-finished:
		case <-time.After(runBound):
			t.Errorf("Run did not end within %v of its context", runBound)
		}
	})
	return stop, ended
}

// writeIn drops one entry into DIR, made if it is missing.
func (r *runWorld) writeIn(t *testing.T, name string) {
	t.Helper()
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r.world.dir = r.dir
	r.write(name, "/work/one", "k-1", "first")
}

// refuseOnce writes one entry the queue refuses the first time. THE SWEEP LOCK
// STANDS BEFORE RUN WATCHES: the first sweep would otherwise make it in the
// watched directory, and that change wakes a second sweep which takes the entry
// before the fleet changes.
func (r *runWorld) refuseOnce(t *testing.T) {
	t.Helper()
	r.refusals.Store(1)
	if err := os.WriteFile(filepath.Join(r.dir, LockName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.writeIn(t, "held_20260928T120001_a.json")
}

// assertFirstWoke fails the test unless WANT is what woke the first sweep after
// the start's.
func (r *runWorld) assertFirstWoke(t *testing.T, want string) {
	t.Helper()
	for _, rec := range r.records("debug", opRun) {
		if woke, _ := rec.Context["woke"].(string); woke != "" {
			if woke != want {
				t.Fatalf("the first change to wake a sweep = %q, want %q", woke, want)
			}
			return
		}
	}
	t.Fatalf("no change woke a sweep, want %q", want)
}

// nopPending is a held section Run's goroutine may call freely.
type nopPending struct{}

func (nopPending) SetIngressPending(ids.WorkspaceID, []holds.IngressEntry) {}
func (nopPending) ClaimIngress(ids.WorkspaceID, string, ids.TurnID)        {}
func (nopPending) DropIngress(ids.WorkspaceID, string)                     {}

// runBound is how long a test waits for one thing Run does: a failure ceiling,
// never a delay a passing test pays. The merge gates ran each of these tests
// whole in 10ms or less (30 days to 2026-12-24), so what a wait has to outlast
// is a loaded host keeping a goroutine from running: 524ms at the longest
// measured (drain's assertStandDownBounded), and this is twice that.
const runBound = time.Second

// await receives from CH, failing the test when WHAT does not come.
func await[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case got := <-ch:
		return got
	case <-time.After(runBound):
		t.Fatalf("%s did not come within %v", what, runBound)
		panic("unreachable")
	}
}

// changeFleet sends one fleet change, failing the test when Run does not take
// it.
func (r *runWorld) changeFleet(t *testing.T) {
	t.Helper()
	select {
	case r.fleet <- struct{}{}:
	case <-time.After(runBound):
		t.Fatalf("Run did not take the fleet change within %v", runBound)
	}
}

func TestRunIngestsAnEntryOnTheChangeThatLetsItIn(t *testing.T) {
	tests := []struct {
		name string
		// unmade leaves the ingress directory unmade until the entry.
		unmade bool
		// before runs before Run starts; after, once Run has started.
		before, after func(t *testing.T, r *runWorld)
	}{
		{name: "an entry on disk before the start is taken by the start's sweep",
			before: func(t *testing.T, r *runWorld) { r.writeIn(t, "held_20260928T120001_a.json") }},
		{name: "an entry written while running is taken on the directory's change",
			after: func(t *testing.T, r *runWorld) { r.writeIn(t, "held_20260928T120001_a.json") }},
		{name: "an entry written into a directory made while running is taken", unmade: true,
			after: func(t *testing.T, r *runWorld) { r.writeIn(t, "held_20260928T120001_a.json") }},
		{name: "an entry left while the daemon did not serve is taken once it does",
			before: func(t *testing.T, r *runWorld) {
				r.serves.Store(false)
				r.writeIn(t, "held_20260928T120001_a.json")
			},
			after: func(_ *testing.T, r *runWorld) { r.openIntake() }},
		{name: "an entry of a workspace not adopted yet is taken once it is",
			before: func(t *testing.T, r *runWorld) {
				r.unserved.Store(true)
				r.writeIn(t, "held_20260928T120001_a.json")
			},
			after: func(_ *testing.T, r *runWorld) { r.adopt() }},
		{name: "an entry the queue refused is taken at the next change of the fleet",
			before: func(t *testing.T, r *runWorld) { r.refuseOnce(t) },
			after: func(t *testing.T, r *runWorld) {
				await(t, r.calls, "the refused submission")
				r.changeFleet(t)
				await(t, r.calls, "the accepted submission")
				r.assertFirstWoke(t, wokeByFleet)
			}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			root := t.TempDir()
			dir := root
			if tc.unmade {
				dir = filepath.Join(root, "held-prompts")
			}
			r := newRunWorld(t, dir)
			if tc.before != nil {
				tc.before(t, r)
			}

			// Act
			r.run(t)
			if tc.after != nil {
				tc.after(t, r)
			}
			got := await(t, r.published, "the entry being taken")

			// Assert
			if got != "ws-one" {
				t.Fatalf("published = %q, want ws-one once its entry was taken", got)
			}
		})
	}
}

func TestRunTakesAFleetChangeWithNothingWaitingAsNoSweep(t *testing.T) {
	// Arrange
	r := newRunWorld(t, t.TempDir())
	r.run(t)

	// Act: a fleet change Run takes (the send completes only once Run has
	// received it), then an entry written.
	r.changeFleet(t)
	r.writeIn(t, "held_20260928T120001_a.json")
	await(t, r.published, "the entry being taken")

	// Assert: every sweep after the start was woken by the directory.
	for _, rec := range r.records("debug", opRun) {
		if woke, _ := rec.Context["woke"].(string); woke != "" && woke != wokeByDir {
			t.Fatalf("a sweep was woken by %q with nothing waiting, want only %q", woke, wokeByDir)
		}
	}
}

// TestRunTakesAServingChangeWithNothingWaitingAsNoSweep: a takeover changes the
// serving once per workspace, and nearly none of them has an entry.
func TestRunTakesAServingChangeWithNothingWaitingAsNoSweep(t *testing.T) {
	// Arrange
	r := newRunWorld(t, t.TempDir())
	r.serving.asked = make(chan struct{}, 16)
	r.run(t)
	<-r.serving.asked // the one Run took before its first sweep

	// Act: a change Run took (it asks for the next one as it does), then an
	// entry written.
	r.serving.Notify()
	<-r.serving.asked
	r.writeIn(t, "held_20260928T120001_a.json")
	<-r.published

	// Assert: every sweep after the start was woken by the directory.
	for _, rec := range r.records("debug", opRun) {
		if woke, _ := rec.Context["woke"].(string); woke != "" && woke != wokeByDir {
			t.Fatalf("a sweep was woken by %q with nothing waiting, want only %q", woke, wokeByDir)
		}
	}
}

func TestRunAcksAFleetChangeWithNothingWaitingAtOnce(t *testing.T) {
	// Arrange
	r := newRunWorld(t, t.TempDir())
	r.run(t)

	// Act
	r.changeFleet(t)

	// Assert
	await(t, r.fleetAcks, "the fleet change's ack")
}

func TestRunAcksAFleetChangeThatWokeASweepOnceTheSweepRan(t *testing.T) {
	// Arrange: an entry the queue refused once.
	r := newRunWorld(t, t.TempDir())
	r.refuseOnce(t)
	r.run(t)
	await(t, r.calls, "the refused submission")

	// Act
	r.changeFleet(t)
	await(t, r.calls, "the sweep the change woke")
	await(t, r.published, "the entry being taken")

	// Assert: the sweep's own submission found the change not yet acked.
	await(t, r.fleetAcks, "the fleet change's ack")
	r.assertFirstWoke(t, wokeByFleet)
	if got := r.ackedAtSubmit.Load(); got != 0 {
		t.Fatalf("fleet changes acked when the woken sweep submitted = %d, want 0: the ack follows the sweep", got)
	}
}

// A SWEEP A SHORTAGE CUT IS TAKEN AGAIN with no change to wake it: a held
// prompt otherwise waited on disk for an unrelated one.
func TestRunTakesASweepAShortageCutAgain(t *testing.T) {
	once := func() func() bool {
		var refused atomic.Bool
		return func() bool { return refused.CompareAndSwap(false, true) }
	}
	tests := []struct {
		name   string
		refuse func(in *ingress)
	}{
		{name: "at the sweep lock", refuse: func(in *ingress) {
			refuse, hold := once(), in.hold
			in.hold = func(path string) (*recordlock.Record, bool, error) {
				if refuse() {
					return nil, false, syscall.ENFILE
				}
				return hold(path)
			}
		}},
		{name: "at the entry's read", refuse: func(in *ingress) {
			refuse, read := once(), in.readFile
			in.readFile = func(path string) ([]byte, error) {
				if refuse() {
					return nil, syscall.EMFILE
				}
				return read(path)
			}
		}},
		{name: "at the workspace's lookup", refuse: func(in *ingress) {
			refuse, byDir := once(), in.deps.WorkspaceByDir
			in.deps.WorkspaceByDir = func(ctx context.Context, dir string) (workspacestate.Workspace, error) {
				if refuse() {
					return workspacestate.Workspace{}, syscall.ENFILE
				}
				return byDir(ctx, dir)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: an entry on disk before the start.
			r := newRunWorld(t, t.TempDir())
			r.writeIn(t, "held_20260928T120001_a.json")
			clk := clocktest.NewFake(t, time.Unix(0, 0))
			r.adjust = func(in *ingress) { in.clock = clk; tt.refuse(in) }
			cancel, done := r.run(t)

			// Act
			waited := clk.NextAsked()
			clk.Advance(waited)
			<-r.published
			cancel()

			// Assert
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("Run = %v, want it to outlive the shortage", err)
			}
			if waited != hostshortage.Backoff(1) || len(r.entries()) != 0 {
				t.Fatalf("waited %v with %d entries left, want the shortage's backoff and none left", waited, len(r.entries()))
			}
		})
	}
}

func TestAQuestionWhoseHandOffFailedIsHandedOverAgainOnlyOnceItsWaitIsOut(t *testing.T) {
	// Arrange: a question whose hand-off fails, and a prompt behind it.
	w := newWorld(t)
	w.handler.refuse["k-1"] = &heldsubmit.HandOffFailedError{Cause: errors.New("git broke")}
	w.write("held_20260928T120001_a.json", "/work/one", "k-1", "why")
	w.write("held_20260928T120002_b.json", "/work/one", "k-2", "second")
	in := w.ingress().(*ingress)
	start := time.Unix(1000, 0)
	clk := clocktest.NewFake(t, start)
	in.clock = clk
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	steps := []struct {
		name string
		at   time.Duration
		// wantTries is how often it was handed over by then, and wantWait the
		// wait a try of this step begins, zero for none.
		wantTries int
		wantWait  time.Duration
	}{
		{name: "the first try", wantTries: 1, wantWait: time.Minute},
		{name: "a change inside the wait", at: time.Minute - 1, wantTries: 1},
		{name: "the wait out", at: time.Minute, wantTries: 2, wantWait: 2 * time.Minute},
		{name: "a change inside the longer wait", at: 3*time.Minute - 1, wantTries: 2},
	}
	seen := 0
	for _, step := range steps {
		// Act
		clk.AdvanceTo(start.Add(step.at))
		if err := in.Sweep(ctx); err != nil {
			t.Fatalf("%s: Sweep: %v", step.name, err)
		}

		// Assert
		if got := w.keys(); len(got) != step.wantTries || slices.Contains(got, "k-2") {
			t.Fatalf("%s: submitted %v, want k-1 %d times and k-2 behind it", step.name, got, step.wantTries)
		}
		var waited time.Duration
		if asked := clk.Asked(); len(asked) > seen {
			waited = asked[seen]
			seen++
		}
		if waited != step.wantWait {
			t.Fatalf("%s: waits %v, want %v", step.name, waited, step.wantWait)
		}
		if got, _ := w.pending.lastSet("ws-one"); len(got) != 2 || got[0].Wait != waitOf(kindHandOff) {
			t.Fatalf("%s: stated %v, want the failure still on its card", step.name, keysAndWaits(got))
		}
	}
}

func TestAFailedHandOffIsPacedWhateverItsCause(t *testing.T) {
	tests := []struct {
		name  string
		cause error
		// paced is false for a hand-off that did not fail but still runs.
		paced bool
	}{
		{name: "the made workspace has no session", cause: promptqueue.ErrNoSession, paced: true},
		{name: "a host shortage", cause: syscall.ENFILE, paced: true},
		{name: "its first try still runs", cause: &prompthandler.InFlightError{Done: make(chan struct{})}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			w := newWorld(t)
			w.handler.refuse["k-1"] = &heldsubmit.HandOffFailedError{Cause: tc.cause}
			w.write("held_20260928T120001_a.json", "/work/one", "k-1", "why")
			in := w.ingress().(*ingress)
			in.clock = clocktest.NewFake(t, time.Unix(1000, 0))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			// Act: a second sweep comes at once.
			first, second := in.Sweep(ctx), in.Sweep(ctx)

			// Assert
			if first != nil || second != nil {
				t.Fatalf("sweeps = %v, %v; want neither cut by the hand-off's failure", first, second)
			}
			if paced := len(w.keys()) == 1; paced != tc.paced {
				t.Fatalf("handed over %d times, want it paced: %v", len(w.keys()), tc.paced)
			}
			if failed := len(w.records("error", opDefer)) == 1; failed != tc.paced {
				t.Fatalf("ERROR %s recorded = %v, want %v", opDefer, failed, tc.paced)
			}
		})
	}
}

func TestAQuestionsWaitOutWakesASweep(t *testing.T) {
	// Arrange
	w := newWorld(t)
	w.handler.refuse["k-1"] = &heldsubmit.HandOffFailedError{Cause: errors.New("git broke")}
	w.write("held_20260928T120001_a.json", "/work/one", "k-1", "why")
	in := w.ingress().(*ingress)
	clk := clocktest.NewFake(t, time.Unix(1000, 0))
	in.clock = clk
	w.sweep(in)

	// Act
	clk.EndNext()

	// Assert: the wake arrives, or the test's own bound fails it.
	<-in.wakes
}

func TestRunEndsWithItsContext(t *testing.T) {
	// Arrange
	r := newRunWorld(t, t.TempDir())
	cancel, done := r.run(t)

	// Act
	cancel()
	err := await(t, done, "the end of Run")

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want context.Canceled", err)
	}
}

func TestRunRefusesAnIngressItCannotWatch(t *testing.T) {
	// Arrange: neither the directory nor its parent exists.
	r := newRunWorld(t, filepath.Join(t.TempDir(), "gone", "held-prompts"))
	_, done := r.run(t)

	// Act
	err := await(t, done, "the end of Run")

	// Assert
	if !errors.Is(err, kernelevent.ErrNothingToWatch) {
		t.Fatalf("Run = %v, want the missing parent refused", err)
	}
	if got := len(r.records("error", opRun)); got != 1 {
		t.Fatalf("ERROR %s records = %d, want 1", opRun, got)
	}
}

// ---- only the daemon that serves takes the intake, one sweep at a time ----

func TestASweepTakesTheIntakeOnlyWhileThisDaemonServes(t *testing.T) {
	tests := []struct {
		name      string
		serves    bool
		wantCalls int
		wantLeft  int
	}{
		{name: "a serving daemon ingests the entry", serves: true, wantCalls: 1, wantLeft: 0},
		{name: "a daemon that does not serve leaves it on disk", serves: false, wantCalls: 0, wantLeft: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			w := newWorld(t)
			w.serves = tc.serves
			w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")

			// Act
			w.sweep(w.ingress())

			// Assert
			if got := len(w.handler.calls); got != tc.wantCalls {
				t.Fatalf("submissions = %d, want %d", got, tc.wantCalls)
			}
			if got := len(w.entries()); got != tc.wantLeft {
				t.Fatalf("entries left = %d, want %d", got, tc.wantLeft)
			}
		})
	}
}

func TestASweepLeavesAnEntryOfAWorkspaceThisDaemonDoesNotServeYet(t *testing.T) {
	tests := []struct {
		name      string
		unserved  bool
		wantCalls int
		wantLeft  int
	}{
		{name: "a served workspace's entry is ingested", wantCalls: 1, wantLeft: 0},
		{name: "an entry of a workspace not adopted yet stays on disk", unserved: true, wantCalls: 0, wantLeft: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the daemon serves the intake either way.
			w := newWorld(t)
			w.unserved = map[ids.WorkspaceID]bool{"ws-one": tc.unserved}
			w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")

			// Act
			w.sweep(w.ingress())

			// Assert
			if got := len(w.handler.calls); got != tc.wantCalls {
				t.Fatalf("submissions = %d, want %d", got, tc.wantCalls)
			}
			if got := len(w.entries()); got != tc.wantLeft {
				t.Fatalf("entries left = %d, want %d", got, tc.wantLeft)
			}
			_, deferred := dlog.FindRecord(w.log.Records(), dlog.RecordQuery{Level: "info", Operation: opDefer, Message: "this daemon does not serve the entry's workspace yet; it waits for the workspace's adoption"})
			if deferred != tc.unserved {
				t.Fatalf("deferral recorded = %v, want %v; records %v", deferred, tc.unserved, w.log.Records())
			}
		})
	}
}

func TestASweepTakesNothingWhileAnotherDaemonHoldsTheSweepLock(t *testing.T) {
	// Arrange: another daemon on this state root is mid-sweep.
	w := newWorld(t)
	w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")
	other, held, err := recordlock.HoldIn(filepath.Join(w.dir, LockName))
	if err != nil || !held {
		t.Fatalf("TryExclusive = (%v, %v), want the lock", held, err)
	}
	t.Cleanup(func() { _ = other.Release() })

	// Act
	w.sweep(w.ingress())

	// Assert
	if len(w.handler.calls) != 0 || len(w.entries()) != 1 {
		t.Fatalf("calls = %v, entries = %d: a sweep under another daemon's lock must take nothing", w.handler.calls, len(w.entries()))
	}
}

func TestASweepReleasesItsLockSoTheNextOneRuns(t *testing.T) {
	// Arrange
	w := newWorld(t)
	in := w.ingress()
	w.sweep(in)
	w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")

	// Act
	w.sweep(in)

	// Assert
	if got := w.handler.delivered("k-1"); got != 1 {
		t.Fatalf("deliveries = %d, want the second sweep to run and ingest the entry", got)
	}
}

func TestASweepOfAMissingDirectoryNeverCreatesIt(t *testing.T) {
	// Arrange: nothing was ever written, so the ingress directory is absent.
	w := newWorld(t)
	w.dir = filepath.Join(w.dir, "held-prompts")

	// Act
	w.sweep(w.ingress())

	// Assert
	if _, err := os.Stat(w.dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat %s = %v, want the sweep to leave the directory absent", w.dir, err)
	}
}

func TestSweepSubmitsAnEntryUnderItsOwnDelivery(t *testing.T) {
	tests := []struct {
		name     string
		delivery string
		want     promptstate.Delivery
	}{
		{name: "an ordinary entry", delivery: "", want: promptstate.DeliveryOrdinary},
		{name: "a deferred entry stays deferred", delivery: "SUBMIT_PROMPT_DELIVERY_DEFERRED", want: promptstate.DeliveryDeferred},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			w := newWorld(t)
			w.writeDelivered("held_20260928T120001_a.json", "/work/one", "k-1", "first", tc.delivery)

			// Act
			w.sweep(w.ingress())

			// Assert
			if len(w.handler.calls) != 1 || w.handler.calls[0].Delivery != tc.want {
				t.Fatalf("submissions = %+v, want one delivered %s", w.handler.calls, tc.want)
			}
		})
	}
}

// keysAndWaits lists ENTRIES' keys and wait kinds, in order.
func keysAndWaits(entries []holds.IngressEntry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, fmt.Sprintf("%s:%d:%s", e.Key, e.Wait.Kind, e.Wait.Detail))
	}
	return out
}

func TestARefusedEntryIsStatedPendingWithWhatItWaitsOn(t *testing.T) {
	tests := []struct {
		name     string
		refusal  error
		wantWait holds.IngressWait
	}{
		{name: "no session", refusal: promptqueue.ErrNoSession, wantWait: holds.IngressWait{Kind: holds.IngressNoSession}},
		{name: "a merge", refusal: promptqueue.ErrMerging, wantWait: holds.IngressWait{Kind: holds.IngressMerge}},
		{name: "a cold gate", refusal: promptqueue.ErrColdGate, wantWait: holds.IngressWait{Kind: holds.IngressColdGate}},
		{name: "a move away", refusal: bounce.ErrMovedAway, wantWait: holds.IngressWait{Kind: holds.IngressMovedAway}},
		{name: "a conversation not readable yet", refusal: fmt.Errorf("%w: no source", heldsubmit.ErrReferenceUnread), wantWait: holds.IngressWait{Kind: holds.IngressAwaitingIntake, Detail: "the conversation it refers to cannot be read yet"}},
		{name: "a chat's first answer", refusal: fmt.Errorf("%w: still going", heldsubmit.ErrAwaitingFirstAnswer), wantWait: holds.IngressWait{Kind: holds.IngressAwaitingIntake, Detail: "waits for the chat's first answer"}},
		{name: "a question its workspace did not take", refusal: &heldsubmit.NotTakenError{Reason: "merging"}, wantWait: holds.IngressWait{Kind: holds.IngressRefused, Detail: "the workspace answering this card's questions did not take it yet, and the daemon keeps trying"}},
		{name: "a fault", refusal: errors.New("boom"), wantWait: holds.IngressWait{Kind: holds.IngressRefused, Detail: "the daemon could not queue this prompt and keeps trying"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			w := newWorld(t)
			w.handler.refuse["k-1"] = tc.refusal
			w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")

			// Act
			w.sweep(w.ingress())

			// Assert
			got, ok := w.pending.lastSet("ws-one")
			if !ok || len(got) != 1 {
				t.Fatalf("stated entries = %+v (stated %v), want the refused entry", got, ok)
			}
			if got[0].Key != "k-1" || got[0].Wait != tc.wantWait {
				t.Fatalf("stated entry = %s, want k-1 waiting on %+v", keysAndWaits(got), tc.wantWait)
			}
		})
	}
}

func TestAPendingEntryCarriesItsSaidAndQueuedAt(t *testing.T) {
	// Arrange
	w := newWorld(t)
	w.handler.refuse["k-1"] = promptqueue.ErrNoSession
	w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")

	// Act
	w.sweep(w.ingress())

	// Assert
	got, _ := w.pending.lastSet("ws-one")
	if len(got) != 1 {
		t.Fatalf("stated entries = %+v, want one", got)
	}
	if text := got[0].Said.GetContent().GetBlocks()[0].GetText().GetText(); text != "first" {
		t.Fatalf("said text = %q, want first", text)
	}
	if want := time.Date(2026, 9, 28, 11, 59, 0, 0, time.UTC); !got[0].QueuedAt.Equal(want) {
		t.Fatalf("queued at = %v, want %v", got[0].QueuedAt, want)
	}
}

func TestAnEntryBehindAWaitingOneIsStatedWaitingBehindIt(t *testing.T) {
	// Arrange
	w := newWorld(t)
	w.handler.refuse["k-1"] = promptqueue.ErrMerging
	w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")
	w.write("held_20260928T120002_b.json", "/work/one", "k-2", "second")

	// Act
	w.sweep(w.ingress())

	// Assert
	got, _ := w.pending.lastSet("ws-one")
	want := []string{
		fmt.Sprintf("k-1:%d:", holds.IngressMerge),
		fmt.Sprintf("k-2:%d:%s", holds.IngressAwaitingIntake, behindEarlier.Detail),
	}
	if !reflect.DeepEqual(keysAndWaits(got), want) {
		t.Fatalf("stated entries = %v, want %v", keysAndWaits(got), want)
	}
}

func TestAnEntryRefusedAgainKeepsStatingWhatItWaitsOn(t *testing.T) {
	// Arrange: the first sweep is refused for want of a session.
	w := newWorld(t)
	w.handler.refuse["k-1"] = promptqueue.ErrNoSession
	w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")
	in := w.ingress()
	w.sweep(in)

	// Act: the next sweep submits it again, and it is refused again.
	w.sweep(in)

	// Assert
	if calls := len(w.handler.calls); calls != 2 {
		t.Fatalf("submissions = %d, want the entry submitted again at the next sweep", calls)
	}
	got, _ := w.pending.lastSet("ws-one")
	if want := []string{fmt.Sprintf("k-1:%d:", holds.IngressNoSession)}; !reflect.DeepEqual(keysAndWaits(got), want) {
		t.Fatalf("stated entries = %v, want %v", keysAndWaits(got), want)
	}
}

func TestAnEntryTheQueueAnsweredIsDroppedAndNeverStatedPending(t *testing.T) {
	tests := []struct {
		name   string
		accept bool
	}{
		{name: "accepted now", accept: false},
		{name: "already accepted", accept: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			w := newWorld(t)
			w.handler.accepted["k-1"] = tc.accept
			w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")

			// Act
			w.sweep(w.ingress())

			// Assert
			want := []pendingCall{{Op: "drop", WS: "ws-one", Key: "k-1"}}
			if !reflect.DeepEqual(w.pending.calls, want) {
				t.Fatalf("held-section calls = %+v, want only the drop", w.pending.calls)
			}
		})
	}
}

func TestAWorkspaceWithNoEntriesLeftIsStatedEmptyOnce(t *testing.T) {
	// Arrange: a refused entry is stated, then accepted.
	w := newWorld(t)
	w.handler.refuse["k-1"] = promptqueue.ErrNoSession
	w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")
	in := w.ingress()
	w.sweep(in)
	delete(w.handler.refuse, "k-1")

	// Act: the sweep that accepts it, and one more with nothing left.
	w.sweep(in)
	w.sweep(in)

	// Assert
	var sets []int
	for _, c := range w.pending.calls {
		if c.Op == "set" {
			sets = append(sets, len(c.Entries))
		}
	}
	if !reflect.DeepEqual(sets, []int{1, 0}) {
		t.Fatalf("stated list sizes = %v, want the entry, then the empty list once", sets)
	}
}

func TestAnEntryOfAnUnregisteredDirectoryIsNeverStated(t *testing.T) {
	// Arrange
	w := newWorld(t)
	w.write("held_20260928T120001_a.json", "/work/nowhere", "k-1", "first")

	// Act
	w.sweep(w.ingress())

	// Assert
	if len(w.pending.calls) != 0 {
		t.Fatalf("held-section calls = %+v, want none: no workspace has a feed to draw it on", w.pending.calls)
	}
}

func TestAnEntryWhoseFirstTryStillRunsHoldsUpNoOtherWorkspace(t *testing.T) {
	// Arrange
	w := newWorld(t)
	w.handler.refuse["k-1"] = &prompthandler.InFlightError{Done: make(chan struct{})}
	w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")
	w.write("held_20260928T120002_b.json", "/work/two", "k-2", "second")
	in := w.ingress()

	// Act: two sweeps, so a repeat is seen too.
	w.sweep(in)
	w.sweep(in)

	// Assert
	if got := w.handler.delivered("k-2"); got != 1 {
		t.Fatalf("the other workspace's deliveries = %d, want 1", got)
	}
	if got := len(w.entries()); got != 1 {
		t.Fatalf("%d entries left, want the running one's alone", got)
	}
	if got := len(w.records("info", opDefer)); got != 1 {
		t.Fatalf("INFO %s records = %d, want one", opDefer, got)
	}
	if got := len(w.records("error", opDefer)) + len(w.records("warn", opDefer)); got != 0 {
		t.Fatalf("%d faults recorded for a first try still running, want none", got)
	}
}

func TestRunTakesAnEntryOnceItsFirstTryEnds(t *testing.T) {
	// Arrange
	r := newRunWorld(t, t.TempDir())
	done := make(chan struct{})
	r.running.Store(&prompthandler.InFlightError{Done: done})
	r.writeIn(t, "held_20260928T120001_a.json")
	r.run(t)
	<-r.calls // told the first try still runs

	// Act: the first try ends, and nothing else changes.
	r.running.Store(nil)
	close(done)
	got := <-r.published

	// Assert
	if got != "ws-one" {
		t.Fatalf("published = %q, want ws-one once its entry was taken", got)
	}
}

const lostDetail = "The message this replied to is gone."

// loseReference makes the submission of KEY answer that its reference is gone.
func (w *world) loseReference(key string) {
	w.handler.refuse[key] = &heldsubmit.LostReferenceError{Detail: lostDetail, Cause: errors.New("no such row")}
}

func TestSweepSubmitsAnEntryWithWhatItReferredToInWrittenOrder(t *testing.T) {
	// Arrange: an entry with a reference between two without one.
	w := newWorld(t)
	w.write("held_20260928T120003_c.json", "/work/one", "k-3", "third")
	w.writeReply("held-ref_20260928T120002_b.json", "/work/one", "k-2", "second", "r-1")
	w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")

	// Act
	w.sweep(w.ingress())

	// Assert
	if got, want := w.keys(), []string{"k-1", "k-2", "k-3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("submitted = %v, want %v", got, want)
	}
	for i, want := range []string{"", "r-1", ""} {
		if got := w.handler.calls[i].Reference; got != want {
			t.Fatalf("submission %d replies to %q, want %q", i+1, got, want)
		}
	}
	if got := w.entries(); len(got) != 0 {
		t.Fatalf("entries left = %v, want none", got)
	}
}

func TestAnOlderDaemonsGlobNeverMatchesAnEntryWithAReference(t *testing.T) {
	// Act
	matched, err := filepath.Match("held_*.json", "held-ref_20260928T120001_a.json")

	// Assert
	if err != nil || matched {
		t.Fatalf("Match = (%v, %v), want no match: an older daemon would quarantine the entry", matched, err)
	}
}

func TestAnEntryThatLostItsReferenceIsDrawnRefusedAndHoldsNothingUp(t *testing.T) {
	// Arrange
	w := newWorld(t)
	w.loseReference("k-1")
	w.writeReply("held-ref_20260928T120001_a.json", "/work/one", "k-1", "first", "r-1")
	w.write("held_20260928T120002_b.json", "/work/one", "k-2", "second")
	in := w.ingress()

	// Act: two sweeps, so a repeat is seen too.
	w.sweep(in)
	w.sweep(in)

	// Assert
	if got, want := w.keys(), []string{"k-1", "k-2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("submitted = %v, want %v: the lost one is not tried again", got, want)
	}
	got, _ := w.pending.lastSet("ws-one")
	want := holds.IngressWait{Kind: holds.IngressRefused, Detail: lostDetail}
	if len(got) != 1 || got[0].Key != "k-1" || got[0].Wait != want {
		t.Fatalf("stated entries = %v, want k-1 alone, refused as %q", keysAndWaits(got), lostDetail)
	}
	if got := w.records("warn", opLost); len(got) != 1 {
		t.Fatalf("WARN %s records = %d, want one", opLost, len(got))
	}
	if got := len(w.entries()); got != 1 {
		t.Fatalf("%d entries left, want the lost one's file kept", got)
	}
}

func TestAnEntryThatLostItsReferenceKeepsItsCardBehindAWaitingOne(t *testing.T) {
	// Arrange: the reference is found to be gone, then an earlier entry waits.
	w := newWorld(t)
	w.loseReference("k-2")
	w.writeReply("held-ref_20260928T120002_b.json", "/work/one", "k-2", "second", "r-1")
	in := w.ingress()
	w.sweep(in)
	w.handler.refuse["k-1"] = promptqueue.ErrMerging
	w.write("held_20260928T120001_a.json", "/work/one", "k-1", "first")

	// Act
	w.sweep(in)

	// Assert
	got, _ := w.pending.lastSet("ws-one")
	if len(got) != 2 || got[1].Wait.Detail != lostDetail {
		t.Fatalf("stated entries = %v, want the lost one still saying why", keysAndWaits(got))
	}
}

func TestALostEntryIsMovedAsideOnceThePersonPromptsAgain(t *testing.T) {
	tests := []struct {
		name string
		// again is what happens after the first sweep found the reference gone.
		again     func(w *world, in Ingress)
		wantAside bool
	}{
		{name: "a direct prompt to the workspace", wantAside: true, again: func(w *world, in Ingress) {
			in.PersonPrompted("ws-one")
		}},
		{name: "a direct prompt to another workspace", again: func(w *world, in Ingress) {
			in.PersonPrompted("ws-two")
		}},
		{name: "a later held prompt", wantAside: true, again: func(w *world, in Ingress) {
			w.writeEntry("held_20260928T120700_b.json", "again", Entry{ProjectDir: "/work/one", IdempotencyKey: "k-2", QueuedAt: "2026-09-28T12:07:00Z"})
		}},
		{name: "a held prompt written before its card was drawn", again: func(w *world, in Ingress) {
			w.writeEntry("held_20260928T120400_b.json", "earlier", Entry{ProjectDir: "/work/one", IdempotencyKey: "k-2", QueuedAt: "2026-09-28T12:04:00Z"})
		}},
		{name: "a later held prompt of no person", again: func(w *world, in Ingress) {
			w.writeEntry("held_20260928T120700_b.json", "again", Entry{ProjectDir: "/work/one", IdempotencyKey: "k-2", QueuedAt: "2026-09-28T12:07:00Z", Origin: "PROMPT_ORIGIN_MERGE_QUEUE"})
		}},
		{name: "nothing", again: func(*world, Ingress) {}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			w := newWorld(t)
			w.loseReference("k-1")
			path := w.writeReply("held-ref_20260928T120001_a.json", "/work/one", "k-1", "first", "r-1")
			in := w.ingress()
			w.sweep(in)
			w.now = w.now.Add(5 * time.Minute)
			tc.again(w, in)
			w.published = nil

			// Act
			w.sweep(in)

			// Assert
			aside := filepath.Join(w.dir, "quarantine", filepath.Base(path))
			if _, err := os.Stat(aside); (err == nil) != tc.wantAside {
				t.Fatalf("stat %s = %v, want moved aside %v", aside, err, tc.wantAside)
			}
			got, _ := w.pending.lastSet("ws-one")
			if (len(got) == 0) != tc.wantAside {
				t.Fatalf("stated entries = %v, want the card gone %v", keysAndWaits(got), tc.wantAside)
			}
			if got := len(w.records("info", opQuarantine)); (got == 1) != tc.wantAside {
				t.Fatalf("INFO %s records = %d, want one only when moved aside", opQuarantine, got)
			}
			if tc.wantAside && !reflect.DeepEqual(w.published[len(w.published)-1:], []ids.WorkspaceID{"ws-one"}) {
				t.Fatalf("published = %v, want the host re-pushed for the page's count", w.published)
			}
		})
	}
}

func TestALostEntryThatCannotBeMovedAsideKeepsItsCard(t *testing.T) {
	// Arrange: a plain file where the quarantine directory belongs.
	w := newWorld(t)
	if err := os.WriteFile(filepath.Join(w.dir, "quarantine"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	w.loseReference("k-1")
	w.writeReply("held-ref_20260928T120001_a.json", "/work/one", "k-1", "first", "r-1")
	in := w.ingress()
	w.sweep(in)
	w.now = w.now.Add(time.Minute)
	in.PersonPrompted("ws-one")

	// Act
	w.sweep(in)

	// Assert
	if got := len(w.records("error", opQuarantine)); got != 1 {
		t.Fatalf("ERROR %s records = %d, want one", opQuarantine, got)
	}
	if got, _ := w.pending.lastSet("ws-one"); len(got) != 1 {
		t.Fatalf("stated entries = %v, want the lost one kept", keysAndWaits(got))
	}
}

func TestAPromptOfThePersonsWakesRunOnlyForALostEntry(t *testing.T) {
	// Arrange
	w := newWorld(t)
	w.loseReference("k-1")
	w.writeReply("held-ref_20260928T120001_a.json", "/work/one", "k-1", "first", "r-1")
	in := w.ingress().(*ingress)
	w.sweep(in)
	w.now = w.now.Add(time.Minute)

	// Act
	in.PersonPrompted("ws-two")
	other := len(in.wakes)
	in.PersonPrompted("ws-one")
	in.PersonPrompted("ws-one")
	own := len(in.wakes)

	// Assert
	if other != 0 || own != 1 {
		t.Fatalf("wakes = %d for another workspace, %d for the entry's; want 0 and 1", other, own)
	}
}

func TestAQuarantineNeverPutsAVanishedDirectoryBack(t *testing.T) {
	// Arrange: the held-prompt directory is gone, as with its state root.
	w := newWorld(t)
	in := w.ingress().(*ingress)
	if err := os.RemoveAll(w.dir); err != nil {
		t.Fatal(err)
	}

	// Act
	moved := in.moveAside(w.log.Global(), filepath.Join(w.dir, "held_x.json"), "malformed")

	// Assert
	if _, err := os.Stat(w.dir); moved || !os.IsNotExist(err) {
		t.Fatalf("moved = %v and the directory %v, want neither", moved, err)
	}
	if got := len(w.records("error", opQuarantine)); got != 1 {
		t.Fatalf("ERROR %s records = %d, want 1", opQuarantine, got)
	}
}
