package merge

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/prototext"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/landingbound"
	statepkg "zettel/daemon/internal/state"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/logging/logsite"
)

// heldInGateForTransfer runs the harness's merge into its test gate and
// answers the gate's release and the pump's end.
func heldInGateForTransfer(t *testing.T, h *harness) (chan struct{}, <-chan error) {
	t.Helper()
	h.emacsRepo()
	h.landsCleanly(mergeSHA)
	inGate, release := make(chan struct{}), make(chan struct{})
	h.runner.before = func() {
		close(inGate)
		<-release
	}
	enqueue(t, h)
	done := admitAsync(h, context.Background())
	<-inGate
	return release, done
}

func TestATransferSuspendsTheRunningMergeAndKeepsWhatItsResumeNeeds(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	release, done := heldInGateForTransfer(t, h)
	t.Cleanup(func() { close(release) })

	// Act.
	err := h.o.SuspendForTransfer(context.Background(), theWorkspace)

	// Assert.
	if err != nil {
		t.Fatalf("SuspendForTransfer = %v, want the merge suspended", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("the pump was told %v, want no failure", err)
	}
	if _, held, _ := h.db.Lease(context.Background(), theWorkspace); !held {
		t.Fatal("the transfer released the merge's lease, want it left for the adopting daemon")
	}
	if step := recordedStep(t, h); step != TabTests {
		t.Fatalf("the record stands at %q, want %q", step, TabTests)
	}
	if record, found := recordWith(h, "info", "daemon.merge.transfer"); !found || record.Context["step"] != TabTests {
		t.Fatalf("the transfer's record is %+v (found %v), want the suspension naming its step", record, found)
	}
}

func TestATransferWaitsForTheMergesGitInFlight(t *testing.T) {
	// Arrange: a landing held inside its fast-forward.
	h := newHarness(t)
	h.emacsRepo()
	h.landsCleanly(mergeSHA)
	h.gatePasses("daemon")
	entered, release := h.git.hold("fast_forward")
	enqueue(t, h)
	done := admitAsync(h, context.Background())
	<-entered
	h.o.onGitStopWait = func() { close(release) }

	// Act.
	err := h.o.SuspendForTransfer(context.Background(), theWorkspace)
	<-done

	// Assert.
	if err != nil || len(h.git.fastForwards) != 1 {
		t.Fatalf("SuspendForTransfer = %v with fast-forwards %v, want the one in flight finished", err, h.git.fastForwards)
	}
}

func TestAWorkspaceHandedAwayHasNoMergeAdmittedHere(t *testing.T) {
	// Arrange: a queued merge whose workspace moved.
	h := newHarness(t)
	enqueue(t, h)
	if err := h.o.SuspendForTransfer(context.Background(), theWorkspace); err != nil {
		t.Fatalf("SuspendForTransfer: %v", err)
	}

	// Act.
	ran, err := h.o.pumpOnce(context.Background(), h.repoKey())

	// Assert.
	if err != nil || ran {
		t.Fatalf("pumpOnce = (%v, %v), want nothing admitted for a workspace another daemon serves", ran, err)
	}
}

func TestAMergeAdmittedElsewhereHoldsItsRepositorysSlot(t *testing.T) {
	// Arrange: one merge admitted by another daemon, one queued behind it.
	h := newHarness(t)
	h.register("ws-2", "ws-two")
	enqueue(t, h)
	enqueueWorkspace(t, h, "ws-2")
	if err := h.db.AdmitMerge(context.Background(), h.repoKey(), theWorkspace); err != nil {
		t.Fatalf("AdmitMerge: %v", err)
	}

	// Act.
	ran, err := h.o.pumpOnce(context.Background(), h.repoKey())

	// Assert.
	if err != nil || ran {
		t.Fatalf("pumpOnce = (%v, %v), want nothing admitted behind a merge in flight elsewhere", ran, err)
	}
}

func TestATransferWithdrawsARequestWaitingForItsTurnLeavingItRecorded(t *testing.T) {
	// Arrange: a request waiting for its turn to end.
	h := newHarness(t)
	if err := h.db.RequestMerge(context.Background(), h.repoKey(), theWorkspace, ownBranch, h.clock()); err != nil {
		t.Fatalf("RequestMerge: %v", err)
	}
	h.o.awaitRequestingTurn(theWorkspace, h.repoKey())

	// Act.
	if err := h.o.SuspendForTransfer(context.Background(), theWorkspace); err != nil {
		t.Fatalf("SuspendForTransfer: %v", err)
	}

	// Assert.
	h.o.mu.Lock()
	_, waiting := h.o.requested[theWorkspace]
	h.o.mu.Unlock()
	if waiting {
		t.Fatal("the request's wait stands here after its workspace moved")
	}
	if state, _ := h.entryState(); state != mergestate.MergeRequested {
		t.Fatalf("entry state = %v, want the request still recorded for the adopting daemon", state)
	}
}

func TestTheAdoptingDaemonResumesASuspendedMergeInTheSameBubble(t *testing.T) {
	// Arrange: a merge suspended for its transfer, and the successor.
	h := newHarness(t)
	release, done := heldInGateForTransfer(t, h)
	if err := h.o.SuspendForTransfer(context.Background(), theWorkspace); err != nil {
		t.Fatalf("SuspendForTransfer: %v", err)
	}
	<-done
	lease, _, _ := h.db.Lease(context.Background(), theWorkspace)
	h.runner.mu.Lock()
	h.runner.before = nil
	h.runner.mu.Unlock()
	h.gatePasses("daemon")
	// The gate's run goes on on the test service across the transfer, and
	// passes there.
	close(release)
	h.git.ancestry["0000000000000000000000000000000000000000>feature"] = true
	h.restart(t)

	// Act.
	if err := h.o.AdoptWorkspace(context.Background(), theWorkspace); err != nil {
		t.Fatalf("AdoptWorkspace: %v", err)
	}
	if err := h.admit(context.Background()); err != nil {
		t.Fatalf("the resumed merge ended on: %v", err)
	}

	// Assert.
	if facts := h.footer.last(); facts.State != StateMerged {
		t.Fatalf("the merge stands at %q (%s), want it landed", facts.State, facts.Detail)
	}
	for _, id := range h.feed.headIDs() {
		if id != headIDOf(lease.ID) {
			t.Fatalf("a head was drawn as %s, want every head the transferred merge's own", id)
		}
	}
}

func TestATakenBackTransferResumesItsMergeHere(t *testing.T) {
	// Arrange: a merge suspended for a transfer that did not land.
	h := newHarness(t)
	release, done := heldInGateForTransfer(t, h)
	if err := h.o.SuspendForTransfer(context.Background(), theWorkspace); err != nil {
		t.Fatalf("SuspendForTransfer: %v", err)
	}
	<-done
	h.runner.mu.Lock()
	h.runner.before = nil
	h.runner.mu.Unlock()
	h.gatePasses("daemon")
	// The gate's run goes on on the test service across the transfer, and
	// passes there.
	close(release)
	h.git.ancestry["0000000000000000000000000000000000000000>feature"] = true

	// Act.
	if err := h.o.AdoptWorkspace(context.Background(), theWorkspace); err != nil {
		t.Fatalf("AdoptWorkspace: %v", err)
	}
	if err := h.admit(context.Background()); err != nil {
		t.Fatalf("the resumed merge ended on: %v", err)
	}

	// Assert.
	if facts := h.footer.last(); facts.State != StateMerged {
		t.Fatalf("the merge stands at %q (%s), want it landed here", facts.State, facts.Detail)
	}
	if started := h.tests.started(); len(started) != 1 {
		t.Fatalf("started %d runs, want the one the transfer left going", len(started))
	}
}

// queuedLedger reads the ledger identity the harness workspace's queued merge
// carries on its row.
func queuedLedger(t *testing.T, h *harness) ids.LeaseID {
	t.Helper()
	entries, _ := h.db.MergeQueue(context.Background(), h.repoKey())
	for _, entry := range entries {
		if entry.Workspace == theWorkspace {
			if entry.Ledger == "" {
				t.Fatal("the queued merge's row carries no ledger identity")
			}
			return entry.Ledger
		}
	}
	t.Fatal("the harness workspace has no queue entry")
	return ""
}

// A queued merge has its bubble, pinned to the feed's bottom (owner ruling,
// 2026-10-10); a restart and a handover draw it again under the identity it
// was queued under, still pinned.

// queuedHeadsAre fails unless HEADS is a non-empty run of LEDGER's head, every
// one published pinned.
func queuedHeadsAre(t *testing.T, heads []synthesized, ledger ids.LeaseID) {
	t.Helper()
	if len(heads) == 0 {
		t.Fatal("no bubble was drawn for the queued merge")
	}
	for _, head := range heads {
		if id := prototext.Format(head.Row.GetId()); id != headIDOf(ledger) || !head.Pinned {
			t.Fatalf("drew %s (pinned %v), want the bubble the merge waited in, %s, pinned", id, head.Pinned, headIDOf(ledger))
		}
	}
}

func TestARestartRedrawsAQueuedMergeInTheBubbleItWaitedIn(t *testing.T) {
	// Arrange: a merge waiting in a paused queue.
	h := newHarness(t)
	h.db.paused[h.repoKey()] = true
	enqueue(t, h)
	ledger := queuedLedger(t, h)
	before := len(h.feed.headIDs())
	h.restart(t)

	// Act.
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	// Assert.
	queuedHeadsAre(t, h.feed.headPublications()[before:], ledger)
	if got, ok := h.o.leaseOf(theWorkspace); !ok || got != ledger {
		t.Fatalf("the recovered merge's identity = %q (%v), want %q", got, ok, ledger)
	}
}

func TestAHandoverRedrawsAQueuedMergeInTheBubbleItWaitedIn(t *testing.T) {
	// Arrange: a merge waiting in a paused queue, its workspace handed over.
	h := newHarness(t)
	h.db.paused[h.repoKey()] = true
	enqueue(t, h)
	ledger := queuedLedger(t, h)
	if err := h.o.SuspendForTransfer(context.Background(), theWorkspace); err != nil {
		t.Fatalf("SuspendForTransfer: %v", err)
	}
	before := len(h.feed.headIDs())
	h.restart(t)

	// Act.
	if err := h.o.AdoptWorkspace(context.Background(), theWorkspace); err != nil {
		t.Fatalf("AdoptWorkspace: %v", err)
	}

	// Assert.
	queuedHeadsAre(t, h.feed.headPublications()[before:], ledger)
	if got, ok := h.o.leaseOf(theWorkspace); !ok || got != ledger {
		t.Fatalf("the adopted merge's identity = %q (%v), want %q", got, ok, ledger)
	}
}

func TestAQueuedMergeAnEarlierBuildRecordedIsGivenABubble(t *testing.T) {
	// Arrange: a queued row with no ledger identity, as an earlier build
	// wrote it.
	h := newHarness(t)
	h.db.paused[h.repoKey()] = true
	if err := h.db.RequestMerge(context.Background(), h.repoKey(), theWorkspace, ownBranch, h.clock()); err != nil {
		t.Fatalf("RequestMerge: %v", err)
	}
	h.db.mu.Lock()
	h.db.queues[h.repoKey()][0].State = mergestate.MergeQueued
	h.db.mu.Unlock()

	// Act.
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	// Assert.
	if _, has := h.o.leaseOf(theWorkspace); !has {
		t.Fatal("the earlier build's queued merge was given no bubble")
	}
	if _, found := recordWith(h, "info", "daemon.merge.recover"); !found {
		t.Fatal("the fresh bubble was not recorded")
	}
}

func TestAMergeThatCannotBePutInLineHoldsNoBubble(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.db.queueErr = errors.New("disk full")

	// Act.
	err := h.o.Enqueue(context.Background(), Request{Workspace: theWorkspace, By: RequestedByUser})

	// Assert.
	if err == nil {
		t.Fatal("Enqueue succeeded with the queue write failing, want the failure")
	}
	if _, has := h.o.leaseOf(theWorkspace); has {
		t.Fatal("a merge that never took its place still holds a bubble identity")
	}
}

// TestASuccessorAdoptingBehindAMergeRunningInTheIncumbentAdmitsNothingQuietly
// covers the two-daemon window of a handover: the successor takes a workspace
// whose repository's merge still runs in the incumbent. Its admission stops
// at the durable "admitted elsewhere" fact, before the repository's kernel
// lock is ever tried, so nothing is admitted and nothing is warned.
func TestASuccessorAdoptingBehindAMergeRunningInTheIncumbentAdmitsNothingQuietly(t *testing.T) {
	// Arrange: the incumbent's merge held in its gate, a second workspace's
	// merge queued behind it, and the successor over the same state.
	h := newHarness(t)
	h.register("ws-2", "ws-two")
	release, done := heldInGateForTransfer(t, h)
	t.Cleanup(func() {
		close(release)
		<-done
	})
	enqueueWorkspace(t, h, "ws-2")
	successor, err := newOrchestrator(h.deps())
	if err != nil {
		t.Fatalf("building the successor: %v", err)
	}

	// Act.
	if err := successor.AdoptWorkspace(context.Background(), "ws-2"); err != nil {
		t.Fatalf("AdoptWorkspace: %v", err)
	}
	ran, err := successor.pumpOnce(context.Background(), h.repoKey())

	// Assert.
	if err != nil || ran {
		t.Fatalf("pumpOnce = (%v, %v), want nothing admitted behind the incumbent's merge", ran, err)
	}
	if record, found := recordWith(h, "debug", "daemon.merge.admit"); !found || !strings.Contains(record.Message, "admitted elsewhere") {
		t.Fatalf("the admission's record is %+v (found %v), want it stopped at the merge admitted elsewhere", record, found)
	}
	for _, level := range []string{"warn", "error"} {
		if records := recordsAtLevel(h, level); len(records) > 0 {
			t.Fatalf("the successor wrote %s records %v, want none", level, records)
		}
	}
}

func TestTheFirstSuspensionOfARunStands(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	r := &run{o: h.o}
	h.o.mu.Lock()
	r.suspendLocked(suspendPause)

	// Act: the daemon's exit arrives under the paused merge.
	r.suspendLocked(suspendExit)
	h.o.mu.Unlock()

	// Assert.
	why, suspended := r.suspendedFor()
	if !suspended || why.by != suspendPause.by {
		t.Fatalf("suspendedFor = %q, %v; want the pause that took the run", why.by, suspended)
	}
}

func TestARunNoSuspensionTookIsNotSuspended(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	r := &run{o: h.o}

	// Act.
	_, suspended := r.suspendedFor()

	// Assert.
	if suspended {
		t.Fatal("suspendedFor reports a suspension no one made")
	}
}

func TestASuspensionLeavesAnAbandonedRunToItsEnd(t *testing.T) {
	// Arrange: the run was abandoned before the pause reached it, and has
	// ended.
	h := newHarness(t)
	r := liveRun(t, h, theWorkspace)
	h.o.mu.Lock()
	r.abandonedBy = CauseUserDrop
	h.o.mu.Unlock()
	close(r.finished)

	// Act.
	err := h.o.suspendFor(context.Background(), theWorkspace, suspendPause, h.o.ownEndsBy(), nil)

	// Assert.
	if err != nil {
		t.Fatalf("suspendFor = %v, want the abandoned run left to its end", err)
	}
	if _, suspended := r.suspendedFor(); suspended {
		t.Fatal("the pause took a run that was already abandoned")
	}
	if !loggedLike(h, logLike{level: "info", op: "daemon.merge.pause", text: "the merge was abandoned before the suspension took it",
		context: map[string]string{dlog.KeyWorkspaceID: string(theWorkspace), "cause": string(CauseUserDrop)}}) {
		t.Fatalf("no record of the abandoned run left alone: %v", h.logs.Records())
	}
}

func TestAHeldQueueSuspendsItsRunningMergesInWorkspaceOrder(t *testing.T) {
	// Arrange: two runs of the held repository, both abandoned and ended, so
	// each suspension records its own end and returns at once.
	h := newHarness(t)
	for _, ws := range []ids.WorkspaceID{"ws-b", "ws-a"} {
		r := liveRun(t, h, ws)
		h.o.mu.Lock()
		r.abandonedBy = CauseUserDrop
		h.o.mu.Unlock()
		close(r.finished)
	}

	// Act.
	err := h.o.suspendHeld(context.Background(), []mergestate.RepoKey{h.repoKey()}, suspendPause)

	// Assert.
	if err != nil {
		t.Fatalf("suspendHeld = %v, want both runs left to their ends", err)
	}
	var order []string
	for _, rec := range h.logs.Records() {
		if rec.Operation == "daemon.merge.pause" && strings.HasPrefix(rec.Message, "the merge was abandoned before the suspension took it") {
			order = append(order, fmt.Sprint(rec.Context[dlog.KeyWorkspaceID]))
		}
	}
	if !slices.Equal(order, []string{"ws-a", "ws-b"}) {
		t.Fatalf("suspension order = %v, want [ws-a ws-b]", order)
	}
}

func TestLetGoBoundCoversAGitStopAndTheStoresWrites(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.o.drainBound, h.o.gitBound = 2*time.Second, 10*time.Second

	// Act
	got := h.o.letGoBound()

	// Assert
	if want := 12 * time.Second; got != want {
		t.Fatalf("letGoBound = %v, want %v", got, want)
	}
}

func TestOwnEndBoundCoversTheRemovalOfTwoWorktrees(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.o.drainBound, h.o.gitBound = 2*time.Second, 10*time.Second

	// Act
	got := h.o.ownEndBound()

	// Assert
	if want := 22 * time.Second; got != want {
		t.Fatalf("ownEndBound = %v, want %v: git's bound for each worktree and the drain's for the store", got, want)
	}
}

// TestTheOwnEndBoundInProductionIsTheSharedOne holds the wait to the number
// rollout.DefaultAdoptionWaitBound is derived from: a wait that grew here alone
// would again outlast the caller waiting for the transfer around it.
func TestTheOwnEndBoundInProductionIsTheSharedOne(t *testing.T) {
	// Arrange: no test override of either bound.
	h := newHarness(t)
	h.o.drainBound, h.o.gitBound = 0, 0

	// Act
	got := h.o.ownEndBound()

	// Assert
	if got != landingbound.End {
		t.Fatalf("ownEndBound = %v, want landingbound.End, %v", got, landingbound.End)
	}
}

func TestAwaitEndWaitsPastTheDrainBoundForALandingToEnd(t *testing.T) {
	// Arrange: the drain's bound is gone at once, and the landing ends while
	// the suspension waits.
	h := newHarness(t)
	h.o.drainBound, h.o.gitBound = time.Nanosecond, time.Minute
	done := make(chan struct{})
	go close(done)

	// Act
	err := h.o.awaitEnd(context.Background(), h.logs.Global(), suspendTransfer.op, theWorkspace, dlog.Context{}, done, h.o.ownEndsBy(), ownEnd{
		refusal: "merge: %s outlived %s", late: logsite.Msg("the landing outlived the bound"), ended: logsite.Msg("the landing ended")})

	// Assert
	if err != nil {
		t.Fatalf("awaitEnd = %v, want the landing's end waited for", err)
	}
}

func TestASuspensionWaitsNoLongerForAnEndOnceItsCallerIsGone(t *testing.T) {
	// Arrange: the abandoned run never ends, and the bound is far off.
	h := newHarness(t)
	h.o.drainBound, h.o.gitBound = time.Hour, time.Hour
	r := liveRun(t, h, theWorkspace)
	h.o.mu.Lock()
	r.abandonedBy = CauseUserDrop
	h.o.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	err := h.o.suspendFor(ctx, theWorkspace, suspendTransfer, h.o.ownEndsBy(), nil)

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("suspendFor = %v, want the wait ended with its caller", err)
	}
}

