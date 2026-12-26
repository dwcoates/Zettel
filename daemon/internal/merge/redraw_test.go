package merge

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/workspacestate"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/wsm"
)

// tallyDB counts the store calls a redraw makes, by method. Its embedded
// interface is nil, so a store method a redraw takes up without a tally here
// panics rather than going uncounted.
type tallyDB struct {
	wsm.DB
	inner *fakeDB
	mu    sync.Mutex
	calls map[string]int
	// dirs are the workspaces whose directory was asked for.
	dirs map[ids.WorkspaceID]bool
}

func (d *tallyDB) count(method string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls[method]++
}

// total is every call counted, and the methods they were made to.
func (d *tallyDB) total() (int, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	var by []string
	for _, method := range slices.Sorted(maps.Keys(d.calls)) {
		n += d.calls[method]
		by = append(by, fmt.Sprintf("%s=%d", method, d.calls[method]))
	}
	return n, strings.Join(by, " ")
}

func (d *tallyDB) MergeQueue(ctx context.Context, repo mergestate.RepoKey) ([]mergestate.MergeQueueEntry, error) {
	d.count("MergeQueue")
	return d.inner.MergeQueue(ctx, repo)
}
func (d *tallyDB) AllMergeQueues(ctx context.Context) (map[mergestate.RepoKey][]mergestate.MergeQueueEntry, error) {
	d.count("AllMergeQueues")
	return d.inner.AllMergeQueues(ctx)
}
func (d *tallyDB) QueueBatchingOf(ctx context.Context, repo mergestate.RepoKey) (mergestate.QueueBatching, error) {
	d.count("QueueBatchingOf")
	return d.inner.QueueBatchingOf(ctx, repo)
}
func (d *tallyDB) MergeQueueDeployingOf(ctx context.Context, repo mergestate.RepoKey) (deploystate.MergeQueueDeploying, error) {
	d.count("MergeQueueDeployingOf")
	return d.inner.MergeQueueDeployingOf(ctx, repo)
}
func (d *tallyDB) DeployingMergeOf(ctx context.Context, repo mergestate.RepoKey) (*deploystate.DeployingMerge, error) {
	d.count("DeployingMergeOf")
	return d.inner.DeployingMergeOf(ctx, repo)
}
func (d *tallyDB) MergeQueuePause(ctx context.Context, repo mergestate.RepoKey) (*mergestate.MergeQueuePause, error) {
	d.count("MergeQueuePause")
	return d.inner.MergeQueuePause(ctx, repo)
}
func (d *tallyDB) MergeQueuePaused(ctx context.Context, repo mergestate.RepoKey) (bool, error) {
	d.count("MergeQueuePaused")
	return d.inner.MergeQueuePaused(ctx, repo)
}
func (d *tallyDB) DeployCheckHoldOf(ctx context.Context, repo mergestate.RepoKey) (deploystate.DeployCheckHold, error) {
	d.count("DeployCheckHoldOf")
	return d.inner.DeployCheckHoldOf(ctx, repo)
}
func (d *tallyDB) DeployCheckOf(ctx context.Context, repo mergestate.RepoKey) (*deploystate.DeployCheck, error) {
	d.count("DeployCheckOf")
	return d.inner.DeployCheckOf(ctx, repo)
}
func (d *tallyDB) RemediationFinishes(ctx context.Context) ([]deploystate.RemediationFinish, error) {
	d.count("RemediationFinishes")
	return d.inner.RemediationFinishes(ctx)
}
func (d *tallyDB) HeldMergeRounds(ctx context.Context) (map[ids.LeaseID]time.Time, error) {
	d.count("HeldMergeRounds")
	return d.inner.HeldMergeRounds(ctx)
}
func (d *tallyDB) ListRepositories(ctx context.Context) ([]workspacestate.Repository, error) {
	d.count("ListRepositories")
	return d.inner.ListRepositories(ctx)
}
func (d *tallyDB) OffQueueMerges(ctx context.Context) ([]mergestate.OffQueueMerge, error) {
	d.count("OffQueueMerges")
	return d.inner.OffQueueMerges(ctx)
}
func (d *tallyDB) Workspace(ctx context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error) {
	d.count("Workspace")
	return d.inner.Workspace(ctx, id)
}
func (d *tallyDB) CreationJob(ctx context.Context, id ids.WorkspaceID) (workspacestate.CreationJob, bool, error) {
	d.count("CreationJob")
	return d.inner.CreationJob(ctx, id)
}
func (d *tallyDB) WorkspaceLinks(ctx context.Context, id ids.WorkspaceID) ([]linkstate.WorkspaceLink, error) {
	d.count("WorkspaceLinks")
	return d.inner.WorkspaceLinks(ctx, id)
}

