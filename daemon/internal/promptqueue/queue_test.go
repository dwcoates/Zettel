package promptqueue

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lockwatch"
)

func TestNewRefusesEachMissingCollaborator(t *testing.T) {
	tests := []struct {
		needs string
		blank func(*Deps)
	}{
		{"log surfaces", func(d *Deps) { d.Log = nil }},
		{"a state client", func(d *Deps) { d.DB = nil }},
		{"a classifier", func(d *Deps) { d.Judge = nil }},
		{"the feed resolver", func(d *Deps) { d.Feed = nil }},
		{"the turn banners", func(d *Deps) { d.TurnBanners = nil }},
		{"the branch commit recounter", func(d *Deps) { d.Commits = nil }},
		{"the keep-alive keeper's cache clocks", func(d *Deps) { d.CacheClocks = nil }},
		{"the footer resolver", func(d *Deps) { d.Footer = nil }},
		{"the network's state", func(d *Deps) { d.Network = nil }},
		{"the roster resolver", func(d *Deps) { d.Sidebar = nil }},
		{"the submissions' telemetry", func(d *Deps) { d.Submissions = nil }},
		{"the verdicts' telemetry", func(d *Deps) { d.Verdicts = nil }},
		{"the prompt stages' recorder", func(d *Deps) { d.Stages = nil }},
		{"the standing finishes", func(d *Deps) { d.Finishes = nil }},
		{"the lease watcher", func(d *Deps) { d.Leases = nil }},
		{"the merge requests' record", func(d *Deps) { d.Merges = nil }},
		{"the turn edges' observer", func(d *Deps) { d.Edges = nil }},
		{"the retired holds' observer", func(d *Deps) { d.Retirements = nil }},
		{"the holds resolver", func(d *Deps) { d.Holds = nil }},
		{"a shim client resolver", func(d *Deps) { d.Client = nil }},
		{"the revival of a workspace with no session", func(d *Deps) { d.Revive = nil }},
		{"a session watcher resolver", func(d *Deps) { d.Watcher = nil }},
		{"to know whether a workspace's session is started", func(d *Deps) { d.SessionStarted = nil }},
		{"to know whether a workspace's shim is known to hold no session", func(d *Deps) { d.SessionAbsent = nil }},
		{"an image resolver for the rows it mirrors", func(d *Deps) { d.ResolveImage = nil }},
		{"the host view's publisher for the edits it claims", func(d *Deps) { d.PublishHost = nil }},
		{"to know whether the daemon is standing down", func(d *Deps) { d.StandingDown = nil }},
		{"the count of each workspace's ordered stand-downs", func(d *Deps) { d.StandDowns = nil }},
		{"to tell the stand-downs a bounce ended", func(d *Deps) { d.BounceEnded = nil }},
		{"the cold gate's pass for the agents' prompts waiting at it", func(d *Deps) { d.GatePass = nil }},
	}
	for _, tc := range tests {
		t.Run(tc.needs, func(t *testing.T) {
			// Arrange: a complete wiring but for the one.
			deps := newHarness(t).q.deps
			tc.blank(&deps)
			// Act
			_, err := New(deps)
			// Assert
			if want := "the prompt queue needs " + tc.needs; err == nil || err.Error() != want {
				t.Fatalf("New = %v, want %q", err, want)
			}
		})
	}
}

func TestNewAcceptsACompleteWiring(t *testing.T) {
	// Arrange / Act
	h := newHarness(t)
	// Assert
	if h.q == nil {
		t.Fatal("a complete wiring must build a queue")
	}
}

func TestSaidTextJoinsEveryTextBlock(t *testing.T) {
	// Arrange
	said := &conversationv1.UserSaid{Content: &conversationv1.UserContent{
		Blocks: []*conversationv1.UserContentBlock{
			{Block: &conversationv1.UserContentBlock_Text{Text: &conversationv1.TextBlock{Text: "first"}}},
			{Block: &conversationv1.UserContentBlock_Text{Text: &conversationv1.TextBlock{Text: "second"}}},
		},
	}}
	// Act
	got := saidText(said)
	// Assert
	if got != "first\nsecond" {
		t.Fatalf("saidText = %q, want both blocks joined", got)
	}
}