func TestASuspensionWaitsPastTheDrainBoundForARebaseToLetGo(t *testing.T) {
	tests := []struct {
		name       string
		background bool
	}{
		{name: "the head's own rebase"},
		{name: "a waiting member's rebase", background: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the drain's bound is gone at once; the run lets go only
			// once the test has seen it cut, as a stopped rebase does.
			h := newHarness(t)
			h.o.drainBound, h.o.gitBound = time.Nanosecond, time.Minute
			r := liveRun(t, h, theWorkspace)
			r.background = tc.background
			go func() {
				<-r.ctx.Done()
				close(r.finished)
			}()

			// Act
			err := h.o.suspendFor(context.Background(), theWorkspace, suspendTransfer, h.o.ownEndsBy(), nil)

			// Assert
			if err != nil {
				t.Fatalf("suspendFor = %v, want the rebase let go", err)
			}
		})
	}
}

func TestAHeldMergeThatLetsGoLateIsTakenBack(t *testing.T) {
	tests := []struct {
		name    string
		readErr error
		level   string
		message string
		away    bool
	}{
		{name: "it is taken back once it lets go", level: "info",
			message: "a merge let go after its suspension's bound and is taken back"},
		{name: "a take-back that fails is an error", readErr: errors.New("store gone"), level: "error",
			message: "a merge that let go after its suspension's bound could not be taken back", away: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the pause's wait runs out while the merge still ends.
			h := newHarness(t)
			seedQueue(h, h.repoKey(), true)
			h.o.drainBound, h.o.gitBound = time.Nanosecond, time.Nanosecond
			r := liveRun(t, h, theWorkspace)
			err := h.o.suspendHeldOne(context.Background(), theWorkspace, suspendPause)
			var late *lateLetGoError
			if !errors.As(err, &late) {
				t.Fatalf("suspendHeldOne = %v, want the late merge's refusal", err)
			}
			h.o.mu.Lock()
			_, held := h.o.takenAway[theWorkspace]
			h.o.mu.Unlock()
			if !held {
				t.Fatal("the merge was taken back before it let go")
			}
			h.db.mu.Lock()
			h.db.allQueuesErr = tc.readErr
			h.db.mu.Unlock()

			// Act: a run leaves the register before it says it let go
			// (releaseInProcess).
			h.o.mu.Lock()
			delete(h.o.runsByWorkspace, theWorkspace)
			h.o.mu.Unlock()
			close(r.finished)
			h.o.live.Wait()

			// Assert
			h.o.mu.Lock()
			_, away := h.o.takenAway[theWorkspace]
			h.o.mu.Unlock()
			if away != tc.away {
				t.Fatalf("still taken away = %v, want %v", away, tc.away)
			}
			if !loggedLike(h, logLike{level: tc.level, op: suspendPause.op, text: tc.message, context: map[string]string{dlog.KeyWorkspaceID: string(theWorkspace)}}) {
				t.Fatalf("records = %+v, want %q at %s", h.logs.Records(), tc.message, tc.level)
			}
		})
	}
}