func (d *tallyDB) WorkspaceHeadsOf(ctx context.Context, of []ids.WorkspaceID) (map[ids.WorkspaceID]workspacestate.WorkspaceHead, error) {
	d.count("WorkspaceHeadsOf")
	return d.inner.WorkspaceHeadsOf(ctx, of)
}
func (d *tallyDB) CreationJobsOf(ctx context.Context, of []ids.WorkspaceID) (map[ids.WorkspaceID]workspacestate.CreationJob, error) {
	d.count("CreationJobsOf")
	return d.inner.CreationJobsOf(ctx, of)
}
func (d *tallyDB) WorkspaceLinksOf(ctx context.Context, of []ids.WorkspaceID) (map[ids.WorkspaceID][]linkstate.WorkspaceLink, error) {
	d.count("WorkspaceLinksOf")
	return d.inner.WorkspaceLinksOf(ctx, of)
}

// WorkspaceDir is no store call for a workspace asked for before: this daemon
// serves every workspace here, and the store keeps a served one's directory in
// memory (wsm, TestAServedWorkspacesDirectoryIsReadOnce).
func (d *tallyDB) WorkspaceDir(ctx context.Context, id ids.WorkspaceID) (string, error) {
	d.mu.Lock()
	kept := d.dirs[id]
	d.dirs[id] = true
	d.mu.Unlock()
	if !kept {
		d.count("WorkspaceDir")
	}
	return d.inner.WorkspaceDir(ctx, id)
}

// talliedStore counts every store call h's orchestrator makes from here on.
func talliedStore(h *harness) *tallyDB {
	d := &tallyDB{inner: h.db, calls: map[string]int{}, dirs: map[ids.WorkspaceID]bool{}}
	h.o.deps.DB = rosterQueueDB{DB: d, o: h.o}
	return d
}

// reset forgets the calls counted so far, keeping which directories are kept.
func (d *tallyDB) reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = map[string]int{}
}

// fillLine puts N merges in line on the harness's queue, each on a workspace
// of its own.
func fillLine(t *testing.T, h *harness, n int) {
	t.Helper()
	for i := range n {
		ws := ids.WorkspaceID(fmt.Sprintf("ws-line-%02d", i))
		h.registerOther(ws, fmt.Sprintf("line-%02d", i), fmt.Sprintf("line-%02d", i))
		if err := h.o.Enqueue(context.Background(), Request{Workspace: ws, By: RequestedByUser}); err != nil {
			t.Fatalf("enqueueing %s: %v", ws, err)
		}
	}
}

// A REDRAW'S STORE CALLS DO NOT GROW WITH THE LINE. Before 2026-12-24 each
// merge in line cost seven of its own (its row for the view and for each of
// its two records' loggers, its creation job three times, its links), so a
// redraw of 70 merges made 504 calls on the store's one connection.
func TestARedrawsStoreCallsDoNotGrowWithTheLine(t *testing.T) {
	const redrawCalls = 19
	for _, inLine := range []int{1, 70} {
		t.Run(fmt.Sprintf("%d in line", inLine), func(t *testing.T) {
			// Arrange: a queue drawn before, as every redraw but the first finds it.
			h := newHarness(t)
			h.keyRegisteredRepo()
			fillLine(t, h, inLine)
			db := talliedStore(h)
			h.o.redraw(context.Background(), h.repoKey())
			db.reset()

			// Act
			h.o.redraw(context.Background(), h.repoKey())

			// Assert
			if n, by := db.total(); n != redrawCalls {
				t.Fatalf("a redraw of %d merges made %d store calls, want %d: %s", inLine, n, redrawCalls, by)
			}
		})
	}
}

