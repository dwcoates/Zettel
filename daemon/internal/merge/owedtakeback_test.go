package merge

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/state/mergestate"
)

// oweOne leaves the harness workspace's waiting merge owed: a transfer took it,
// and its record could not be read at the take-back. It answers the timer armed
// for the next try, and what lets the record be read again.
func oweOne(t *testing.T, h *harness) (time.Duration, func()) {
	t.Helper()
	enqueue(t, h)
	if err := h.o.SuspendForTransfer(context.Background(), theWorkspace); err != nil {
		t.Fatalf("SuspendForTransfer: %v", err)
	}
	h.failProgressReads(errors.New("database is locked"))
	if err := h.o.AdoptWorkspace(context.Background(), theWorkspace); err == nil {
		t.Fatal("AdoptWorkspace answered nil for a merge whose record it could not read")
	}
	return h.lastTimer(t), func() { h.failProgressReads(nil) }
}

// failProgressReads has every read of a merge's progress record answer ERR.
func (h *harness) failProgressReads(err error) {
	h.db.mu.Lock()
	defer h.db.mu.Unlock()
	h.db.progressReadErr = err
}

// lastTimer answers the wait of the timer armed last.
func (h *harness) lastTimer(t *testing.T) time.Duration {
	t.Helper()
	asked := h.waits.Asked()
	if len(asked) == 0 {
		t.Fatal("no timer is armed")
	}
	return asked[len(asked)-1]
}

// fire runs the timer armed for WAIT, due now or already stopped, and the step
// it begins to their end.
func (h *harness) fire(wait time.Duration) {
	if slices.Contains(h.waits.Armed(), wait) {
		h.waits.Advance(wait)
	} else {
		h.waits.RunStopped()
	}
	h.o.live.Wait()
}

func TestAnOwedTakeBackIsTriedAgainUntilItFinishes(t *testing.T) {
	// Arrange
	h := newHarness(t)
	first, heal := oweOne(t, h)

	// Act: one try more fails, and the next one reads.
	h.fire(first)
	second := h.lastTimer(t)
	heal()
	h.fire(second)

	// Assert
	if first != OwedTakeBackFirst || second != 2*OwedTakeBackFirst {
		t.Fatalf("waited %v then %v, want %v and twice that", first, second, OwedTakeBackFirst)
	}
	if mark, away := h.o.markOf(theWorkspace); away || !h.o.holds(theWorkspace) {
		t.Fatalf("marked %v by %q, held %v; want the merge taken up and no mark", away, mark, h.o.holds(theWorkspace))
	}
	if asked := h.waits.Asked(); len(asked) != 2 || len(h.waits.Armed()) != 0 {
		t.Fatal("a finished take-back armed another try")
	}
	if !loggedLike(h, logLike{level: "info", op: "daemon.merge.adopt", text: "the take-back of the workspace's merges did not finish; it is tried again once its wait ends",
		context: map[string]string{dlog.KeyWorkspaceID: string(theWorkspace), "failures": "2"}}) {
		t.Fatalf("records = %+v, want the second failure's wait recorded", h.logs.Records())
	}
}

func TestAnOwedTakeBacksTryStandsAside(t *testing.T) {
	tests := []struct {
		name string
		meet func(t *testing.T, h *harness)
		// mark is what marks the workspace after it, "" for nothing.
		mark string
		text string
	}{
		{name: "for a transfer that took the workspace since", mark: suspendTransfer.by, text: "a later step took the owed take-back's place",
			meet: func(t *testing.T, h *harness) {
				if err := h.o.SuspendForTransfer(context.Background(), theWorkspace); err != nil {
					t.Fatalf("SuspendForTransfer: %v", err)
				}
			}},
		{name: "for the daemon's drain", meet: func(_ *testing.T, h *harness) { h.o.Drain(context.Background()) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			timer, heal := oweOne(t, h)
			heal()
			tt.meet(t, h)

			// Act
			h.fire(timer)

			// Assert
			if mark, _ := h.o.markOf(theWorkspace); mark != tt.mark || h.o.holds(theWorkspace) {
				t.Fatalf("marked by %q, held %v; want %q and nothing taken", mark, h.o.holds(theWorkspace), tt.mark)
			}
			if tt.text != "" && !loggedLike(h, logLike{level: "debug", op: "daemon.merge.adopt", text: tt.text}) {
				t.Fatalf("records = %+v, want %q", h.logs.Records(), tt.text)
			}
		})
	}
}

