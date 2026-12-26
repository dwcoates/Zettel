package merge

import (
	"context"
	"fmt"
	"time"

	"zettel/daemon/internal/backoff"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/state/mergestate"
	"zettel/logging/clock"
	"zettel/logging/logsite"
)

// This file is a TAKE-BACK THAT COULD NOT FINISH, and stays owed until it does.
//
// A workspace this daemon serves has its merges here (adoptWorkspace). When one
// of them cannot be taken up -- the store refused a read, a suspended run has
// not let go -- nothing else would ever ask for it again: an adoption is made
// once, and the queues are reviewed only at a takeover and as older daemons let
// workspaces go. An admitted merge left like that holds back its whole
// repository. So the orchestrator owns what is left and tries it again itself,
// after a wait that doubles with each failure in a row.
//
// THE WORKSPACE STAYS MARKED MEANWHILE (takenAway, under suspendOwed), so what
// holds during a suspension holds here too: nothing of its merge starts, and an
// eviction is accepted and kept for the take-back (dequeue). The mark is this
// daemon's own, so it keeps no other merge from closing the workspace (awayOf)
// and refuses no eviction as another daemon's.
//
// A LATER SUSPENSION REPLACES THE MARK, and with it the debt: a transfer hands
// the merges on, and a restart brings a take-back of its own.

// The waits before an owed take-back is tried again: the first after one
// failure, doubled for each failure in a row up to the most. What fails is a
// read or a write of this machine's own store, or a run that lets go a little
// late, so the first try comes soon; the most bounds the failure records of a
// record that never reads to one every five minutes.
const (
	OwedTakeBackFirst = 5 * time.Second
	OwedTakeBackMost  = 5 * time.Minute
)

// suspendOwed is the mark of a workspace whose take-back is still owed. No run
// is ever suspended for it by suspendFor; one that registers while it stands
// lets go for it (register).
var suspendOwed = suspension{headExit: HeadExitPaused, op: "daemon.merge.adopt", cause: errTakeBackOwed,
	moved:     logsite.Msg("a merge is suspended until the take-back of its workspace's merges finishes; it resumes at the step it recorded then"),
	by:        "a take-back that has not finished",
	resumes:   "it resumes at the step it recorded once the take-back finishes",
	gateRerun: "its run goes on on the test service, and the merge watches it again once the take-back finishes", keepsGateRun: true}

// errTakeBackOwed is the cause an owed take-back cuts a run with.
var errTakeBackOwed = fmt.Errorf("merge: the take-back of the workspace's merges has not finished; the merge is suspended until it has")

// owedTakeBack is one workspace's owed take-back: how many tries failed in a
// row, and the timer armed for the next.
type owedTakeBack struct {
	failures int
	timer    clock.Callback
}

// oweTakeBack leaves WS's take-back owed after WHY kept it from finishing: the
// workspace is marked, what this daemon noted of its merges is forgotten, so
// the next try reads them whole from their rows, and that try is armed. CAUSE
// is the abandonment the take-back was to carry out and could not, "" for none.
// The caller holds WS's move lock.
//
// A RUN OF THE WORKSPACE'S OWN KEEPS WHAT IT NOTED (hasOwnRunLocked): it
// settles its entry itself.
//
// AN EXITING DAEMON OWES NOTHING: the rows are the next daemon's to read, and
// an accepted abandonment that dies here is recorded (dropLeftAbandonment).
func (o *orchestrator) oweTakeBack(ws ids.WorkspaceID, cause AbandonCause, why error) {
	o.mu.Lock()
	if cause != "" && gives(o.abandonsAtTakeBack[ws], cause) {
		o.abandonsAtTakeBack[ws] = cause
	}
	if o.draining {
		lost := o.clearMarkLocked(ws)
		o.mu.Unlock()
		o.recordLostAbandonment(ws, lost)
		return
	}
	o.takenAway[ws] = suspendOwed
	if !o.hasOwnRunLocked(ws) {
		o.forgetMovedLocked(ws)
		o.forgetRemediationLocked(ws)
	}
	// EACH ARMING IS ITS OWN RECORD, as a failed drain's re-offer is
	// (retryDrain): a replaced timer that fires anyway finds another standing.
	failures := 1
	if prev := o.owedTakeBacks[ws]; prev != nil {
		prev.timer.Stop()
		failures = prev.failures + 1
	}
	owed := &owedTakeBack{failures: failures}
	wait := backoff.Doubling(OwedTakeBackFirst, OwedTakeBackMost, failures)
	owed.timer = o.deps.Waits.AfterFunc(wait, func() { o.takeBackOwed(ws, owed) })
	o.owedTakeBacks[ws] = owed
	left := o.abandonsAtTakeBack[ws]
	o.mu.Unlock()
	o.deps.Log.Global().Info("daemon.merge.adopt", "the take-back of the workspace's merges did not finish; it is tried again once its wait ends, and nothing of its merges runs until then", dlog.Context{
		dlog.KeyWorkspaceID: string(ws), "failures": failures, "retry_in": wait.String(), "abandonment": string(left), "error": why.Error()})
}