func TestASecondRedrawOfAnUnchangedQueueWritesNothing(t *testing.T) {
	// Arrange: a queue redrawn onto a record that keeps what it is given.
	h := newHarness(t)
	h.keyRegisteredRepo()
	h.feed.held = map[string]*frontendv1.FeedRow{}
	threeInLine(t, h)
	h.o.redraw(context.Background(), h.repoKey())
	rows, facts, redraws := rowsPushed(h), factsTold(h), len(h.meter.redrawn())

	// Act
	again := h.o.redraw(context.Background(), h.repoKey())

	// Assert: the head and the queue tab of each merge stand as they are.
	if again {
		t.Fatal("the redraw asked to run again though no merge moved")
	}
	if got := rowsPushed(h); got != rows {
		t.Fatalf("the redraw wrote %d rows, want none", got-rows)
	}
	if got := factsTold(h); got != facts {
		t.Fatalf("the redraw told %d facts, want none", got-facts)
	}
	measured := h.meter.redrawn()[redraws:]
	if len(measured) != 1 || measured[0] != (queueRedraw{repository: string(theRepository), skipped: 6}) {
		t.Fatalf("measured %+v, want one redraw of six rows skipped", measured)
	}
}

func TestARedrawWritesOnlyTheRowsThatChanged(t *testing.T) {
	// Arrange: one of three merges in line is renamed since the last redraw,
	// which every queue tab names.
	h := newHarness(t)
	h.feed.held = map[string]*frontendv1.FeedRow{}
	threeInLine(t, h)
	h.o.redraw(context.Background(), h.repoKey())
	h.db.mu.Lock()
	renamed := h.db.workspaces["ws-2"]
	renamed.Name = "renamed"
	h.db.workspaces["ws-2"] = renamed
	h.db.mu.Unlock()

	// Act
	did, err := h.o.republishQueue(context.Background(), h.repoKey())

	// Assert: three tabs are written and three heads are not.
	if err != nil || did != (redrawn{drawn: 3, skipped: 3}) {
		t.Fatalf("republishQueue = %+v, %v; want the three queue tabs written and the three heads skipped", did, err)
	}
}

func TestAFailedRedrawIsRecordedByWhatEndedIt(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		wantLevel string
		wantText  string
	}{
		{name: "a read that failed", err: errors.New("database is locked"), wantLevel: dlog.LevelError, wantText: "could not redraw the merge queue; its bubbles stand as they were last drawn"},
		{name: "a read its context cut", err: context.Canceled, wantLevel: dlog.LevelInfo, wantText: "the merge queue's redraw was cut short, its context ending first; its bubbles stand as they were last drawn"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			enqueue(t, h)
			h.db.mu.Lock()
			h.db.headsErr = tt.err
			h.db.mu.Unlock()

			// Act
			again := h.o.redraw(context.Background(), h.repoKey())

			// Assert
			if again {
				t.Fatal("the failed redraw asked to run again")
			}
			recs := dlog.FilterRecords(h.logs.Records(), dlog.RecordQuery{Operation: opRedraw})
			if len(recs) != 1 || recs[0].Level != tt.wantLevel || recs[0].Message != tt.wantText ||
				recs[0].Context["repo"] != string(h.repoKey()) || !strings.Contains(fmt.Sprint(recs[0].Context["error"]), tt.err.Error()) {
				t.Fatalf("records = %+v, want one at %s naming the queue and the cause", recs, tt.wantLevel)
			}
		})
	}
}

func TestAMergeLandsThoughItsQueueCannotBeDrawn(t *testing.T) {
	// Arrange: every redraw from here on fails.
	h := newHarness(t)
	h.emacsRepo()
	h.landsCleanly("abc123def4567")
	enqueue(t, h)
	h.db.mu.Lock()
	h.db.headsErr = errors.New("database is locked")
	h.db.mu.Unlock()

	// Act
	if err := h.admit(context.Background()); err != nil {
		t.Fatalf("admit: %v", err)
	}

	// Assert
	if got := h.footer.last().State; got != StateMerged {
		t.Fatalf("state = %q, want the merge landed", got)
	}
	if _, ok := h.recordFor(dlog.LevelError, opRedraw); !ok {
		t.Fatalf("records = %+v, want the failed redraw at ERROR", h.logs.Records())
	}
}