// TestAnEvictionOfAnOwedMergeIsCarriedOutOnceItIsTakenBack covers an admitted
// merge, which ends only with its lease and its record.
func TestAnEvictionOfAnOwedMergeIsCarriedOutOnceItIsTakenBack(t *testing.T) {
	// Arrange: an admitted merge whose take-back is owed.
	h := newHarness(t)
	enqueue(t, h)
	interruptMerge(t, h)
	h.o.forgetMoved(theWorkspace)
	h.failProgressReads(errors.New("database is locked"))
	if err := h.o.AdoptWorkspace(context.Background(), theWorkspace); err == nil {
		t.Fatal("AdoptWorkspace answered nil for a record it could not read")
	}
	owed := h.lastTimer(t)

	// Act: the eviction is accepted, a try fails, and the next one reads.
	evictErr := h.o.dequeue(context.Background(), theWorkspace, CauseUserDrop)
	h.fire(owed)
	_, heldMeanwhile, _ := h.db.Lease(context.Background(), theWorkspace)
	_, inLineMeanwhile := h.entryState()
	h.failProgressReads(nil)
	h.fire(h.lastTimer(t))

	// Assert
	if evictErr != nil || !heldMeanwhile || !inLineMeanwhile {
		t.Fatalf("dequeue = %v, lease held %v, in line %v; want it accepted and the merge whole until it can end", evictErr, heldMeanwhile, inLineMeanwhile)
	}
	_, held, _ := h.db.Lease(context.Background(), theWorkspace)
	if _, inLine := h.entryState(); held || inLine {
		t.Fatalf("lease held %v, in line %v; want the merge ended", held, inLine)
	}
	if mark, away := h.o.markOf(theWorkspace); away {
		t.Fatalf("still marked by %q", mark)
	}
}

func TestATransferCarriesOutTheEvictionItMeets(t *testing.T) {
	tests := []struct {
		name string
		// heals is whether the merge can end before it is handed on.
		heals bool
	}{
		{name: "the merge ends here", heals: true},
		{name: "one that cannot end yet keeps the workspace here"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: an admitted merge evicted while its take-back is owed.
			h := newHarness(t)
			enqueue(t, h)
			interruptMerge(t, h)
			h.o.forgetMoved(theWorkspace)
			h.failProgressReads(errors.New("database is locked"))
			if err := h.o.AdoptWorkspace(context.Background(), theWorkspace); err == nil {
				t.Fatal("AdoptWorkspace answered nil for a record it could not read")
			}
			if err := h.o.dequeue(context.Background(), theWorkspace, CauseUserDrop); err != nil {
				t.Fatalf("dequeue: %v", err)
			}
			if tt.heals {
				h.failProgressReads(nil)
			}

			// Act
			err := h.o.SuspendForTransfer(context.Background(), theWorkspace)

			// Assert
			_, inLine := h.entryState()
			mark, _ := h.o.markOf(theWorkspace)
			if tt.heals {
				if err != nil || inLine || mark != suspendTransfer.by {
					t.Fatalf("SuspendForTransfer = %v, in line %v, marked by %q; want the merge ended and the workspace handed on", err, inLine, mark)
				}
				return
			}
			if !errors.Is(err, errAbandonmentLeft) || !inLine || mark != suspendOwed.by {
				t.Fatalf("SuspendForTransfer = %v, in line %v, marked by %q; want it refused and the take-back still owed", err, inLine, mark)
			}
			if !loggedLike(h, logLike{level: "error", op: suspendTransfer.op, text: "the workspace's merges are not handed on",
				context: map[string]string{dlog.KeyWorkspaceID: string(theWorkspace), "cause": string(CauseUserDrop)}}) {
				t.Fatalf("records = %+v, want the refusal at error", h.logs.Records())
			}
		})
	}
}

func TestADrainRecordsEveryAbandonmentItLeaves(t *testing.T) {
	const text = "an accepted abandonment was not carried out before this daemon stopped working merges"
	tests := []struct {
		name  string
		owed  bool
		cause AbandonCause
		lost  bool
	}{
		{name: "an eviction left for an owed take-back", owed: true, cause: CauseUserDrop, lost: true},
		{name: "an eviction left for a suspension's own take-back", cause: CauseUserDrop, lost: true},
		{name: "a cold gate, which the next daemon raises again", owed: true, cause: CauseColdGate},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			if tt.owed {
				oweOne(t, h)
			}
			h.o.mu.Lock()
			if !tt.owed {
				h.o.takenAway[theWorkspace] = suspendPause
			}
			h.o.abandonsAtTakeBack[theWorkspace] = tt.cause
			h.o.mu.Unlock()

			// Act
			h.o.Drain(context.Background())

			// Assert
			if got := loggedLike(h, logLike{level: "error", op: "daemon.merge.abandon", text: text,
				context: map[string]string{dlog.KeyWorkspaceID: string(theWorkspace), "cause": string(tt.cause)}}); got != tt.lost {
				t.Fatalf("recorded as lost: %v, want %v; %+v", got, tt.lost, h.logs.Records())
			}
			h.o.mu.Lock()
			left := len(h.o.abandonsAtTakeBack) + len(h.o.owedTakeBacks)
			h.o.mu.Unlock()
			if left != 0 {
				t.Fatalf("%d abandonments and owed take-backs outlive the drain", left)
			}
		})
	}
}