// takeBackOwed tries WS's owed take-back again once the wait OWED armed ended,
// unless a later failure armed another, a later suspension took the mark's
// place, or the daemon began its exit meanwhile.
func (o *orchestrator) takeBackOwed(ws ids.WorkspaceID, owed *owedTakeBack) {
	o.mu.Lock()
	if o.draining {
		o.mu.Unlock()
		return
	}
	// COUNTED UNDER THE LOCK THE EXIT SETS ITS FLAG UNDER, as a pump is (kick).
	o.live.Add(1)
	o.mu.Unlock()
	inflight.Go(func() {
		defer o.live.Done()
		unlock := o.lockMove(ws)
		defer unlock()
		o.mu.Lock()
		current := o.owedTakeBacks[ws] == owed
		mark, away := o.takenAway[ws]
		stands := current && away && mark.by == suspendOwed.by
		if current && !stands {
			delete(o.owedTakeBacks, ws)
		}
		o.mu.Unlock()
		fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "failures": owed.failures}
		if !stands {
			o.deps.Log.Global().Debug("daemon.merge.adopt", "a later step took the owed take-back's place; it is not tried again", withField(fields, "marked_by", mark.by))
			return
		}
		o.deps.Log.Global().Info("daemon.merge.adopt", "the owed take-back's wait ended; the workspace's merges are taken back again", fields)
		// A FAILURE IS RECORDED WHERE IT HAPPENS and owes the take-back again.
		_, _ = o.adoptWorkspace(context.Background(), ws)
	})
}

// settleOwedLocked ends the debt of WS's take-back, if any. Callers hold o.mu.
func (o *orchestrator) settleOwedLocked(ws ids.WorkspaceID) {
	if owed := o.owedTakeBacks[ws]; owed != nil {
		owed.timer.Stop()
		delete(o.owedTakeBacks, ws)
	}
}

// clearMarkLocked ends every trace of a suspension of WS here -- its mark, its
// owed take-back, and the abandonment left for it, which it answers. Callers
// hold o.mu.
func (o *orchestrator) clearMarkLocked(ws ids.WorkspaceID) AbandonCause {
	cause := o.abandonsAtTakeBack[ws]
	delete(o.abandonsAtTakeBack, ws)
	delete(o.takenAway, ws)
	o.settleOwedLocked(ws)
	return cause
}

// dropLeftAbandonments ends every owed take-back at the daemon's drain, which
// takes nothing back any more, and records each abandonment still left for any
// take-back. A daemon may live on past its drain, serving the workspaces its
// successor could not take yet: a mark left standing there would go on
// accepting evictions nothing carries out. Another suspension's mark goes with
// that suspension's own take-back (adoptWorkspace).
func (o *orchestrator) dropLeftAbandonments() {
	lost := map[ids.WorkspaceID]AbandonCause{}
	o.mu.Lock()
	for ws := range o.owedTakeBacks {
		lost[ws] = o.clearMarkLocked(ws)
	}
	for ws, cause := range o.abandonsAtTakeBack {
		lost[ws] = cause
		delete(o.abandonsAtTakeBack, ws)
	}
	o.mu.Unlock()
	for ws, cause := range lost {
		o.recordLostAbandonment(ws, cause)
	}
}