// heldRedraw makes h asynchronous, holds the next redraw between reading its
// queue and drawing its first row, asks for it, and waits until it stands
// there. Closing the channel it answers lets the redraw go on.
func heldRedraw(t *testing.T, h *harness) (release chan struct{}, drawn <-chan struct{}) {
	t.Helper()
	h.o.async = true
	release = make(chan struct{})
	entered := make(chan struct{})
	var once sync.Once
	h.db.mu.Lock()
	h.db.onHeadsRead = func() {
		once.Do(func() {
			close(entered)
			<-release
		})
	}
	h.db.mu.Unlock()
	drawn = h.o.redrawQueue(context.Background(), h.repoKey())
	receiveWithin(t, entered, "the redraw reading its line")
	return release, drawn
}

func TestRedrawsAskedForDuringOneFoldIntoOneMoreThatReadsTheQueueAfresh(t *testing.T) {
	// Arrange: a redraw that read its queue running.
	h := newHarness(t)
	enqueue(t, h)
	redraws := len(h.meter.redrawn())
	release, first := heldRedraw(t, h)
	h.db.mu.Lock()
	h.db.paused[h.repoKey()] = true
	h.db.mu.Unlock()

	// Act
	var folded []<-chan struct{}
	for range 5 {
		folded = append(folded, h.o.redrawQueue(context.Background(), h.repoKey()))
	}

	// Assert
	for _, drawn := range append(folded, first) {
		if isClosed(drawn) {
			t.Fatal("a request was answered while the redraw it waits on is held")
		}
	}
	close(release)
	receiveWithin(t, first, "the held redraw ending")
	for _, drawn := range folded {
		receiveWithin(t, drawn, "the folded redraw ending")
	}
	h.o.live.Wait()
	if got := len(h.meter.redrawn()) - redraws; got != 2 {
		t.Fatalf("%d redraws ran, want the held one and one more for the five asked for meanwhile", got)
	}
	if lastMergeOf(t, h, theWorkspace).GetUpdate().GetPaused() == nil {
		t.Fatal("the head does not say paused, want the second redraw to have read the queue afresh")
	}
}

func TestARedrawAskedForWhileTheDaemonExitsIsRefusedAndRecorded(t *testing.T) {
	// Arrange
	h := newHarness(t)
	enqueue(t, h)
	h.o.async = true
	h.o.Drain(context.Background())
	redraws := len(h.meter.redrawn())

	// Act
	drawn := h.o.redrawQueue(context.Background(), h.repoKey())

	// Assert
	receiveWithin(t, drawn, "the refused redraw's answer")
	h.o.live.Wait()
	if got := len(h.meter.redrawn()); got != redraws {
		t.Fatalf("%d redraws ran after the drain, want none", got-redraws)
	}
	if !loggedLike(h, logLike{level: dlog.LevelInfo, op: opRedraw, text: "the daemon is exiting", context: map[string]string{"repo": string(h.repoKey())}}) {
		t.Fatalf("records = %+v, want the refusal recorded", h.logs.Records())
	}
}

func TestTheDrainCutsTheRedrawRunningAndDropsTheOneOwed(t *testing.T) {
	// Arrange: a redraw under way, and one more owed for a change since.
	h := newHarness(t)
	h.o.drainBound = waitBound
	enqueue(t, h)
	release, _ := heldRedraw(t, h)
	owed := h.o.redrawQueue(context.Background(), h.repoKey())
	rows, redraws := rowsPushed(h), len(h.meter.redrawn())
	drained := make(chan int, 1)

	// Act
	go func() {
		h.o.Drain(context.Background())
		drained <- len(h.o.redraws.refuse())
	}()

	receiveWithin(t, owed, "the owed redraw dropped")
	if len(drained) != 0 {
		t.Fatal("the drain returned with a redraw still reading the state client")
	}
	close(release)

	// Assert
	if working := receiveWithin(t, drained, "the drain"); working != 0 {
		t.Fatalf("%d redraws still ran once the drain returned, want none", working)
	}
	h.o.live.Wait()
	if got := rowsPushed(h); got != rows {
		t.Fatalf("the cut redraw drew %d rows, want none: the next daemon draws the queue", got-rows)
	}
	if got := len(h.meter.redrawn()); got != redraws {
		t.Fatalf("%d redraws ended whole after the drain began, want none", got-redraws)
	}
	if recs := dlog.FilterRecords(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelError}); len(recs) != 0 {
		t.Fatalf("error records = %+v, want none: a cut redraw is the exit's", recs)
	}
	if _, ok := h.recordFor(dlog.LevelInfo, opRedraw); !ok {
		t.Fatalf("records = %+v, want the cut redraw at INFO", h.logs.Records())
	}
	if rec, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Operation: "daemon.merge.drain", Message: "the merge drain cut the redraws of the merge queues under way"}); !ok || rec.Context["queues"] != 1 {
		t.Fatalf("record = %+v (found %v), want the cut of one queue's redraws", rec, ok)
	}
}