func TestASuspensionRefusesAnAbandonedRunThatDoesNotEndWithinItsBound(t *testing.T) {
	// Arrange: the abandoned run never ends.
	h := newHarness(t)
	h.o.drainBound, h.o.gitBound = time.Millisecond, time.Nanosecond
	r := liveRun(t, h, theWorkspace)
	h.o.mu.Lock()
	r.abandonedBy = CauseUserDrop
	h.o.mu.Unlock()

	// Act.
	err := h.o.suspendFor(context.Background(), theWorkspace, suspendPause, h.o.ownEndsBy(), nil)

	// Assert.
	if err == nil {
		t.Fatal("suspendFor answered nil for an abandoned run that never ended")
	}
	if _, suspended := r.suspendedFor(); suspended {
		t.Fatal("the refused pause still took the run")
	}
	if !loggedLike(h, logLike{level: "error", op: "daemon.merge.pause", text: "an abandoned merge did not end before the suspension's bound",
		context: map[string]string{dlog.KeyWorkspaceID: string(theWorkspace), "error": err.Error()}}) {
		t.Fatalf("no error record of the refusal: %v", h.logs.Records())
	}
}

func TestATakeBackWhoseHeldAbandonmentFailsAnswersTheFailure(t *testing.T) {
	// Arrange: a pause took the workspace, an abandonment is left for its
	// take-back, and the merge has no queue entry left to drop.
	h := newHarness(t)
	h.o.mu.Lock()
	h.o.takenAway[theWorkspace] = suspendPause
	h.o.abandonsAtTakeBack[theWorkspace] = CauseUserDrop
	h.o.mu.Unlock()

	// Act.
	err := h.o.AdoptWorkspace(context.Background(), theWorkspace)

	// Assert.
	if err == nil {
		t.Fatal("AdoptWorkspace answered nil though the abandonment it held could not end the merge")
	}
	h.o.mu.Lock()
	_, away := h.o.takenAway[theWorkspace]
	_, held := h.o.abandonsAtTakeBack[theWorkspace]
	h.o.mu.Unlock()
	if away || held {
		t.Fatalf("the take-back left the mark (%v) or the abandonment (%v) behind", away, held)
	}
	if !loggedLike(h, logLike{level: "info", op: "daemon.merge.adopt", text: "an abandonment that reached the merge while a suspension held it",
		context: map[string]string{dlog.KeyWorkspaceID: string(theWorkspace), "cause": string(CauseUserDrop)}}) {
		t.Fatalf("no record of the abandonment applied: %v", h.logs.Records())
	}
}