// recordLostAbandonment records at ERROR that CAUSE, an abandonment of WS's
// merge this daemon accepted, dies with its drain: the merge stands in its
// queue, and the daemon that takes it up next goes on with it. A cause that
// only puts the merge back in line loses nothing, since the gate it stands for
// is raised again from its own record there.
func (o *orchestrator) recordLostAbandonment(ws ids.WorkspaceID, cause AbandonCause) {
	if cause == "" || cause.requeues() {
		return
	}
	o.deps.Log.Global().Error("daemon.merge.abandon", "an accepted abandonment was not carried out before this daemon stopped working merges; the merge goes on where its workspace is served next and is to be evicted there", dlog.Context{
		dlog.KeyWorkspaceID: string(ws), "cause": string(cause)})
}

// errAbandonmentLeft is suspendFor's answer to a suspension that hands WS's
// merges on while an accepted abandonment still waits for a take-back here: the
// daemon they went to would never hear of it.
var errAbandonmentLeft = fmt.Errorf("merge: an accepted abandonment of the workspace's merge is not carried out yet")

// carryOutLeftAbandonment takes WS's merges back so the abandonment left for
// their take-back is carried out, and answers an error while it is not. The
// caller holds WS's move lock.
func (o *orchestrator) carryOutLeftAbandonment(ctx context.Context, ws ids.WorkspaceID) error {
	_, err := o.adoptWorkspace(ctx, ws)
	o.mu.Lock()
	cause, left := o.abandonsAtTakeBack[ws]
	o.mu.Unlock()
	if !left {
		return nil
	}
	refusal := fmt.Errorf("%w (%s, workspace %s): %w", errAbandonmentLeft, cause, ws, err)
	o.deps.Log.Global().Error(suspendTransfer.op, "the workspace's merges are not handed on: an abandonment accepted here could not be carried out", dlog.Context{
		dlog.KeyWorkspaceID: string(ws), "cause": string(cause), "error": refusal.Error()})
	return refusal
}

// awaitSuspendedRun waits for a run of WS a suspension took and that has not
// let go yet, within its let-go bound. A take-back meets one when the
// suspension's own wait was refused or left with its caller. Taken up beside
// it, the merge had two owners: a drop met the run's suspension with its mark
// gone, and the run's end deleted what the take-back had noted.
//
// THE RUN'S END NEVER WAITS FOR THE MOVE LOCK the caller holds: releasing a run
// (releaseInProcess) takes only the orchestrator's own lock and gives its slot
// back.
//
// NOR DOES THE DAEMON'S EXIT WAIT LONGER FOR IT: the drain waits for the same
// run in its own right, so what ends this wait ends the drain's, and the
// drain's one bound, the shorter, covers both.
func (o *orchestrator) awaitSuspendedRun(ctx context.Context, op string, ws ids.WorkspaceID) error {
	o.mu.Lock()
	r, running := o.runsByWorkspace[ws]
	suspending := running && r.suspending
	o.mu.Unlock()
	if !suspending {
		return nil
	}
	why, _ := r.suspendedFor()
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "lease": string(r.lease.ID), "by": why.by}
	letGo := func() error {
		o.deps.Log.Global().Debug(op, "the run a suspension took let go before the take-back read its merge", fields)
		return nil
	}
	// A RUN THAT HAS LET GO IS NEVER LATE: a take-back that comes once it has
	// (takeBackOnceLetGo) waits for nothing.
	select {
	case <-r.finished:
		return letGo()
	default:
	}
	expired := o.deps.Waits.NewTimer(letGoBound)
	defer expired.Stop()
	select {
	case <-r.finished:
		return letGo()
	case <-expired.C:
		err := fmt.Errorf("merge: the merge of %s, taken by %s, did not let go within %s", ws, why.by, letGoBound)
		o.deps.Log.Global().Error(op, "a suspended merge has not let go; its workspace's merges cannot be taken back beside it, and the take-back is tried again", withField(fields, "error", err.Error()))
		return err
	case <-ctx.Done():
		return fmt.Errorf("merge: the take-back's caller left before the merge of %s let go: %w", ws, ctx.Err())
	}
}

// heldBack reports whether ENTRY, left in its queue unheld, keeps every merge
// behind it from being admitted (admitFront).
func heldBack(entry mergestate.MergeQueueEntry) bool { return entry.State == mergestate.MergeAdmitted }