func TestATakeBackWaitsForTheRunASuspensionTook(t *testing.T) {
	tests := []struct {
		name string
		// ended is whether the run let go, gone whether the caller did.
		ended, gone bool
		record      logLike
	}{
		{name: "one that let go, whose bound is over as it is asked for", ended: true, record: logLike{level: "debug", op: "daemon.merge.adopt", text: "let go before the take-back read its merge"}},
		{name: "one whose caller left", gone: true},
		{name: "one that does not let go", record: logLike{level: "error", op: "daemon.merge.adopt", text: "its workspace's merges cannot be taken back beside it"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			if !tt.gone {
				h.outlived(letGoBound)
			}
			r := liveRun(t, h, theWorkspace)
			h.o.mu.Lock()
			r.suspendLocked(suspendPause)
			h.o.mu.Unlock()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.ended {
				close(r.finished)
			}
			if tt.gone {
				cancel()
			}

			// Act
			err := h.o.awaitSuspendedRun(ctx, "daemon.merge.adopt", theWorkspace)

			// Assert
			if (err == nil) != tt.ended {
				t.Fatalf("awaitSuspendedRun = %v, want nil: %v", err, tt.ended)
			}
			if tt.gone && !errors.Is(err, context.Canceled) {
				t.Fatalf("awaitSuspendedRun = %v, want the caller's end", err)
			}
			if tt.record.text != "" && !loggedLike(h, tt.record) {
				t.Fatalf("records = %+v, want %q", h.logs.Records(), tt.record.text)
			}
		})
	}
}

// TestTheExitWaitsNoLongerForATakeBackThanForTheRunItWaitsFor covers a daemon
// exiting while a take-back waits for a suspended run. The drain waits for the
// take-back, as for any admission step, and for the same run in its own right,
// under one bound: the take-back's own, six times as long, never reaches it.
func TestTheExitWaitsNoLongerForATakeBackThanForTheRunItWaitsFor(t *testing.T) {
	const op = "daemon.merge.drain"
	tests := []struct {
		name string
		// takenBack has a take-back wait for the run as the exit begins, and
		// letsGo the run let go once the exit cuts it.
		takenBack, letsGo bool
		// late is the ERROR of the drain, "" for none.
		late string
	}{
		{name: "a run that lets go as it is cut ends both waits", takenBack: true, letsGo: true},
		{name: "one that never lets go is given up at the drain's bound", takenBack: true, late: "an admission step outlived the drain's bound; the state client closes under it"},
		{name: "as it is with no take-back waiting", late: "a suspended merge did not let go before the drain's bound; the state client closes under it"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a pause took a run that has not let go.
			h := newHarness(t)
			seedQueue(h, h.repoKey(), true)
			r := liveRun(t, h, theWorkspace)
			h.o.mu.Lock()
			h.o.takenAway[theWorkspace] = suspendPause
			r.suspendLocked(suspendPause)
			h.o.mu.Unlock()
			letGo := func() {
				h.o.mu.Lock()
				delete(h.o.runsByWorkspace, theWorkspace)
				h.o.mu.Unlock()
				close(r.finished)
			}
			took := make(chan error, 1)
			if tt.takenBack {
				go func() { took <- h.o.AdoptWorkspace(context.Background(), theWorkspace) }()
				h.waits.AwaitArmed(letGoBound)
			}
			began := h.waits.Now()

			// Act
			drained := drainAsync(h)
			receiveWithin(t, r.ctx.Done(), "the run's cut")
			if tt.letsGo {
				letGo()
			} else {
				h.waits.AwaitArmed(TerminalDrainBound)
				h.waits.Advance(TerminalDrainBound)
			}
			if err := receiveWithin(t, drained, "the drain"); err != nil {
				t.Fatal(err)
			}

			// Assert
			want := TerminalDrainBound
			if tt.letsGo {
				want = 0
			}
			if waited := h.waits.Now().Sub(began); waited != want {
				t.Fatalf("the drain took %s, want %s", waited, want)
			}
			late := h.recordsFor("error", op, tt.late)
			if all := recordsAtLevel(h, "error"); len(all) != len(late) || (len(late) == 1) != (tt.late != "") {
				t.Fatalf("errors = %+v, want %q alone", all, tt.late)
			}
			if !tt.letsGo {
				letGo()
			}
			if !tt.takenBack {
				return
			}
			if err := receiveWithin(t, took, "the take-back"); err != nil {
				t.Fatalf("AdoptWorkspace = %v, want the run's end to end its wait", err)
			}
			if mark, away := h.o.markOf(theWorkspace); away {
				t.Fatalf("still marked by %q, want the take-back finished", mark)
			}
		})
	}
}

func TestHeldBack(t *testing.T) {
	for state, want := range map[mergestate.MergeQueueState]bool{mergestate.MergeAdmitted: true, mergestate.MergeQueued: false} {
		t.Run(state.String(), func(t *testing.T) {
			// Act
			got := heldBack(mergestate.MergeQueueEntry{State: state})

			// Assert
			if got != want {
				t.Fatalf("heldBack = %v, want %v", got, want)
			}
		})
	}
}