func TestATakeBackThatFailsLeavesTheWorkspaceThisDaemons(t *testing.T) {
	garbled := &statepkg.DecodeError{Table: "creation_jobs", Row: string(theWorkspace), Field: "layout", Err: errors.New("garbled")}
	locked := errors.New("database is locked")
	tests := []struct {
		name    string
		arrange func(h *harness)
		cause   error
		// owed is whether the take-back is left to try again, with the merge
		// held by nobody until then.
		owed   bool
		record logLike
	}{
		{name: "its merge cannot be taken up", arrange: func(h *harness) { h.db.jobDecodeErrs[theWorkspace] = garbled }, cause: garbled, owed: true,
			record: logLike{level: "error", op: "daemon.merge.adopt", text: "could not take up a merge",
				context: map[string]string{dlog.KeyWorkspaceID: string(theWorkspace), "state": mergestate.MergeQueued.String(), "holds_back_its_queue": "false"}}},
		{name: "the queues cannot be read", arrange: func(h *harness) { h.db.allQueuesErr = locked }, cause: locked, owed: true,
			record: logLike{level: "error", op: "daemon.merge.adopt", text: "could not read the merge queues to take the workspace's merges",
				context: map[string]string{dlog.KeyWorkspaceID: string(theWorkspace)}}},
		{name: "the live bubbles cannot be read", arrange: func(h *harness) { h.db.matchErr = locked }, cause: locked,
			record: logLike{level: "error", op: opLiveBubbles, text: "could not read the live merge heads the store holds"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a waiting merge whose workspace's transfer took it.
			h := newHarness(t)
			enqueue(t, h)
			if err := h.o.SuspendForTransfer(context.Background(), theWorkspace); err != nil {
				t.Fatalf("SuspendForTransfer: %v", err)
			}
			h.db.mu.Lock()
			tt.arrange(h)
			h.db.mu.Unlock()

			// Act
			err := h.o.AdoptWorkspace(context.Background(), theWorkspace)

			// Assert
			if !errors.Is(err, tt.cause) {
				t.Fatalf("AdoptWorkspace = %v, want %v answered", err, tt.cause)
			}
			// An owed take-back holds the merge under this daemon's own mark.
			if waits, held := h.o.awayOf(queuedEntry(theWorkspace)); waits.daemon != "" || held != tt.owed {
				t.Fatalf("the merge waits for %+v (%v), want no other daemon named and this one's own mark %v", waits, held, tt.owed)
			}
			if got := h.o.holds(theWorkspace); got == tt.owed {
				t.Fatalf("this daemon holds the merge: %v, want %v", got, !tt.owed)
			}
			if mark, owed := h.o.markOf(theWorkspace); owed != tt.owed || (owed && mark != suspendOwed.by) {
				t.Fatalf("the workspace is marked by %q (%v), want a take-back owed: %v", mark, owed, tt.owed)
			}
			if !loggedLike(h, tt.record) {
				t.Fatalf("no record of the failure: %+v", h.logs.Records())
			}
		})
	}
}