func TestARedrawStopsAtTheMergeItsContextEndedOn(t *testing.T) {
	// Arrange
	h := newHarness(t)
	enqueue(t, h)
	ctx, cancel := context.WithCancel(context.Background())
	h.db.onHeadsRead = cancel

	// Act
	did, err := h.o.republishQueue(ctx, h.repoKey())

	// Assert
	if !errors.Is(err, context.Canceled) || did != (redrawn{}) {
		t.Fatalf("republishQueue = %+v, %v; want its context's end with nothing drawn", did, err)
	}
}

func TestARedrawTheDrainGivesUpIsAnErrorAndDrawsNothingMore(t *testing.T) {
	tests := []struct {
		name string
		// arrange answers the context the drain is asked under.
		arrange func(h *harness) context.Context
		want    string
	}{
		{name: "its bound is spent", arrange: func(h *harness) context.Context {
			h.o.drainBound = time.Nanosecond
			return context.Background()
		}, want: "the redraw of a merge queue outlived the drain's bound; the state client closes under it"},
		{name: "it is cancelled", arrange: func(h *harness) context.Context {
			h.o.drainBound = waitBound
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx
		}, want: "the drain was cancelled while a merge queue was being redrawn; the state client closes under it"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a redraw that never gets past its read.
			h := newHarness(t)
			enqueue(t, h)
			ctx := tt.arrange(h)
			release, _ := heldRedraw(t, h)

			// Act
			h.o.Drain(ctx)

			// Assert
			rows := rowsPushed(h)
			close(release)
			h.o.live.Wait()
			if got := rowsPushed(h); got != rows {
				t.Fatalf("the cut redraw drew %d rows after the drain gave up the state client, want none", got-rows)
			}
			if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: "daemon.merge.drain", Message: tt.want}); !ok {
				t.Fatalf("records = %+v, want the redraw given up at ERROR", h.logs.Records())
			}
			if _, ok := h.recordFor(dlog.LevelInfo, opRedraw); !ok {
				t.Fatalf("records = %+v, want the cut redraw at INFO", h.logs.Records())
			}
		})
	}
}

// A REDRAW NEVER DRAWS OVER WHAT STOOD AFTER IT READ THE QUEUE: each case is
// one thing that can happen to a merge between the two.
func TestARedrawLeavesAMergeThatMovedOnUnderIt(t *testing.T) {
	tests := []struct {
		name string
		move func(t *testing.T, h *harness, ledger ids.LeaseID)
		// wantAgain is whether another redraw must draw the merge.
		wantAgain bool
	}{
		{name: "its run drew its head", wantAgain: true, move: func(_ *testing.T, h *harness, ledger ids.LeaseID) {
			h.o.publishHead(theWorkspace, ledger, branchLineOf("feature", "master"), 1, headMerging, headRun)
		}},
		{name: "its facts changed", wantAgain: true, move: func(_ *testing.T, h *harness, _ ids.LeaseID) {
			h.o.publish(h.repoKey(), theWorkspace, MergeFacts{State: StateMerging, Step: mergeapi.StepTesting, QueuedAt: h.clock()})
		}},
		{name: "it stands under another ledger", wantAgain: true, move: func(_ *testing.T, h *harness, _ ids.LeaseID) {
			h.o.mu.Lock()
			defer h.o.mu.Unlock()
			h.o.ledgerOf[theWorkspace] = "lease-later"
		}},
		{name: "it has no bubble here any more", wantAgain: true, move: func(_ *testing.T, h *harness, _ ids.LeaseID) { h.o.forgetMoved(theWorkspace) }},
		{name: "a run took it", wantAgain: true, move: func(t *testing.T, h *harness, _ ids.LeaseID) { liveRun(t, h, theWorkspace) }},
		{name: "it was handed to another daemon", move: func(t *testing.T, h *harness, _ ids.LeaseID) {
			forgetTakeBackAtCleanup(t, h, theWorkspace)
			h.o.mu.Lock()
			h.o.takenAway[theWorkspace] = suspendPause
			h.o.mu.Unlock()
			h.o.forgetMoved(theWorkspace)
		}},
		{name: "it is leaving its queue", move: func(_ *testing.T, h *harness, ledger ids.LeaseID) {
			h.o.mu.Lock()
			defer h.o.mu.Unlock()
			h.o.leaving[ledger] = true
		}},
		{name: "it stepped aside to be repaired", move: func(_ *testing.T, h *harness, _ ids.LeaseID) {
			h.o.mu.Lock()
			defer h.o.mu.Unlock()
			h.o.remediating[theWorkspace] = &remediation{}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			enqueue(t, h)
			ledger, _ := h.o.leaseOf(theWorkspace)
			var rows, facts int
			h.db.onHeadsRead = func() {
				tt.move(t, h, ledger)
				rows, facts = rowsPushed(h), factsTold(h)
			}

			// Act
			did, err := h.o.republishQueue(context.Background(), h.repoKey())

			// Assert
			if err != nil || did != (redrawn{stale: tt.wantAgain}) {
				t.Fatalf("republishQueue = %+v, %v; want nothing drawn and again %v", did, err, tt.wantAgain)
			}
			if gotRows, gotFacts := rowsPushed(h), factsTold(h); gotRows != rows || gotFacts != facts {
				t.Fatalf("the redraw wrote %d rows and told %d facts over the merge that moved on, want neither", gotRows-rows, gotFacts-facts)
			}
		})
	}
}