func TestDispositionParkedReadsTheThreeWayAnswer(t *testing.T) {
	tests := []struct {
		name string
		d    Disposition
		want bool
	}{
		{"delivered", Disposition{Delivered: true}, false},
		{"refused", Disposition{RefusedArm: ArmMerging}, false},
		{"held", Disposition{}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.d.Parked(); got != tc.want {
				t.Fatalf("Parked() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestStandingHoldTellsWhyNoHoldStands(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, h *harness) (ids.WorkspaceID, ids.TurnID)
		want    error
	}{
		{
			name: "a turn nothing was held under",
			arrange: func(*testing.T, *harness) (ids.WorkspaceID, ids.TurnID) {
				return theWorkspace, "never-held"
			},
			want: ErrNoSuchHold,
		},
		{
			name: "a hold of another workspace",
			arrange: func(t *testing.T, h *harness) (ids.WorkspaceID, ids.TurnID) {
				queuedBehind(t, h, "t1")
				return "another-workspace", "t1"
			},
			want: ErrNoSuchHold,
		},
		{
			name: "a hold the session took",
			arrange: func(t *testing.T, h *harness) (ids.WorkspaceID, ids.TurnID) {
				queuedBehind(t, h, "t1")
				turnEnds(h)
				return theWorkspace, "t1"
			},
			want: ErrAlreadyDelivered,
		},
		{
			name: "a hold dropped",
			arrange: func(t *testing.T, h *harness) (ids.WorkspaceID, ids.TurnID) {
				queuedBehind(t, h, "t1")
				if err := h.q.Drop(context.Background(), theWorkspace, "t1"); err != nil {
					t.Fatalf("Drop: %v", err)
				}
				return theWorkspace, "t1"
			},
			want: ErrNoSuchHold,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			ws, turn := tt.arrange(t, h)
			// Act
			_, err := h.q.standingHold(context.Background(), ws, turn)
			// Assert
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestStandingHoldAnswersAStandingHold(t *testing.T) {
	// Arrange
	h := newHarness(t)
	queuedBehind(t, h, "t1")
	// Act
	held, err := h.q.standingHold(context.Background(), theWorkspace, "t1")
	// Assert
	if err != nil || held.Turn != "t1" || held.Tombstone != nil {
		t.Fatalf("standingHold = (%+v, %v), want t1 standing", held, err)
	}
}

func TestStandingHoldSurfacesAFailedRead(t *testing.T) {
	// Arrange
	h := newHarness(t)
	queuedBehind(t, h, "t1")
	h.db.byTurnErr = errors.New("database is locked")
	// Act
	_, err := h.q.standingHold(context.Background(), theWorkspace, "t1")
	// Assert
	if !errors.Is(err, h.db.byTurnErr) {
		t.Fatalf("err = %v, want the read failure", err)
	}
}

func TestHoldUnderTellsEveryFateOfANamedHold(t *testing.T) {
	tests := []struct {
		name     string
		arrange  func(t *testing.T, h *harness) (ids.WorkspaceID, ids.TurnID)
		want     error
		wantTomb string
	}{
		{
			name: "a standing hold",
			arrange: func(t *testing.T, h *harness) (ids.WorkspaceID, ids.TurnID) {
				queuedBehind(t, h, "t1")
				return theWorkspace, "t1"
			},
		},
		{
			name:    "a turn nothing was held under",
			arrange: func(*testing.T, *harness) (ids.WorkspaceID, ids.TurnID) { return theWorkspace, "never-held" },
			want:    ErrNoSuchHold,
		},
		{
			name: "a hold of another workspace",
			arrange: func(t *testing.T, h *harness) (ids.WorkspaceID, ids.TurnID) {
				queuedBehind(t, h, "t1")
				return "another-workspace", "t1"
			},
			want: ErrNoSuchHold,
		},
		{
			name: "a hold the session took",
			arrange: func(t *testing.T, h *harness) (ids.WorkspaceID, ids.TurnID) {
				queuedBehind(t, h, "t1")
				turnEnds(h)
				return theWorkspace, "t1"
			},
			want: ErrAlreadyDelivered, wantTomb: tombstoneDelivered,
		},
		{
			name: "a hold dropped",
			arrange: func(t *testing.T, h *harness) (ids.WorkspaceID, ids.TurnID) {
				queuedBehind(t, h, "t1")
				if err := h.q.Drop(context.Background(), theWorkspace, "t1"); err != nil {
					t.Fatalf("Drop: %v", err)
				}
				return theWorkspace, "t1"
			},
			want: ErrNotHeld, wantTomb: tombstoneDropped,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			ws, turn := tt.arrange(t, h)
			// Act
			held, err := h.q.holdUnder(context.Background(), ws, turn)
			// Assert
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			gotTomb := ""
			if held.Tombstone != nil {
				gotTomb = held.Tombstone.Kind
			}
			if gotTomb != tt.wantTomb {
				t.Fatalf("tombstone = %q, want %q: a retired hold's row rides beside its error", gotTomb, tt.wantTomb)
			}
		})
	}
}

func TestHoldUnderSurfacesAFailedReadWithTheHoldItNames(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.db.byTurnErr = errors.New("database is locked")
	// Act
	_, err := h.q.holdUnder(context.Background(), theWorkspace, "t1")
	// Assert
	if !errors.Is(err, h.db.byTurnErr) || !strings.Contains(err.Error(), `"t1"`) {
		t.Fatalf("err = %v, want the read failure naming t1", err)
	}
}

// TestEveryNamedHoldResolverReadsThroughHoldUnder pins that the resolvers of
// a named hold share holdUnder's shape: each refuses another workspace's hold
// as never held, and each surfaces the one-row read's failure. A resolver
// hand-rolling its own read (the workspace's standing list, say) fails here.
func TestEveryNamedHoldResolverReadsThroughHoldUnder(t *testing.T) {
	resolvers := []struct {
		name    string
		resolve func(h *harness, ws ids.WorkspaceID) error
	}{
		{"standingHold", func(h *harness, ws ids.WorkspaceID) error {
			_, err := h.q.standingHold(context.Background(), ws, "t1")
			return err
		}},
		{"heldForEdit", func(h *harness, ws ids.WorkspaceID) error {
			_, err := h.q.heldForEdit(context.Background(), ws, "t1", h.q.deps.Log.Global(), opEditBegin)
			return err
		}},
		{"heldForFold", func(h *harness, ws ids.WorkspaceID) error {
			_, err := h.q.heldForFold(context.Background(), ws, "t1", h.q.deps.Log.Global())
			return err
		}},
	}
	for _, r := range resolvers {
		t.Run(r.name+" refuses another workspace's hold", func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			queuedBehind(t, h, "t1")
			// Act
			err := r.resolve(h, "another-workspace")
			// Assert
			if !errors.Is(err, ErrNoSuchHold) {
				t.Fatalf("err = %v, want ErrNoSuchHold", err)
			}
		})
		t.Run(r.name+" surfaces the one-row read's failure", func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			queuedBehind(t, h, "t1")
			h.db.byTurnErr = errors.New("database is locked")
			// Act
			err := r.resolve(h, theWorkspace)
			// Assert
			if !errors.Is(err, h.db.byTurnErr) {
				t.Fatalf("err = %v, want the one-row read's failure", err)
			}
		})
	}
}

// fakeStalls is a lockwatch.Registry that records what it was asked.
type fakeStalls struct {
	mu      sync.Mutex
	watched []watchedLock
}

type watchedLock struct {
	m    *lockwatch.Mutex
	lock string
	ws   ids.WorkspaceID
}

func (f *fakeStalls) Watch(m *lockwatch.Mutex, lock string, ws ids.WorkspaceID, _ dlog.Logger) func() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.watched = append(f.watched, watchedLock{m: m, lock: lock, ws: ws})
	return func() {}
}

// newWatchedHarness is the harness with its queue rebuilt on stalls.
func newWatchedHarness(t *testing.T, stalls *fakeStalls) *harness {
	t.Helper()
	h := newHarness(t)
	deps := h.q.deps
	deps.Stalls = stalls
	q, err := newQueue(deps)
	if err != nil {
		t.Fatalf("newQueue: %v", err)
	}
	h.q = q
	return h
}

// TestNewWatchesTheQueueMutex pins that the daemon-wide mutex every Submit
// takes is watched, under no workspace.
func TestNewWatchesTheQueueMutex(t *testing.T) {
	// Arrange.
	stalls := &fakeStalls{}

	// Act.
	h := newWatchedHarness(t, stalls)

	// Assert.
	want := []watchedLock{{m: &h.q.mu, lock: "promptqueue.queue"}}
	if !reflect.DeepEqual(stalls.watched, want) {
		t.Fatalf("watched = %+v, want %+v", stalls.watched, want)
	}
}

// TestResolvingAWorkspaceWatchesItsLocks pins that a workspace's delivery and
// verdict locks are watched, under that workspace, once its logger is known.
func TestResolvingAWorkspaceWatchesItsLocks(t *testing.T) {
	// Arrange.
	stalls := &fakeStalls{}
	h := newWatchedHarness(t, stalls)

	// Act.
	if _, err := h.q.logger(context.Background(), theWorkspace); err != nil {
		t.Fatalf("logger: %v", err)
	}

	// Assert.
	s := h.q.state(theWorkspace)
	want := []watchedLock{
		{m: &h.q.mu, lock: "promptqueue.queue"},
		{m: &s.drain, lock: "promptqueue.drain", ws: theWorkspace},
		{m: &s.verdicts, lock: "promptqueue.verdicts", ws: theWorkspace},
	}
	if !reflect.DeepEqual(stalls.watched, want) {
		t.Fatalf("watched = %+v, want %+v", stalls.watched, want)
	}
}

// TestAWorkspacesLocksAreWatchedOnce pins that every later resolution of the
// same workspace registers nothing more.
func TestAWorkspacesLocksAreWatchedOnce(t *testing.T) {
	// Arrange.
	stalls := &fakeStalls{}
	h := newWatchedHarness(t, stalls)
	if _, err := h.q.logger(context.Background(), theWorkspace); err != nil {
		t.Fatalf("logger: %v", err)
	}

	// Act.
	if _, err := h.q.logger(context.Background(), theWorkspace); err != nil {
		t.Fatalf("logger: %v", err)
	}

	// Assert.
	if n := len(stalls.watched); n != 3 {
		t.Fatalf("registrations = %d (%+v), want 3", n, stalls.watched)
	}
}

// TestAnUnresolvedWorkspaceIsNotWatched pins that a workspace whose logger
// cannot be resolved registers nothing: its record would have nowhere to go.
func TestAnUnresolvedWorkspaceIsNotWatched(t *testing.T) {
	// Arrange.
	stalls := &fakeStalls{}
	h := newWatchedHarness(t, stalls)

	// Act.
	_, err := h.q.logger(context.Background(), "no-such-workspace")

	// Assert.
	if err == nil {
		t.Fatal("logger resolved a workspace the state client does not hold")
	}
	if n := len(stalls.watched); n != 1 {
		t.Fatalf("registrations = %d (%+v), want only the queue's own mutex", n, stalls.watched)
	}
}

func TestStandingSessionHold(t *testing.T) {
	reconnect, merge := promptstate.HoldReconnect, promptstate.HoldMerge
	retired := &promptstate.Tombstone{Kind: tombstoneDropped}
	tests := []struct {
		name string
		held promptstate.HeldPrompt
		want bool
	}{
		{name: "a standing reconnect hold", held: promptstate.HeldPrompt{Hold: &reconnect}, want: true},
		{name: "a retired reconnect hold", held: promptstate.HeldPrompt{Hold: &reconnect, Tombstone: retired}, want: false},
		{name: "a standing hold of another kind", held: promptstate.HeldPrompt{Hold: &merge}, want: false},
		{name: "a standing prompt with no hold", held: promptstate.HeldPrompt{}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange / Act
			got := standingSessionHold(tt.held)
			// Assert
			if got != tt.want {
				t.Fatalf("standingSessionHold = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestInQueueOrderSortsOldestFirstKeepingTies(t *testing.T) {
	// Arrange
	later, earlier := instant.Add(time.Second), instant
	held := []promptstate.HeldPrompt{
		{Turn: "late", QueuedAt: later},
		{Turn: "tie-a", QueuedAt: earlier},
		{Turn: "tie-b", QueuedAt: earlier},
	}
	// Act
	got := inQueueOrder(held)
	// Assert
	var turns []ids.TurnID
	for _, h := range got {
		turns = append(turns, h.Turn)
	}
	if want := []ids.TurnID{"tie-a", "tie-b", "late"}; !slices.Equal(turns, want) {
		t.Fatalf("order = %v, want %v", turns, want)
	}
	if &got[0] != &held[0] {
		t.Fatal("inQueueOrder sorted a copy, want HELD sorted in place")
	}
}

func TestInQueueOrderLeavesAnEmptyQueueEmpty(t *testing.T) {
	// Arrange / Act
	got := inQueueOrder(nil)
	// Assert
	if len(got) != 0 {
		t.Fatalf("order = %v, want none", got)
	}
}

func TestASubmissionToAForgottenWorkspaceIsRefusedAtInfo(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.db.mu.Lock()
	h.db.workspaceErr = state.ErrNotFound
	h.db.mu.Unlock()

	// Act
	_, err := h.q.Submit(context.Background(), submission("t1", "after the forget"))

	// Assert
	if !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("Submit = %v, want the forgotten workspace refused", err)
	}
	if started := h.sender.started(); len(started) != 0 {
		t.Fatalf("started = %v, want nothing delivered", started)
	}
	if !logged(h.log.Records(), "info", opSubmit, "the workspace is no longer registered; its submission is refused") {
		t.Fatalf("records = %+v, want the refusal at info", h.log.Records())
	}
	if logged(h.log.Records(), "error", opSubmit, "could not resolve the workspace") {
		t.Fatalf("records = %+v, want no ERROR for a forgotten workspace", h.log.Records())
	}
}

func TestASubmissionWhoseContextEndedIsRefusedAtInfo(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.db.mu.Lock()
	h.db.workspaceErr = context.Canceled
	h.db.mu.Unlock()

	// Act
	_, err := h.q.Submit(context.Background(), submission("t1", "cut"))

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Submit = %v, want the cancellation answered", err)
	}
	if !logged(h.log.Records(), "info", opSubmit, "the submission's context ended before its workspace was resolved; nothing is submitted") {
		t.Fatalf("records = %+v, want the cut at info", h.log.Records())
	}
	if logged(h.log.Records(), "error", opSubmit, "could not resolve the workspace") {
		t.Fatalf("records = %+v, want no ERROR for a cut submission", h.log.Records())
	}
}

type underLifeKey struct{}

func TestUnderLifeBoundsWorkByTheQueuesLifetime(t *testing.T) {
	tests := []struct {
		name string
		// act ends what the case ends: the caller's context, the queue's
		// lifetime, or the work itself.
		act        func(h *harness, cancelCaller context.CancelFunc, stop func())
		wantEnded  bool
		wantExited bool
	}{
		{
			name:      "the caller's cancellation does not end it",
			act:       func(_ *harness, cancelCaller context.CancelFunc, _ func()) { cancelCaller() },
			wantEnded: false,
		},
		{
			name:       "the queue's lifetime ending ends it with the exit's cause",
			act:        func(h *harness, _ context.CancelFunc, _ func()) { h.q.endLife(bounce.ErrExiting) },
			wantEnded:  true,
			wantExited: true,
		},
		{
			name:       "its own stop ends it with no exit",
			act:        func(_ *harness, _ context.CancelFunc, stop func()) { stop() },
			wantEnded:  true,
			wantExited: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			caller, cancelCaller := context.WithCancel(context.WithValue(context.Background(), underLifeKey{}, "carried"))
			defer cancelCaller()
			bounded, stop := h.q.underLife(caller)
			defer stop()

			// Act
			tc.act(h, cancelCaller, stop)

			// Assert
			if got := bounded.Value(underLifeKey{}); got != "carried" {
				t.Fatalf("Value = %v, want the caller's value carried", got)
			}
			if tc.wantEnded {
				<-bounded.Done()
			} else if bounded.Err() != nil {
				t.Fatalf("Err = %v, want the context still live", bounded.Err())
			}
			if got := bounce.Exiting(bounded); got != tc.wantExited {
				t.Fatalf("Exiting = %v, want %v", got, tc.wantExited)
			}
		})
	}
}

func TestDrainEndsTheQueuesLifetimeWithTheExitsCause(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	h.q.Drain(bounceStartBound)

	// Assert
	if !bounce.Exiting(h.q.life) {
		t.Fatalf("life's cause = %v, want bounce.ErrExiting", context.Cause(h.q.life))
	}
}

func TestAnUntimedSubmissionKeepsEverythingButItsStages(t *testing.T) {
	// Arrange
	h := newHarness(t)
	sub := underway{Submission: h.timedSubmission("t1", "hello")}

	// Act
	got := sub.untimed()

	// Assert
	want := submission("t1", "hello")
	if got.Stages != nil || got.Turn != want.Turn || saidText(got.Said) != saidText(want.Said) || sub.Stages == nil {
		t.Fatalf("untimed = %+v, want t1 with no stages and the original still timed", got)
	}
}