// TestATakeBackLeavesAMergeStillEndingHereToItsRun: a landing gives its lease
// and its record back before its entry leaves the line, and a take-back in
// between read the entry as a merge that never took a step and put it back in
// line.
func TestATakeBackLeavesAMergeStillEndingHereToItsRun(t *testing.T) {
	tests := []struct {
		name string
		// ending is what has the run end by itself, answering its undoing.
		ending func(h *harness, r *run) func()
	}{
		{name: "a run in its terminal", ending: func(_ *harness, r *run) func() {
			r.enterTerminal(terminalOwedLanded)
			return r.leaveTerminal
		}},
		{name: "an abandoned run", ending: func(h *harness, r *run) func() {
			h.o.mu.Lock()
			defer h.o.mu.Unlock()
			r.abandonedBy = CauseUserDrop
			return func() {}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the run's lease and record are gone, its entry stands,
			// and its transfer was refused.
			h := newHarness(t)
			enqueue(t, h)
			if err := h.db.AdmitMerge(context.Background(), h.repoKey(), theWorkspace); err != nil {
				t.Fatalf("AdmitMerge: %v", err)
			}
			defer tt.ending(h, liveRun(t, h, theWorkspace))()
			h.o.mu.Lock()
			h.o.takenAway[theWorkspace] = suspendTransfer
			h.o.mu.Unlock()

			// Act
			err := h.o.AdoptWorkspace(context.Background(), theWorkspace)

			// Assert
			if err != nil {
				t.Fatalf("AdoptWorkspace: %v", err)
			}
			if state, inLine := h.entryState(); !inLine || state != mergestate.MergeAdmitted {
				t.Fatalf("the entry stands %v (in line %v), want it left admitted for its run to take off", state, inLine)
			}
			if h.o.pendingResume(theWorkspace) {
				t.Fatal("the merge still ending here waits to resume")
			}
			if waits, away := h.o.awayOf(queuedEntry(theWorkspace)); away {
				t.Fatalf("the workspace still counts as taken away: %+v", waits)
			}
			if !loggedLike(h, logLike{level: "info", op: "daemon.merge.adopt", text: "the workspace's merge is still ending here",
				context: map[string]string{dlog.KeyWorkspaceID: string(theWorkspace), "state": mergestate.MergeAdmitted.String()}}) {
				t.Fatalf("no record of the merge left to its run: %+v", h.logs.Records())
			}
		})
	}
}

func TestATakeBackArmsARequestAgainBesideAMergeStillEnding(t *testing.T) {
	// Arrange: the next merge was requested while the last one's run ends,
	// and the suspension withdrew the request's wait.
	h := newHarness(t)
	if err := h.db.RequestMerge(context.Background(), h.repoKey(), theWorkspace, ownBranch, h.clock()); err != nil {
		t.Fatalf("RequestMerge: %v", err)
	}
	r := liveRun(t, h, theWorkspace)
	r.enterTerminal(terminalOwedLanded)
	defer r.leaveTerminal()

	// Act
	err := h.o.AdoptWorkspace(context.Background(), theWorkspace)

	// Assert
	h.o.mu.Lock()
	wait := h.o.requested[theWorkspace]
	h.o.mu.Unlock()
	if err != nil || wait == nil {
		t.Fatalf("AdoptWorkspace = %v, wait %v; want the request armed again", err, wait)
	}
	wait.cancel()
}

func TestAnExitingDaemonTakesNoMergesBack(t *testing.T) {
	// Arrange: a waiting merge its transfer took, and an exit under way. The
	// lead's read fails, so a mediation pass for the adoption would show.
	h := newHarness(t)
	enqueue(t, h)
	if err := h.o.SuspendForTransfer(context.Background(), theWorkspace); err != nil {
		t.Fatalf("SuspendForTransfer: %v", err)
	}
	h.db.mu.Lock()
	h.db.leadRepoErr = errors.New("database is closed")
	h.db.mu.Unlock()
	h.o.Drain(context.Background())

	// Act
	err := h.o.AdoptWorkspace(context.Background(), theWorkspace)

	// Assert
	if err != nil || h.o.holds(theWorkspace) {
		t.Fatalf("AdoptWorkspace = %v, held %v; want nothing taken", err, h.o.holds(theWorkspace))
	}
	if mark, away := h.o.markOf(theWorkspace); away {
		t.Fatalf("the workspace is still marked by %q, which refuses every eviction of its merge", mark)
	}
	if !loggedLike(h, logLike{level: "info", op: "daemon.merge.adopt", text: "this daemon works merges no more; the workspace's are left",
		context: map[string]string{dlog.KeyWorkspaceID: string(theWorkspace)}}) {
		t.Fatalf("no record of the merges left: %+v", h.logs.Records())
	}
	if loggedLike(h, logLike{level: "error"}) {
		t.Fatalf("the exiting daemon read on for the adoption: %+v", h.logs.Records())
	}
}