func TestAnEndedBubbleIsNeverDrawnAgainByARedraw(t *testing.T) {
	// Arrange: the merge's head resolved, its queue entry still standing.
	h := newHarness(t)
	enqueue(t, h)
	ledger, _ := h.o.leaseOf(theWorkspace)
	h.o.publishHead(theWorkspace, ledger, branchLineOf("feature", "master"), 1, failedHead(), headRun)
	rows := rowsPushed(h)

	// Act
	did, err := h.o.republishQueue(context.Background(), h.repoKey())

	// Assert
	if err != nil || did != (redrawn{}) {
		t.Fatalf("republishQueue = %+v, %v; want nothing drawn and no other redraw", did, err)
	}
	if got := rowsPushed(h); got != rows {
		t.Fatalf("the redraw wrote %d rows of an ended bubble, want none", got-rows)
	}
}

func TestARedrawIsRunAgainForAMergeThatMovedUnderIt(t *testing.T) {
	// Arrange: the merge's facts change once, under the first redraw.
	h := newHarness(t)
	enqueue(t, h)
	var once sync.Once
	h.db.onHeadsRead = func() {
		once.Do(func() {
			h.o.publish(h.repoKey(), theWorkspace, MergeFacts{State: StateMerging, Step: mergeapi.StepTesting, QueuedAt: h.clock()})
		})
	}
	redraws := len(h.meter.redrawn())

	// Act
	h.o.redrawQueue(context.Background(), h.repoKey())

	// Assert
	if got := len(h.meter.redrawn()) - redraws; got != 2 {
		t.Fatalf("%d redraws ran, want the one the merge moved under and one more", got)
	}
	if got := h.factsOf(theWorkspace); got.State != StateQueued || got.QueuePlace != 1 {
		t.Fatalf("facts = %+v, want the merge drawn standing in line", got)
	}
}

func TestTheSightForgetsWhatNoMergeIsKeyedBy(t *testing.T) {
	// Arrange
	h := newHarness(t)
	enqueue(t, h)
	ledger, _ := h.o.leaseOf(theWorkspace)
	h.o.mu.Lock()
	h.o.drawMoves = map[ids.LeaseID]uint64{ledger: 3, "lease-gone": 4}
	h.o.leaving = map[ids.LeaseID]bool{ledger: true, "lease-gone": true}
	h.o.mu.Unlock()

	// Act
	sight := h.o.sightLine()

	// Assert
	if want := (lineSight{theWorkspace: {ledger: ledger, moves: 3}}); !maps.Equal(sight, want) {
		t.Fatalf("sight = %+v, want %+v", sight, want)
	}
	if len(h.o.drawMoves) != 1 || len(h.o.leaving) != 1 || h.o.drawMoves[ledger] != 3 || !h.o.leaving[ledger] {
		t.Fatalf("moves %v, leaving %v; want only the keyed ledger's", h.o.drawMoves, h.o.leaving)
	}
}