func TestALateTakeBackLeavesMergesAnotherOneBroughtBack(t *testing.T) {
	// Arrange: a waiting merge this daemon holds, with no suspension standing.
	h := newHarness(t)
	enqueue(t, h)

	// Act
	took, err := h.o.takeBackLate(theWorkspace, suspendPause)

	// Assert
	if took || err != nil || !h.o.holds(theWorkspace) {
		t.Fatalf("takeBackLate = %v, %v, held %v; want nothing done", took, err, h.o.holds(theWorkspace))
	}
	if !loggedLike(h, logLike{level: "debug", op: suspendPause.op, text: "were taken back already"}) {
		t.Fatalf("records = %+v, want the merges left recorded", h.logs.Records())
	}
}

// TestASuspensionTakesAMergeThatIsStarting covers the window between a merge's
// admission and its run's registration, where a suspension finds no run: it
// marks the workspace and waits, and the run lets go as it registers.
func TestASuspensionTakesAMergeThatIsStarting(t *testing.T) {
	tests := []struct {
		name string
		// ends is whether the start is over by the time it is asked about.
		ends    bool
		wantErr bool
		record  logLike
	}{
		{name: "one that let go", ends: true, record: logLike{level: "info", op: suspendTransfer.op, text: "a merge starting as its workspace was suspended let go before its first step"}},
		{name: "one that never lets go", wantErr: true, record: logLike{level: "error", op: suspendTransfer.op, text: "a merge starting as its workspace was suspended did not let go"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.o.mu.Lock()
			h.o.claimFrontLocked(theWorkspace)
			h.o.mu.Unlock()
			marked := func() {}
			if tt.ends {
				marked = func() { h.o.dropFrontClaim(theWorkspace) }
			}

			// Act: the deadline has passed, so a start not over refuses at once.
			err := h.o.suspendFor(context.Background(), theWorkspace, suspendTransfer, deadline{at: time.Now().Add(-time.Second)}, marked)

			// Assert
			if (err != nil) != tt.wantErr {
				t.Fatalf("suspendFor = %v, want refused %v", err, tt.wantErr)
			}
			if !loggedLike(h, tt.record) {
				t.Fatalf("records = %+v, want %q", h.logs.Records(), tt.record.text)
			}
		})
	}
}

func TestARunThatRegistersInAMarkedWorkspaceLetsGo(t *testing.T) {
	// Arrange: the suspension marked the workspace while the run was made.
	h := newHarness(t)
	r, cause := causedRun(t, h)
	h.o.mu.Lock()
	h.o.takenAway[theWorkspace] = suspendTransfer
	h.o.mu.Unlock()

	// Act
	h.o.register(r)

	// Assert
	if why, suspended := r.suspendedFor(); !suspended || why.by != suspendTransfer.by {
		t.Fatalf("the run is suspended %v by %q, want the transfer's suspension", suspended, why.by)
	}
	if !errors.Is(cause(), errHandedOver) {
		t.Fatalf("the run was cut with %v, want the transfer's cause", cause())
	}
	if !loggedLike(h, logLike{level: "info", op: suspendTransfer.op, text: "it lets go before its first step",
		context: map[string]string{dlog.KeyWorkspaceID: string(theWorkspace)}}) {
		t.Fatalf("records = %+v, want the run let go recorded", h.logs.Records())
	}
}

func TestATakeBackIsAStepTheDrainWaitsFor(t *testing.T) {
	// Arrange
	h := newHarness(t)
	enqueue(t, h)
	if err := h.o.SuspendForTransfer(context.Background(), theWorkspace); err != nil {
		t.Fatalf("SuspendForTransfer: %v", err)
	}
	during := 0
	h.db.onQueueRead = func() {
		h.o.mu.Lock()
		defer h.o.mu.Unlock()
		during = max(during, h.o.admissions)
	}

	// Act
	err := h.o.AdoptWorkspace(context.Background(), theWorkspace)

	// Assert
	h.o.mu.Lock()
	after := h.o.admissions
	h.o.mu.Unlock()
	if err != nil || during == 0 || after != 0 {
		t.Fatalf("AdoptWorkspace = %v with %d steps counted during it and %d after; want it counted while it runs alone", err, during, after)
	}
}

func TestAwaitOwnEnd(t *testing.T) {
	says := ownEnd{refusal: "merge: %s outlived %s", late: logsite.Msg("the run outlived the bound"), ended: logsite.Msg("the run ended")}
	tests := []struct {
		name    string
		ended   bool
		wantErr bool
		level   string
		message string
	}{
		{name: "a run that ends is forgotten", ended: true, level: "info", message: says.ended.Template()},
		{name: "a run that outlives the bound refuses the suspension", wantErr: true, level: "error", message: says.late.Template()},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			h.o.drainBound, h.o.gitBound = time.Millisecond, time.Nanosecond
			h.o.mu.Lock()
			h.o.ledgerOf[theWorkspace] = "lease-own-end"
			h.o.mu.Unlock()
			done := make(chan struct{})
			if tc.ended {
				close(done)
			}

			// Act.
			err := h.o.awaitOwnEnd(context.Background(), h.logs.Global(), "daemon.merge.pause", theWorkspace, dlog.Context{dlog.KeyWorkspaceID: string(theWorkspace)}, done, h.o.ownEndsBy(), says)

			// Assert.
			if (err != nil) != tc.wantErr {
				t.Fatalf("awaitOwnEnd = %v, want an error %v", err, tc.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), string(theWorkspace)+" outlived "+h.o.ownEndBound().String()) {
				t.Fatalf("the refusal %q does not name the workspace and the bound", err)
			}
			h.o.mu.Lock()
			_, remembered := h.o.ledgerOf[theWorkspace]
			h.o.mu.Unlock()
			if remembered == tc.ended {
				t.Fatalf("the merge's ledger identity remembered = %v, want it forgotten only once the run ended", remembered)
			}
			want := map[string]string{dlog.KeyWorkspaceID: string(theWorkspace)}
			if err != nil {
				want["error"] = err.Error()
			}
			if !loggedLike(h, logLike{level: tc.level, op: "daemon.merge.pause", text: tc.message, context: want}) {
				t.Fatalf("no %s record %q: %v", tc.level, tc.message, h.logs.Records())
			}
		})
	}
}

// suspendedRun answers a run of the harness's merge, marked suspending for
// WHY, and the cause its context was cut with.
func suspendedRun(t *testing.T, h *harness, why suspension) (*run, func() error) {
	t.Helper()
	r, cause := causedRun(t, h)
	h.o.mu.Lock()
	r.suspendLocked(why)
	h.o.mu.Unlock()
	return r, cause
}