func TestSameFacts(t *testing.T) {
	line := func(text string) *frontendv1.FooterStatusActivityMergeStep { return committingLine(text) }
	at := time.UnixMilli(5)
	base := MergeFacts{State: StateQueued, Step: mergeapi.StepEnqueued, QueuePlace: 1, Line: line("a"), LineAt: at, QueuedAt: at}
	tests := []struct {
		name   string
		change func(*MergeFacts)
		want   bool
	}{
		{name: "the same facts under another line's value", change: func(f *MergeFacts) { f.Line = line("a") }, want: true},
		{name: "the same instants in another zone", change: func(f *MergeFacts) { f.LineAt, f.QueuedAt = at.UTC(), at.UTC() }, want: true},
		{name: "another line", change: func(f *MergeFacts) { f.Line = line("b") }},
		{name: "another line's instant", change: func(f *MergeFacts) { f.LineAt = at.Add(1) }},
		{name: "another queued instant", change: func(f *MergeFacts) { f.QueuedAt = at.Add(1) }},
		{name: "another place", change: func(f *MergeFacts) { f.QueuePlace = 2 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			other := base
			tt.change(&other)

			// Act + Assert
			if got := sameFacts(base, other); got != tt.want {
				t.Fatalf("sameFacts = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAWaitForARedrawEndsWithItsContext(t *testing.T) {
	// Arrange
	gone := errors.New("the merge was abandoned")
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(gone)

	// Act
	err := awaitDrawn(ctx, make(chan struct{}))

	// Assert
	if !errors.Is(err, gone) {
		t.Fatalf("awaitDrawn = %v, want the context's cause", err)
	}
}

// THE QUEUE TAB STANDS FIRST IN THE BUBBLE: a merge whose queue tab was never
// drawn waits for it before its first step draws a tab.
func TestAMergeStartsOnlyOnceItsQueueTabStands(t *testing.T) {
	// Arrange: the merge's bubble holds no tab yet, its first redraw held.
	h := newHarness(t)
	enqueue(t, h)
	ledger, _ := h.o.leaseOf(theWorkspace)
	h.o.bubbleTabs.forget(ledger)
	r := steppedRun(h)
	r.lease = sessionstate.Lease{ID: ledger}
	release, _ := heldRedraw(t, h)
	placed := make(chan error, 1)

	// Act
	go func() { placed <- r.place(context.Background()) }()

	// Assert
	select {
	case err := <-placed:
		t.Fatalf("place = %v while the redraw is held, want it to wait", err)
	default:
	}
	close(release)
	if err := receiveWithin(t, placed, "the merge starting"); err != nil {
		t.Fatalf("place: %v", err)
	}
	if _, _, standing := h.o.bubbleTabs.standing(ledger, roundTabKey(TabQueue, 1)); !standing {
		t.Fatal("the merge started with no queue tab in its bubble")
	}
	h.o.live.Wait()
}

func TestAMergeCutBeforeItsQueueTabStandsStartsNoStep(t *testing.T) {
	// Arrange: the merge's bubble holds no tab yet, its first redraw held.
	h := newHarness(t)
	enqueue(t, h)
	ledger, _ := h.o.leaseOf(theWorkspace)
	h.o.bubbleTabs.forget(ledger)
	r := steppedRun(h)
	r.lease = sessionstate.Lease{ID: ledger}
	release, _ := heldRedraw(t, h)
	gone := errors.New("the merge was abandoned")
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(gone)

	// Act
	err := r.place(ctx)

	// Assert
	if !errors.Is(err, gone) {
		t.Fatalf("place = %v, want what cut the merge", err)
	}
	if _, started := h.recordFor(dlog.LevelInfo, "daemon.merge.start"); started {
		t.Fatal("the merge was recorded as started")
	}
	close(release)
	h.o.live.Wait()
}

// rowsPushed counts the rows the feed wrote, and factsTold the facts the
// footer was told.
func rowsPushed(h *harness) int {
	h.feed.mu.Lock()
	defer h.feed.mu.Unlock()
	return len(h.feed.rows)
}

func factsTold(h *harness) int {
	h.footer.mu.Lock()
	defer h.footer.mu.Unlock()
	return len(h.footer.facts)
}