func TestCutSuspendedCutsTheRunWithItsSuspensionsCause(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	r, cause := suspendedRun(t, h, suspendPause)
	fields := dlog.Context{dlog.KeyWorkspaceID: string(theWorkspace)}

	// Act.
	h.o.cutSuspended(h.logs.Global(), r, suspendPause, fields)

	// Assert.
	if err := cause(); !errors.Is(err, errPaused) {
		t.Fatalf("the run was cut with %v, want the pause's cause", err)
	}
	if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "info", Operation: suspendPause.op, Message: suspendPause.moved.Template()}); !ok {
		t.Fatalf("no record of the move: %v", h.logs.Records())
	}
	if _, stepped := fields["step"]; !stepped {
		t.Fatalf("fields = %v, want the run's step recorded", fields)
	}
}

func TestAwaitLetGoWaitsForTheCutRunToFinish(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(h *harness, r *run, cancel context.CancelFunc)
		wantErr bool
		// forgets is whether the merge's memory is dropped.
		forgets bool
		// logs is the ERROR message the wait records, empty for none.
		logs string
	}{
		{name: "a run that finished is let go and forgotten", arrange: func(h *harness, r *run, _ context.CancelFunc) { close(r.finished) }, forgets: true},
		{name: "a run that outlives the bound refuses the suspension", arrange: func(h *harness, r *run, _ context.CancelFunc) {
			h.o.drainBound, h.o.gitBound = time.Nanosecond, time.Nanosecond
		},
			wantErr: true, logs: "a suspended merge did not let go before the transfer's bound; the transfer is refused"},
		{name: "a caller that left ends the wait", arrange: func(h *harness, r *run, cancel context.CancelFunc) { cancel() }, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			r, _ := suspendedRun(t, h, suspendPause)
			h.o.mu.Lock()
			h.o.repoOf[theWorkspace] = h.repoKey()
			h.o.mu.Unlock()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tc.arrange(h, r, cancel)

			// Act.
			err := h.o.awaitLetGo(ctx, h.logs.Global(), "daemon.merge.pause", r, dlog.Context{dlog.KeyWorkspaceID: string(theWorkspace)})

			// Assert.
			if (err != nil) != tc.wantErr {
				t.Fatalf("awaitLetGo = %v, want an error %v", err, tc.wantErr)
			}
			h.o.mu.Lock()
			_, remembered := h.o.repoOf[theWorkspace]
			h.o.mu.Unlock()
			if remembered == tc.forgets {
				t.Fatalf("merge remembered %v, want it forgotten %v", remembered, tc.forgets)
			}
			if tc.logs != "" {
				record, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.merge.pause", Message: tc.logs})
				if !ok || record.Context[dlog.KeyWorkspaceID] != string(theWorkspace) || record.Context["error"] == nil {
					t.Fatalf("ERROR record = %+v (found %v), want one naming the workspace and the error", record, ok)
				}
			}
		})
	}
}

func TestAHoldTakesNothingBackOfAWorkspaceItsTransferHandedOn(t *testing.T) {
	// Arrange: the workspace's transfer suspended its merge; a handover's
	// hold read the merge running before the transfer took it.
	h := newHarness(t)
	release, done := heldInGateForTransfer(t, h)
	t.Cleanup(func() { close(release) })
	if err := h.o.SuspendForTransfer(context.Background(), theWorkspace); err != nil {
		t.Fatalf("SuspendForTransfer: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("the pump was told %v", err)
	}

	// Act.
	err := h.o.suspendHeldOne(context.Background(), theWorkspace, suspendHandover)

	// Assert.
	if err != nil {
		t.Fatalf("suspendHeldOne = %v, want nil", err)
	}
	if loggedLike(h, logLike{op: "daemon.merge.adopt", text: "took the workspace's merges"}) {
		t.Fatal("the hold took back a workspace its transfer handed on")
	}
	h.o.mu.Lock()
	mark, away := h.o.takenAway[theWorkspace]
	h.o.mu.Unlock()
	if !away || mark.by != suspendTransfer.by {
		t.Fatalf("the workspace's mark = %+v (away %v), want the transfer's still standing", mark, away)
	}
	if !loggedLike(h, logLike{level: "info", op: "daemon.merge.transfer", text: "were already handed on by its workspace's transfer"}) {
		t.Fatal("the refused hold was not recorded")
	}
}

func TestAnOwnTakeBackTakesBackOnlyWhatNoTransferHandedOnSince(t *testing.T) {
	tests := []struct {
		name     string
		mark     suspension
		wantTook bool
	}{
		{name: "its own suspension's mark", mark: suspendPause, wantTook: true},
		{name: "a transfer's mark since", mark: suspendTransfer, wantTook: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			h.o.mu.Lock()
			h.o.takenAway[theWorkspace] = tt.mark
			h.o.mu.Unlock()

			// Act.
			took, err := h.o.takeBackOwn(context.Background(), theWorkspace, suspendPause)

			// Assert.
			if err != nil || took != tt.wantTook {
				t.Fatalf("takeBackOwn = %v, %v, want %v", took, err, tt.wantTook)
			}
			adopted := loggedLike(h, logLike{op: "daemon.merge.adopt", text: "took the workspace's merges"})
			if adopted != tt.wantTook {
				t.Fatalf("adopted = %v, want %v", adopted, tt.wantTook)
			}
			h.o.mu.Lock()
			_, away := h.o.takenAway[theWorkspace]
			h.o.mu.Unlock()
			if away == tt.wantTook {
				t.Fatalf("mark standing = %v after the take-back, want %v", away, !tt.wantTook)
			}
		})
	}
}

func TestAFailedTakeBackLeavesItsWorkspaceToTheNextRestart(t *testing.T) {
	// Arrange: a transfer failed, and the workspace came back while its merges
	// could not be read.
	ctx := context.Background()
	h := newHarness(t)
	if err := h.o.SuspendForTransfer(ctx, theWorkspace); err != nil {
		t.Fatalf("SuspendForTransfer: %v", err)
	}
	h.db.mu.Lock()
	h.db.allQueuesErr = errors.New("database is locked")
	h.db.mu.Unlock()
	if err := h.o.AdoptWorkspace(ctx, theWorkspace); err == nil {
		t.Fatal("AdoptWorkspace answered no error, want the unread queues")
	}
	if !loggedLike(h, logLike{level: "info", op: "daemon.merge.adopt", text: "the take-back of the workspace's merges did not finish",
		context: map[string]string{dlog.KeyWorkspaceID: string(theWorkspace)}}) {
		t.Fatalf("records = %v, want the workspace recorded as owed its merges", h.logs.Records())
	}
	h.db.mu.Lock()
	h.db.allQueuesErr = nil
	h.db.mu.Unlock()

	// Act
	suspendErr := h.o.SuspendForRestart(ctx, theWorkspace)
	resumeErr := h.o.ResumeAfterRestart(ctx, theWorkspace)

	h.o.mu.Lock()
	_, away := h.o.takenAway[theWorkspace]
	h.o.mu.Unlock()

	// Assert
	if suspendErr != nil || resumeErr != nil {
		t.Fatalf("SuspendForRestart = %v, ResumeAfterRestart = %v; want the restart to go through", suspendErr, resumeErr)
	}
	if away || !loggedLike(h, logLike{level: "info", op: "daemon.merge.adopt", text: "took the workspace's merges"}) {
		t.Fatalf("records = %v, want the merges taken back and no mark left", h.logs.Records())
	}
}

func TestTheMoveLockIsHeldPerWorkspaceUntilReleased(t *testing.T) {
	// Arrange.
	h := newHarness(t)

	// Act.
	unlock := h.o.lockMove(theWorkspace)

	// Assert.
	lock := h.o.moveLocks.For(theWorkspace)
	if lock.TryLock() {
		t.Fatal("the move lock was free while held")
	}
	other := h.o.lockMove("ws-other")
	other()
	unlock()
	if !lock.TryLock() {
		t.Fatal("the move lock stayed held after its release")
	}
	lock.Unlock()
}

func TestAPausedMergeOfAWorkspaceThatStaysGoesBackToItsPlaceInLine(t *testing.T) {
	tests := []struct {
		name      string
		lease     bool
		wantState mergestate.MergeQueueState
		wantLevel string
		wantMsg   string
	}{
		{name: "a paused merge holding its lease goes back in line", lease: true, wantState: mergestate.MergeQueued,
			wantLevel: "info", wantMsg: "the workspace waits here for its work to end, so the merge a handover paused goes back to its place in line; it starts again once its workspace moves"},
		{name: "an admitted merge holding no lease is a broken store and moves nothing", wantState: mergestate.MergeAdmitted,
			wantLevel: "error", wantMsg: "the paused merge's lease could not be read; it holds its queue until the workspace moves"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the workspace's merge was admitted, then paused.
			h := newHarness(t)
			enqueue(t, h)
			h.db.mu.Lock()
			h.db.queues[h.repoKey()][0].State = mergestate.MergeAdmitted
			if tt.lease {
				h.db.leases[theWorkspace] = sessionstate.Lease{ID: "lease-paused", Workspace: theWorkspace, Holder: sessionstate.HolderMerge}
			}
			h.db.mu.Unlock()

			// Act
			err := h.o.ReturnPausedMerges(context.Background(), theWorkspace)

			// Assert
			h.db.mu.Lock()
			state := h.db.queues[h.repoKey()][0].State
			_, held := h.db.leases[theWorkspace]
			h.db.mu.Unlock()
			if state != tt.wantState || held || (err == nil) != tt.lease {
				t.Fatalf("ReturnPausedMerges = %v; state %v, lease held %v; want %v and no lease", err, state, held, tt.wantState)
			}
			if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: tt.wantLevel, Operation: "daemon.merge.return_paused", Message: tt.wantMsg}); !ok {
				t.Fatalf("records = %+v, want the %s record", h.logs.Records(), tt.wantLevel)
			}
		})
	}
}

// liveRoundOf answers the live round of the harness workspace's ledger, nil
// when none stands live.
func liveRoundOf(t *testing.T, h *harness) *sessionstate.TabInterval {
	t.Helper()
	ledgers, err := h.db.MergeLedger(context.Background(), theWorkspace)
	if err != nil {
		t.Fatalf("MergeLedger: %v", err)
	}
	for _, ledger := range ledgers {
		for _, round := range ledger.Intervals {
			if round.EndedAt == nil {
				return &round
			}
		}
	}
	return nil
}

func TestAMergeIsHeldFromItsTakeBackUntilItsResumeRuns(t *testing.T) {
	// Arrange: a merge suspended in its gate for a transfer that did not land.
	h := newHarness(t)
	release, done := heldInGateForTransfer(t, h)
	var releaseOnce sync.Once
	releaseRun := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseRun)
	if err := h.o.SuspendForTransfer(context.Background(), theWorkspace); err != nil {
		t.Fatalf("SuspendForTransfer: %v", err)
	}
	<-done
	// The transfer left the gate's run going on the test service, so the
	// resume watches that run: it passes once released.
	h.gatePasses("daemon")
	h.git.ancestry["0000000000000000000000000000000000000000>feature"] = true

	// Act: the take-back.
	if err := h.o.AdoptWorkspace(context.Background(), theWorkspace); err != nil {
		t.Fatalf("AdoptWorkspace: %v", err)
	}

	// Assert: held while it waits for its resume.
	if round := liveRoundOf(t, h); round == nil || round.HeldSince == nil {
		t.Fatalf("live round = %+v, want it held once taken back", round)
	}

	// Act: the resume, watching the run the transfer left going.
	releaseRun()
	if err := h.admit(context.Background()); err != nil {
		t.Fatalf("the resumed merge ended on: %v", err)
	}

	// Assert: the resume released the hold before it ran on.
	if rec, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Operation: opHold, Message: "recorded whether the merge's live round is held"}); !ok || rec.Context["held"] != true {
		t.Fatalf("records = %+v, want the hold recorded", h.logs.Records())
	}
	released := false
	for _, rec := range h.logs.Records() {
		if rec.Operation == opHold && rec.Context["held"] == false {
			released = true
		}
	}
	if !released {
		t.Fatalf("records = %+v, want the resume's release of the hold", h.logs.Records())
	}
}

func TestAHoldThatCannotBeWrittenIsAnError(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.db.holdErr = errors.New("disk gone")

	// Act
	h.o.holdRound(context.Background(), h.repoKey(), theWorkspace, "lease-1", true)

	// Assert
	if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: opHold}); !ok {
		t.Fatalf("records = %+v, want the failed hold at ERROR", h.logs.Records())
	}
}

func TestAnAdmissionTakesItsLeaseUnderItsEntrysLedger(t *testing.T) {
	// Arrange: a waiting merge whose entry names its ledger, this daemon
	// remembering none of it (a restart, a handover).
	h := newHarness(t)
	enqueue(t, h)
	ledger := queuedLedger(t, h)
	h.o.mu.Lock()
	delete(h.o.ledgerOf, theWorkspace)
	h.o.mu.Unlock()
	h.gatePasses("daemon")
	h.git.ancestry["0000000000000000000000000000000000000000>feature"] = true

	// Act
	if err := h.admit(context.Background()); err != nil {
		t.Fatalf("the merge ended on: %v", err)
	}

	// Assert: one ledger, the entry's.
	ledgers, err := h.db.MergeLedger(context.Background(), theWorkspace)
	if err != nil || len(ledgers) != 1 || ledgers[0].Lease != ledger {
		t.Fatalf("ledgers = %+v (%v), want only the entry's %s", ledgers, err, ledger)
	}
}
