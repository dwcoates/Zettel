package merge

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/landingbound"
	"zettel/daemon/internal/wsm"
	"zettel/logging/clock"
	"zettel/logging/logsite"
)

// This file is a merge MOVING WITH ITS WORKSPACE across a blue-green handover.
//
// A MERGE BELONGS TO THE DAEMON THAT SERVES ITS REQUESTER. It drives that
// workspace's own session, and a handover moves the session -- the shim is
// detached here and adopted by the successor -- so the merge moves with it,
// at the same moment, and never runs in two daemons or in none.
//
// THE MOVE IS A SUSPENSION AND A RESUME, the restart's own two halves. The
// transfer suspends the workspace's merge at a stopping point before the shim
// is detached (SuspendForTransfer: no git started after, the git in flight
// waited out, the merge's turn wait cut -- the turn itself lives on in the
// shim the successor adopts), which leaves its lease, queue entry and progress
// record standing; the successor's adoption of the workspace then takes every
// queue entry of it back exactly as a boot does (AdoptWorkspace), resuming the
// merge at its recorded step under the same lease, in the same bubble. A
// transfer that fails is taken back here by the same AdoptWorkspace.
//
// WHY NOT HOLD THE HANDOVER UNTIL THE MERGE ENDS: a handover never waits on
// work (owner ruling, 2026-09-27), and a merge's tests and repairs are
// unbounded work. A step boundary is what both ends already agree on: the
// progress record is written at every one, so the successor needs nothing the
// record does not carry.

// errHandedOver is the cause a transfer cuts a suspended run's waits with.
var errHandedOver = errors.New("merge: the workspace is handed over to the successor; the merge is suspended for it to resume")

// SuspendForTransfer brings the workspace's merge to a stopping point for its
// transfer, and stops this daemon admitting, running or queueing any merge of
// the workspace until it is taken back (AdoptWorkspace).
//
// It is bounded: the git in flight within MergeGitStopBound, the run's letting
// go within letGoBound, a landing's own end within ownEndBound. A run that does
// not let go is an error -- the
// transfer must not hand a session over to a successor while this daemon still
// drives it -- and the caller takes the workspace back. A merge queue lead's
// direct finish is cut and waited out the same way (finishrun.go).
func (o *orchestrator) SuspendForTransfer(ctx context.Context, ws ids.WorkspaceID) error {
	unlock := o.lockMove(ws)
	defer unlock()
	if err := o.suspendFor(ctx, ws, suspendTransfer); err != nil {
		return err
	}
	// ANOTHER MERGE'S LANDING MAY BE CLOSING THE WORKSPACE: it leaves only
	// once that landing's teardown is over (claimClosing).
	if err := o.awaitClosingLandings(ctx, ws, suspendTransfer.op); err != nil {
		return err
	}
	return o.awaitFinishLetGo(ctx, ws, suspendTransfer)
}

// errAlreadyHandedOn is what suspendFor answers a suspension this daemon
// takes back itself (a pause's or a handover's hold) for a workspace a
// suspension that hands it on (its transfer) already took: the workspace's
// merges are another daemon's now, so this one neither suspends nor takes
// back anything of them.
var errAlreadyHandedOn = errors.New("merge: the workspace's merges were already handed on; this daemon takes nothing of them back")

// lockMove takes WS's MOVE LOCK and answers its release. It serializes the
// steps that move a workspace's merges in or out of this daemon -- a
// transfer's suspension, a hold's suspension together with its take-back,
// and every take-back (AdoptWorkspace) -- so a hold can never take back a
// workspace between its transfer's suspension and the transfer's end
// (2026-11-15: a handover's hold took back a workspace its transfer had
// just handed on, and this daemon rebased a worktree whose session the
// successor drove, the session's turn still writing it).
func (o *orchestrator) lockMove(ws ids.WorkspaceID) func() {
	return o.moveLocks.Lock(ws)
}

// SuspendForRestart is SuspendForTransfer's stopping point taken for a
// RestartWorkspace (owner ruling, 2026-10-08): the restart bounces the shim the
// merge drives, so the merge lets go first and ResumeAfterRestart takes it
// back from the same durable rows a handover's successor reads. A merge only
// WAITING for the workspace to fall free lets go of its wait; it never blocks
// the restart, which is also the escape hatch for live work that went stale.
func (o *orchestrator) SuspendForRestart(ctx context.Context, ws ids.WorkspaceID) error {
	return o.suspendFor(ctx, ws, suspendRestart)
}

// ResumeAfterRestart takes the workspace's merges back after a restart's
// bounce, exactly as a successor adopts them (AdoptWorkspace), unless a
// transfer handed the workspace on meanwhile.
func (o *orchestrator) ResumeAfterRestart(ctx context.Context, ws ids.WorkspaceID) error {
	o.deps.Log.Global().Info("daemon.merge.restart", "the restart's bounce finished; the workspace's merges are taken back from their durable rows",
		dlog.Context{dlog.KeyWorkspaceID: string(ws)})
	// A TRANSFER THAT TOOK THE WORKSPACE SINCE KEEPS IT: only the transfer's
	// own end says whose it is.
	took, err := o.takeBackOwn(ctx, ws, suspendRestart)
	if took {
		o.checkAdopted(ctx, ws)
	}
	return err
}

// suspension names why a merge is brought to a stopping point, and every
// sentence a record says about a run it took.
type suspension struct {
	op    string
	cause error
	// moved is said once a suspended run let go.
	moved logsite.Message
	// by names the suspension in a record, as what stopped the merge.
	by string
	// resumes says what becomes of the suspended merge from here.
	resumes string
	// gateRerun says what becomes of a test gate the suspension cut.
	gateRerun string
	// keepsGateRun is a suspension the merge resumes from at the step it
	// recorded: the gate's run goes on on the test service, and the resumed
	// merge watches it again (gateservice.go). A suspension that sends the
	// merge round again instead stops the run.
	keepsGateRun bool
	// stepBoundary asks a run that began its steps to finish the step in
	// flight and let go at the next boundary, rather than at once.
	stepBoundary bool
	// handedOn reports that the suspension hands the merge to whoever owns it
	// next -- another daemon, or the next boot -- rather than to this
	// daemon's own take-back (AdoptWorkspace).
	handedOn bool
	// headExit is how a run this suspension takes leaves its queue's head,
	// the merge head metric's `exit` (Meter.ObserveMergeHead).
	headExit string
}

// takenBack reports whether this daemon takes a merge the suspension took
// back itself, so an abandonment arriving after it ends the merge here.
func (s suspension) takenBack() bool { return !s.handedOn }

var (
	suspendTransfer = suspension{headExit: HeadExitTransferred, op: "daemon.merge.transfer", cause: errHandedOver, handedOn: true,
		moved:     logsite.Msg("a merge is suspended at a stopping point for its workspace's transfer; the successor resumes it at the step it recorded"),
		by:        "its workspace's transfer",
		resumes:   "the successor resumes it at the step it recorded",
		gateRerun: "its run goes on on the test service, and the successor watches it again when it resumes the merge", keepsGateRun: true}
	suspendPause = suspension{headExit: HeadExitPaused, op: "daemon.merge.pause", cause: errPaused,
		moved:     logsite.Msg("a merge is suspended for its queue's pause; it resumes at the step it recorded once the queue is resumed"),
		by:        "its queue's pause",
		resumes:   "it stays suspended at the step it recorded until the queue is resumed",
		gateRerun: "its run goes on on the test service, and the merge watches it again once the queue is resumed", keepsGateRun: true}
	suspendRestart = suspension{headExit: HeadExitRestarted, op: "daemon.merge.restart", cause: errRestarting, stepBoundary: true,
		moved:     logsite.Msg("a merge is suspended at a stopping point for its workspace's restart; it resumes at the step it recorded once the restart finished"),
		by:        "its workspace's restart",
		resumes:   "it resumes at the step it recorded once the restart finished",
		gateRerun: "its run goes on on the test service, and the merge watches it again once the restart finished", keepsGateRun: true}
	// suspendDeployCheck is the merge queue lead's remediation finish taking
	// the hold of a queue nothing held (FinishRemediation): like a pause,
	// this daemon takes the merge straight back, and the queue's release by
	// the lead's approval of the fix's deploy kicks it on.
	suspendDeployCheck = suspension{headExit: HeadExitDeployCheck, op: opRemediationFinish, cause: errHeldForDeployCheck,
		moved:     logsite.Msg("a merge is suspended for the merge queue lead's remediation finish; it resumes at the step it recorded once the lead approves a deploy"),
		by:        "the merge queue lead's remediation finish",
		resumes:   "it stays suspended at the step it recorded until the lead approves a deploy",
		gateRerun: "its run goes on on the test service, and the merge watches it again once the lead approves a deploy", keepsGateRun: true}
	// suspendHandover is a deploy's handover holding every queue
	// (standingMoved): like a pause, this daemon takes the merge straight
	// back, so a handover that does not finish leaves it here to go on, and
	// the daemon that serves its workspace next resumes it.
	suspendHandover = suspension{headExit: HeadExitHandover, op: "daemon.merge.transfer", cause: errHandingOver,
		moved:     logsite.Msg("a merge is suspended for the handover; the daemon that serves its workspace next resumes it at the step it recorded"),
		by:        "the handover",
		resumes:   "the daemon that serves its workspace next resumes it at the step it recorded",
		gateRerun: "its run goes on on the test service, and the merge watches it again when it is resumed after the handover", keepsGateRun: true}
	// suspendExit is the daemon's exit (Drain). Its records are the drain's
	// own, so it is never handed to suspendFor and says nothing on moving.
	suspendExit = suspension{headExit: HeadExitDaemonExit, op: "daemon.merge.drain", cause: errDaemonExiting, handedOn: true,
		by:        "the daemon's exit",
		resumes:   "the next boot resumes it at the step it recorded",
		gateRerun: "its run goes on on the test service, and the next boot's merge watches it again", keepsGateRun: true}
	// suspendReturned is a workspace that came back to this daemon while its
	// merges could not be taken back (adoptMerges). It took no run, so it
	// says nothing of one: it stands so that a restart, which takes nothing
	// of a workspace another daemon has, takes these back.
	suspendReturned = suspension{op: "daemon.merge.adopt", by: "its return from a transfer",
		resumes: "it resumes at the step it recorded once a restart or another adoption takes the workspace's merges back"}
)

// suspendLocked marks R suspending for WHY. It is the ONE way a run starts
// suspending, so a suspended run always names the suspension that took it.
// The first suspension stands: a run already suspending was cut by it, and a
// later one (the daemon's exit under a paused merge) takes nothing further.
// Called with the orchestrator's mutex held.
func (r *run) suspendLocked(why suspension) {
	if r.suspending {
		return
	}
	r.suspending = true
	r.suspendedBy = why
}

// suspendedFor answers the suspension that took R, and false while R is not
// suspending.
func (r *run) suspendedFor() (suspension, bool) {
	r.o.mu.Lock()
	defer r.o.mu.Unlock()
	return r.suspendedBy, r.suspending
}

// errPaused is the cause a pause cuts a running merge with.
var errPaused = errors.New("merge: the queue was paused; the merge is suspended until the queue is resumed")

// errHeldForDeployCheck is the cause a remediation finish's hold cuts a
// running merge with.
var errHeldForDeployCheck = errors.New("merge: the merge queue lead's remediation finish holds the queue; the merge is suspended until the lead approves a deploy")

// errHandingOver is the cause a handover's hold cuts a running merge with.
var errHandingOver = errors.New("merge: a handover holds the queue; the merge is suspended for the daemon that serves its workspace next")

// suspendHeld brings every merge running in the held queues REPOS to a
// stopping point for WHY (a pause, or a handover's hold), at once, and takes
// each straight back from its durable rows: it then waits, recorded, as a
// resume the held pump does not start, and the queue's release (or the next
// daemon to serve it) goes on with it at the step it recorded. Every merge is
// attempted; the first failure is answered.
func (o *orchestrator) suspendHeld(ctx context.Context, repos []wsm.RepoKey, why suspension) error {
	paused := map[wsm.RepoKey]bool{}
	for _, repo := range repos {
		paused[repo] = true
	}
	o.mu.Lock()
	var running []ids.WorkspaceID
	for ws, r := range o.runsByWorkspace {
		if paused[r.repo] {
			running = append(running, ws)
		}
	}
	o.mu.Unlock()
	sort.Slice(running, func(i, j int) bool { return running[i] < running[j] })
	var first error
	for _, ws := range running {
		if err := o.suspendHeldOne(ctx, ws, why); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// suspendHeldOne is suspendHeld's suspension and take-back of one workspace,
// under its move lock: a workspace its transfer already handed on is left to
// the daemon it went to.
func (o *orchestrator) suspendHeldOne(ctx context.Context, ws ids.WorkspaceID, why suspension) error {
	unlock := o.lockMove(ws)
	defer unlock()
	err := o.suspendFor(ctx, ws, why)
	if errors.Is(err, errAlreadyHandedOn) {
		return nil
	}
	if err != nil {
		recordFailedUnder(ctx, o.deps.Log.Global(), why.op,
			logsite.Msg("could not suspend a running merge for {by}"),
			logsite.Msg("the suspension of a running merge for {by} ended with its caller"),
			dlog.Context{"by": why.by, dlog.KeyWorkspaceID: string(ws)}, err)
		var late *lateLetGoError
		if errors.As(err, &late) {
			o.takeBackOnceLetGo(late.run, why)
		}
		return err
	}
	_, err = o.takeBackOwnLocked(ctx, ws, why)
	return err
}

// takeBackOnceLetGo takes back, once it lets go, the merge of R, which a
// suspension of this daemon's own (WHY: a hold, a step aside) cut and which
// outlived the suspension's wait.
//
// A CUT MERGE IS TAKEN BACK HOWEVER LATE IT LETS GO. The hold stands though its
// wait was refused, so nothing else ever took the merge back: it stayed
// admitted at the head of its queue with nothing here to resume it, and the
// queue ran nothing more once it was released (2026-12-25: a paused head let
// go 2.33s after its cut, against a bound of 2s).
func (o *orchestrator) takeBackOnceLetGo(r *run, why suspension) {
	o.live.Add(1)
	inflight.Go(func() {
		defer o.live.Done()
		<-r.finished
		o.forgetMoved(r.ws)
		log := o.deps.Log.Global()
		fields := dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "by": why.by}
		took, err := o.takeBackOwn(context.Background(), r.ws, why)
		if err != nil {
			log.Error(why.op, "a merge that let go after its suspension's bound could not be taken back", withField(fields, "error", err.Error()))
			return
		}
		if took {
			log.Info(why.op, "a merge let go after its suspension's bound and is taken back", fields)
		}
	})
}

// takeBackOwn takes back WS's merges a suspension of this daemon's own
// (WHY: a hold, a step aside) took, under WS's move lock: unless a
// suspension that hands them on (a transfer) took them since, which leaves
// them where they went. It answers whether it took them back.
func (o *orchestrator) takeBackOwn(ctx context.Context, ws ids.WorkspaceID, why suspension) (bool, error) {
	unlock := o.lockMove(ws)
	defer unlock()
	return o.takeBackOwnLocked(ctx, ws, why)
}

// takeBackOwnLocked is takeBackOwn under WS's move lock, which the caller
// holds.
func (o *orchestrator) takeBackOwnLocked(ctx context.Context, ws ids.WorkspaceID, why suspension) (bool, error) {
	o.mu.Lock()
	prior, away := o.takenAway[ws]
	o.mu.Unlock()
	if away && !prior.takenBack() {
		o.deps.Log.Global().Info(why.op, "the workspace's merges were handed on by {handed_on_by} after {by} took them; they are not taken back here",
			dlog.Context{dlog.KeyWorkspaceID: string(ws), "handed_on_by": prior.by, "by": why.by})
		return false, nil
	}
	return true, o.adoptWorkspace(ctx, ws)
}

// errRestarting is the cause a restart cuts a suspended run's waits with.
var errRestarting = errors.New("merge: the workspace is restarting; the merge is suspended until the restart finished")

// suspendFor is the one stopping point a transfer and a restart share.
func (o *orchestrator) suspendFor(ctx context.Context, ws ids.WorkspaceID, why suspension) error {
	op := why.op
	o.mu.Lock()
	// A WORKSPACE ALREADY HANDED ON STAYS HANDED ON: its first suspension's
	// mark stands, and a suspension this daemon would take back itself
	// takes nothing (errAlreadyHandedOn).
	if prior, away := o.takenAway[ws]; away && !prior.takenBack() && why.takenBack() {
		o.mu.Unlock()
		o.deps.Log.Global().Info(op, "the workspace's merges were already handed on by {handed_on_by}; {by} neither suspends nor takes back anything of them",
			dlog.Context{dlog.KeyWorkspaceID: string(ws), "handed_on_by": prior.by, "by": why.by})
		return errAlreadyHandedOn
	}
	o.takenAway[ws] = why
	o.moves.take(ws)
	o.handFinishOnLocked(ws, why)
	wait := o.requested[ws]
	delete(o.requested, ws)
	// A MERGE REMEDIATING OUT OF LINE MOVES WITH THE WORKSPACE: the wait on
	// its fixing turn is withdrawn here, never left to fail when the session
	// leaves, which would put the merge back in line with its fix still
	// running (2026-10-31: a deploy's handover returned one mid-fix). Its
	// take-back -- the successor's, or this daemon's own -- arms it again
	// (recoverRemediating).
	o.forgetRemediationLocked(ws)
	r, running := o.runsByWorkspace[ws]
	mark, terminal := o.terminals[ws]
	// AN ABANDONED RUN IS ENDING (dequeue): no suspension takes it, and it
	// is waited for as a terminal is.
	abandoned := running && r.abandonedBy != ""
	// A RESTART WAITS FOR THE STEP IN FLIGHT (owner ruling, 2026-10-10). A
	// run that began its steps is asked to stop at its next step boundary and
	// goes on until it gets there; a transfer, and a run still only waiting
	// for its workspace, is suspended at once. The ask and the run's own
	// beginSteps are decided under this one lock, so a run that begins its
	// steps right now either sees the ask or is seen executing here.
	atBoundary := running && !terminal && !abandoned && why.stepBoundary
	if atBoundary {
		r.stopAtBoundary = true
		// A RUN IDLING BETWEEN STEPS in its chain stands at a boundary now:
		// it is suspended at once rather than waited for.
		atBoundary = r.executing && !r.idling
	}
	if running && !terminal && !abandoned && !atBoundary {
		r.suspendLocked(why)
	}
	o.mu.Unlock()
	log := o.deps.Log.Global()
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws)}
	if wait != nil {
		// THE REQUEST STAYS RECORDED: the successor re-arms it at adoption.
		wait.cancel()
		log.Info(op, "a merge request waiting for its turn to end moves with the workspace; the successor re-arms it", fields)
	}
	if !running {
		o.forgetMoved(ws)
		log.Debug(op, "the workspace has no merge running here; nothing to suspend", fields)
		return nil
	}
	fields["lease"] = string(r.lease.ID)
	if abandoned {
		return o.awaitOwnEnd(ctx, log, op, ws, withField(fields, "cause", string(r.abandonedFor())), r.finished, o.ownEndBound(), ownEnd{
			refusal: "merge: the abandoned merge of %s did not end within %s",
			late:    logsite.Msg("an abandoned merge did not end before the suspension's bound; the suspension is refused"),
			ended:   logsite.Msg("the merge was abandoned before the suspension took it; nothing is left to suspend"),
		})
	}
	if terminal {
		// A RUN IN ITS TERMINAL FINISHES HERE: its teardown is short and
		// local, and what it releases is the merge's end, not a step to move.
		return o.awaitOwnEnd(ctx, log, op, ws, fields, mark.done, o.ownEndBound(), ownEnd{
			refusal: "merge: the merge of %s did not finish its terminal within %s",
			late:    logsite.Msg("a merge in its terminal did not finish before the transfer's bound; the transfer is refused"),
			ended:   logsite.Msg("a merge finished its terminal before its workspace moved"),
		})
	}
	if atBoundary {
		// NO TIMER: the boundary comes when the step in flight ends, however
		// long its tests or its repair turn run, and the restart's caller
		// waits for it (owner ruling, 2026-10-10). A run that concludes
		// instead of reaching another boundary has nothing left to resume.
		fields["step"] = r.progressStep()
		log.Info(op, "the restart waits for the merge to finish the step in flight; it lets go at the next step boundary", fields)
		if o.onBoundaryAsk != nil {
			o.onBoundaryAsk()
		}
		select {
		case <-r.atBoundary:
		case <-r.finished:
			o.forgetMoved(ws)
			log.Info(op, "the merge concluded before its next step boundary; the restart proceeds with nothing to resume", fields)
			return nil
		case <-ctx.Done():
			// THE CALLER LEFT: the ask is withdrawn, so the merge never stops
			// for a restart no one is waiting to run -- unless it already
			// stopped, which the take-back after a refused restart resumes.
			if !r.withdrawBoundaryStop() {
				log.Info(op, "the restart's caller left as the merge reached its step boundary; the take-back resumes it", fields)
			} else {
				log.Info(op, "the restart's caller left before the merge's step boundary; the ask is withdrawn and the merge goes on", fields)
			}
			return ctx.Err()
		}
		fields["step"] = r.progressStep()
		log.Log(dlog.LevelInfo, op, why.moved, fields)
	} else {
		o.cutSuspended(log, r, why, fields)
	}
	return o.awaitLetGo(ctx, log, op, r, fields)
}

// cutSuspended cuts R, marked suspending for WHY, at its stopping point: its
// git gate stops and the commands in flight end (awaitStoppingPoints), the
// move is recorded, and its context is cancelled with the suspension's cause.
func (o *orchestrator) cutSuspended(log dlog.Logger, r *run, why suspension, fields dlog.Context) {
	wait, release := o.newStopWait()
	defer release()
	o.awaitStoppingPoints(why.op, []*run{r}, wait)
	fields["step"] = r.progressStep()
	log.Log(dlog.LevelInfo, why.op, why.moved, fields)
	r.cancel(why.cause)
}

// lateLetGoError refuses a suspension whose cut RUN outlived BOUND. The run is
// still ending, so whoever owns its merge next waits for it.
type lateLetGoError struct {
	run   *run
	bound time.Duration
}

func (e *lateLetGoError) Error() string {
	return fmt.Sprintf("merge: the merge of %s did not let go within %s", e.run.ws, e.bound)
}

// awaitLetGo waits, within its let-go bound, for the cut run R to finish,
// then forgets what this daemon remembers of its merges in memory: their
// durable rows are what a take-back reads. A run that outlives the bound is
// an ERROR and refuses the suspension (lateLetGoError).
func (o *orchestrator) awaitLetGo(ctx context.Context, log dlog.Logger, op string, r *run, fields dlog.Context) error {
	bound := o.letGoBound()
	expired := clock.System{}.NewTimer(bound)
	defer expired.Stop()
	select {
	case <-r.finished:
	case <-expired.C:
		err := &lateLetGoError{run: r, bound: bound}
		log.Error(op, "a suspended merge did not let go before the transfer's bound; the transfer is refused", withField(fields, "error", err.Error()))
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
	o.forgetMoved(r.ws)
	return nil
}

// letGoBound is how long a suspension waits for a cut run to let go.
//
// A REBASE LETS GO THROUGH GIT, a waiting member's and the head's own alike.
// The cut stops the rebase standing in the merge's worktree (a waiting
// member's by aborting it, standDownBackground), which is git work, and the
// terminal drain's bound is sized for SQLite writes, not for git: the git
// bound is given on top of it (2026-10-26: a waiting member's abort took 2.3s
// against 2s, and the handover's transfer of its workspace was refused;
// 2026-12-25: a head cut in its rebase let go after 2.33s, and its queue's
// pause was refused).
func (o *orchestrator) letGoBound() time.Duration {
	return o.gitStopBound() + o.terminalDrainBound()
}

// ownEnd is what awaitOwnEnd says of one way a run ends by itself: the
// refusal's error (formatted with the workspace and the bound), the record of
// a run that outlived the bound, and the record of one that ended.
type ownEnd struct {
	refusal     string
	late, ended logsite.Message
}

// awaitOwnEnd waits for a run a suspension leaves to end by itself -- one in
// its terminal, or abandoned, or a merge queue lead's finish
// (awaitFinishLetGo) -- as awaitEnd does, and forgets what this daemon
// remembers of its merges once it has.
func (o *orchestrator) awaitOwnEnd(ctx context.Context, log dlog.Logger, op string, ws ids.WorkspaceID, fields dlog.Context, done <-chan struct{}, bound time.Duration, says ownEnd) error {
	if err := o.awaitEnd(ctx, log, op, ws, fields, done, bound, says); err != nil {
		return err
	}
	o.forgetMoved(ws)
	return nil
}

// ownEndBound is how long a suspension waits for a run that ends by itself.
//
// A LANDING'S TERMINAL REMOVES WORKTREES, which is git work: up to two, its own
// workspace's and that of the other one it closes, each within the git bound,
// on top of the drain's bound for its SQLite writes. Measured 2026-12-23 and
// 24 over 26 landings, from the landing's record to its one worktree's removal,
// the session's stop included: 1.03s at the median, 4.42s at most, and 5 of
// them over the 2s the drain's bound alone gave.
//
// In production it is landingbound.End, which the bound of a caller waiting for
// the whole transfer is derived from.
func (o *orchestrator) ownEndBound() time.Duration {
	return landingbound.Worktrees*o.gitStopBound() + o.terminalDrainBound()
}

// awaitEnd waits, within BOUND, for DONE, the end of a run WS's
// suspension waits for. A run still going at the bound refuses the
// suspension, recorded at ERROR. A suspension whose caller is gone, as a
// transfer's is once the daemon exits, waits no longer: the exit gives its
// background work far less than this bound.
func (o *orchestrator) awaitEnd(ctx context.Context, log dlog.Logger, op string, ws ids.WorkspaceID, fields dlog.Context, done <-chan struct{}, bound time.Duration, says ownEnd) error {
	expired := clock.System{}.NewTimer(bound)
	defer expired.Stop()
	select {
	case <-done:
	case <-expired.C:
		err := fmt.Errorf(says.refusal, ws, bound)
		log.Log(dlog.LevelError, op, says.late, withField(fields, "error", err.Error()))
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
	log.Log(dlog.LevelInfo, op, says.ended, fields)
	return nil
}

// forgetMoved drops what this daemon remembers of a workspace's merges in
// memory: the successor owns them from here, through their durable rows. It
// takes the head book's lock first, as every drawing of a redraw does
// (drawInLine, moveHold), so once it returns no redraw draws them here.
func (o *orchestrator) forgetMoved(ws ids.WorkspaceID) {
	o.heads.mu.Lock()
	defer o.heads.mu.Unlock()
	o.mu.Lock()
	defer o.mu.Unlock()
	if lease, ok := o.ledgerOf[ws]; ok {
		o.bubbleTabs.forget(lease)
	}
	delete(o.ledgerOf, ws)
	delete(o.repoOf, ws)
	delete(o.resumes, ws)
	delete(o.displaces, ws)
}

// AdoptWorkspace takes every merge of one workspace into this daemon from its
// durable rows: a recorded request is re-armed, a queued merge put back in
// line, an admitted one resumed at its recorded step (recoverEntry, the boot's
// own per-entry recovery), and its async requests' hand-off re-armed. It is the successor's half of a handover, called
// once the workspace is its own, and the incumbent's take-back of a transfer
// that did not land. A queue whose merge closes the workspace once it lands is
// offered to the pump again as well.
//
// THE ADOPTION OF A DEPLOY MEDIATOR RUNS THE MEDIATION PASS (checkAdopted)
// once the merges are taken, whether or not they could be: its rounds were
// not run here while it was not served (Check's gate).
func (o *orchestrator) AdoptWorkspace(ctx context.Context, ws ids.WorkspaceID) error {
	err := o.adoptMerges(ctx, ws)
	o.checkAdopted(ctx, ws)
	return err
}

// adoptMerges is adoptWorkspace under WS's move lock.
func (o *orchestrator) adoptMerges(ctx context.Context, ws ids.WorkspaceID) error {
	unlock := o.lockMove(ws)
	defer unlock()
	// THE LEAD'S FINISH COMES BACK WITH THE WORKSPACE, whether or not its
	// merges can be read: this daemon alone serves it from here.
	o.finishCameBack(ws)
	err := o.adoptWorkspace(ctx, ws)
	if err != nil {
		o.keepReturned(ws)
	}
	return err
}

// keepReturned makes a transfer's mark on WS, whose merges came back and could
// not be read, one this daemon takes back itself (suspendReturned). Left as
// the transfer's, it would refuse every later restart of WS here.
func (o *orchestrator) keepReturned(ws ids.WorkspaceID) {
	o.mu.Lock()
	prior, away := o.takenAway[ws]
	returned := away && !prior.takenBack()
	if returned {
		o.takenAway[ws] = suspendReturned
	}
	o.mu.Unlock()
	if returned {
		o.deps.Log.Global().Info(suspendReturned.op, "the workspace came back but its merges could not be taken; its next restart or adoption here takes them",
			dlog.Context{dlog.KeyWorkspaceID: string(ws)})
	}
}

// adoptWorkspace is AdoptWorkspace under WS's move lock, which the caller
// holds.
func (o *orchestrator) adoptWorkspace(ctx context.Context, ws ids.WorkspaceID) error {
	const op = "daemon.merge.adopt"
	// ITS SESSION IS HERE WHETHER OR NOT ITS MERGES CAN BE TAKEN, so a wait on
	// a repair it makes for another's merge goes on (followFixer).
	o.mu.Lock()
	o.moves.back(ws)
	o.mu.Unlock()
	if err := o.seedLiveBubbles(ctx, []ids.WorkspaceID{ws}); err != nil {
		return fmt.Errorf("merge: adopt the live bubbles of %q: %w", ws, err)
	}
	if err := o.endStaleLandings(ctx, []ids.WorkspaceID{ws}); err != nil {
		return fmt.Errorf("merge: adopt the landing bubbles of %q: %w", ws, err)
	}
	queues, err := o.deps.DB.AllMergeQueues(ctx)
	if err != nil {
		o.deps.Log.Global().Error(op, "could not read the merge queues to take the workspace's merges", dlog.Context{
			dlog.KeyWorkspaceID: string(ws), "error": err.Error()})
		return fmt.Errorf("merge: adopt the merges of %q: %w", ws, err)
	}
	// A MERGE THAT CLOSES THE WORKSPACE WAITED FOR IT TOO (awayOf), so its
	// queue is offered again, whether the workspace came to run on here or
	// finished meanwhile, and whether or not the workspace's own merges could be
	// taken: nothing else would look at that merge again. The one it cannot
	// help is this daemon's own take-back of a transfer failing on those merges:
	// the transfer's mark stands until a later take-back, and awayOf reads it.
	defer func() {
		// SO DID A BATCH OF ITS OWN TO REPAIR (batchEntries).
		repo, mediates, err := o.mediates(ctx, ws)
		if err != nil {
			o.deps.Log.Global().Error(op, "could not read whether the workspace is a batch's mediator; the queue's next change runs its batch", dlog.Context{
				dlog.KeyWorkspaceID: string(ws), "error": err.Error()})
		} else if mediates {
			o.kick(repo)
		}
		for repo, entries := range queues {
			if slices.ContainsFunc(entries, func(entry wsm.MergeQueueEntry) bool {
				return entry.Workspace != ws && slices.Contains(entry.Closes(), ws)
			}) {
				o.kick(repo)
			}
		}
	}()
	var repos []wsm.RepoKey
	for repo, entries := range queues {
		for _, entry := range entries {
			if entry.Workspace != ws {
				continue
			}
			if err := o.recoverEntry(ctx, repo, entry); err != nil {
				return err
			}
			repos = append(repos, repo)
		}
	}
	sort.Slice(repos, func(i, j int) bool { return repos[i] < repos[j] })
	// THE MARK CLEARS WITH THE ABANDONMENT IT HELD, in one lock and only once
	// the merges are back: a dequeue either saw the mark and left its
	// abandonment here, or finds the merge as it stands now -- resuming, or
	// waiting in line -- and ends it there itself.
	o.mu.Lock()
	delete(o.takenAway, ws)
	cause, abandoned := o.abandonsAtTakeBack[ws]
	delete(o.abandonsAtTakeBack, ws)
	o.mu.Unlock()
	// A GATE PASSED BEFORE THE TAKE-BACK TAKES NOTHING FROM THE MERGE: it
	// resumes where the suspension stopped it. A gate raised after this has an
	// edge of its own.
	if abandoned && cause.requeues() && !o.standsAtColdGate(ws) {
		o.deps.Log.Global().Info(op, "the cold gate raised while a suspension held the merge was passed before its take-back; the merge goes on where it stood", dlog.Context{
			dlog.KeyWorkspaceID: string(ws), "cause": string(cause)})
		abandoned = false
	}
	if abandoned {
		o.deps.Log.Global().Info(op, "an abandonment that reached the merge while a suspension held it ends the merge at its take-back", dlog.Context{
			dlog.KeyWorkspaceID: string(ws), "cause": string(cause)})
		err = o.dequeue(ctx, ws, cause)
	}
	// QUEUED ONCE THE MARK IS CLEAR: a raise applied before then saw the mark
	// and was kept for this edge, and one applied after finds the merges back.
	// AFTER THE ABANDONMENT, so no gate is answered for a merge it dropped.
	o.queueColdGateEdge(coldGateEdge{ws: ws, kind: edgeTakenBack})
	if err != nil {
		return err
	}
	for _, repo := range repos {
		o.redrawQueue(ctx, repo)
		o.kick(repo)
	}
	if err := o.endBubblesOffQueue(ctx, "adopt"); err != nil {
		return err
	}
	o.deps.Log.Global().Info(op, "took the workspace's merges", dlog.Context{
		dlog.KeyWorkspaceID: string(ws), "entries": len(repos)})
	return nil
}

// holds reports whether this daemon already holds a workspace's merges.
func (o *orchestrator) holds(ws ids.WorkspaceID) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, held := o.repoOf[ws]
	return held
}

// isTakenAwayLocked reports whether a suspension took ws's merges and their
// take-back has not cleared the mark yet. Callers hold o.mu.
func (o *orchestrator) isTakenAwayLocked(ws ids.WorkspaceID) bool {
	_, away := o.takenAway[ws]
	return away
}

// ReviewQueues offers every repository with a merge queue to this daemon's
// pump, which judges each from its durable rows: its pause flag, the merges a
// restart or a transfer suspended, and its line. The takeover asks it once
// the outgoing daemon is gone (rollout.MergeMover), and again as each older
// daemon lets a workspace go. HANDEDLATER names the workspaces whose merges
// are still another daemon's or an adoption's to bring here (AdoptWorkspace);
// the review leaves their entries alone.
func (o *orchestrator) ReviewQueues(ctx context.Context, handedLater func(ids.WorkspaceID) bool) error {
	const op = "daemon.merge.review"
	o.reviews.Lock()
	defer o.reviews.Unlock()
	queues, err := o.deps.DB.AllMergeQueues(ctx)
	if err != nil {
		o.deps.Log.Global().Error(op, "could not read the merge queues to review them", dlog.Context{"error": err.Error()})
		return fmt.Errorf("merge: review the queues: %w", err)
	}
	repos := ids.Strings(queueRepos(queues))
	// A MERGE NO HANDOVER GAVE THIS DAEMON IS TAKEN HERE. A workspace with no
	// session and no serving row of the outgoing daemon's (a hidden merge
	// workspace) is never transferred, so its merge ran on there until that
	// daemon's exit suspended it "for the next boot" -- and a successor runs
	// no boot. Its admitted entry then held the queue's head with nothing to
	// resume it (2026-10-30, land-relationship-backfill: the queue stood
	// still until a bounce). Every entry this daemon does not hold yet is
	// recovered as a boot recovers it -- save one whose workspace an
	// adoption of the handover still hands here. The handover's adoptions
	// finish after the takeover, and each brings its workspace's merges
	// through AdoptWorkspace once the workspace's session is here; taken up
	// by the review first, a remediating merge was resumed with no session
	// to await its repairing turn on, and returned to line while that turn
	// still ran (2026-11-26 16:44:14, persistent-wifi-service).
	for _, repo := range repos {
		takenUp := false
		for _, entry := range queues[wsm.RepoKey(repo)] {
			if o.holds(entry.Workspace) {
				continue
			}
			if handedLater(entry.Workspace) {
				o.deps.Log.Global().Info(op, "leaves a merge whose workspace is still to come to this daemon", dlog.Context{
					dlog.KeyWorkspaceID: string(entry.Workspace), "repo": repo, "state": entry.State.String()})
				continue
			}
			o.deps.Log.Global().Info(op, "takes up a merge no handover gave this daemon", dlog.Context{
				dlog.KeyWorkspaceID: string(entry.Workspace), "repo": repo, "state": entry.State.String()})
			if err := o.recoverEntry(ctx, wsm.RepoKey(repo), entry); err != nil {
				return err
			}
			takenUp = true
		}
		if takenUp {
			o.redrawQueue(ctx, wsm.RepoKey(repo))
		}
		o.kick(wsm.RepoKey(repo))
	}
	o.deps.Log.Global().Info(op, "offered every merge queue to this daemon's pump", dlog.Context{"repos": repos})
	offered := make([]wsm.RepoKey, 0, len(repos))
	for _, repo := range repos {
		offered = append(offered, wsm.RepoKey(repo))
	}
	return o.offerOwedDrains(ctx, op, offered)
}

// ReturnPausedMerges puts every merge of WS that a handover paused back in
// line at its own place (wsm.RequeuePausedMerge), dropping its merge lease
// and progress: WS stays on this daemon until its work ends, however long
// that takes (owner ruling, 2026-11-15), and its paused merge must not hold
// the queue the successor serves meanwhile. The merge starts again from the
// queue, under the same bubble, once WS is served there. A merge admitted
// with no merge lease standing is a broken store: refused at ERROR, nothing
// moved.
func (o *orchestrator) ReturnPausedMerges(ctx context.Context, ws ids.WorkspaceID) error {
	const op = "daemon.merge.return_paused"
	unlock := o.lockMove(ws)
	defer unlock()
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws)}
	queues, err := o.deps.DB.AllMergeQueues(ctx)
	if err != nil {
		o.deps.Log.Global().Error(op, "could not read the merge queues to put the workspace's paused merge back in line; it holds its queue until the workspace moves", withField(fields, "error", err.Error()))
		return fmt.Errorf("merge: return the paused merges of %q: %w", ws, err)
	}
	for repo, entries := range queues {
		for _, entry := range entries {
			if entry.Workspace != ws || entry.State != wsm.MergeAdmitted {
				continue
			}
			if err := o.requeueAdmitted(ctx, op, repo, ws, requeueWhy{
				unleased: logsite.Msg("the paused merge's lease could not be read; it holds its queue until the workspace moves"),
				failed:   logsite.Msg("the paused merge could not be put back in line; it holds its queue until the workspace moves"),
				done:     logsite.Msg("the workspace waits here for its work to end, so the merge a handover paused goes back to its place in line; it starts again once its workspace moves"),
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// requeueWhy is what one requeue of an admitted merge records: its failure
// and its success.
type requeueWhy struct {
	// unleased is recorded when the merge's lease cannot be read or stands
	// not as a merge's, failed when the requeue's write fails, and done on
	// the requeue.
	unleased, failed, done logsite.Message
}

// requeueAdmitted puts WS's ADMITTED merge in REPO back at its own place in
// line, waiting under the same bubble, and drops its merge lease and progress
// in one write (wsm.RequeuePausedMerge); this daemon forgets its resume. It
// is the one way an admitted merge with no run goes back in line to start
// over, for every cause that sends one (ReturnPausedMerges, resumeIn). A
// merge admitted with no merge lease standing is a broken store: refused at
// ERROR, nothing moved.
func (o *orchestrator) requeueAdmitted(ctx context.Context, op string, repo wsm.RepoKey, ws ids.WorkspaceID, why requeueWhy) error {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "repo": string(repo)}
	lease, held, err := o.deps.DB.Lease(ctx, ws)
	if err == nil && (!held || lease.Holder != wsm.HolderMerge) {
		err = fmt.Errorf("merge: the admitted merge of %q holds no merge lease (held %v, holder %v)", ws, held, lease.Holder)
		fields["invariant_violation"] = "an admitted merge holds its merge lease"
	}
	if err != nil {
		o.deps.Log.Global().Log(dlog.LevelError, op, why.unleased, withField(fields, "error", err.Error()))
		return err
	}
	entry, err := o.entryOf(ctx, repo, ws)
	if err != nil {
		o.deps.Log.Global().Log(dlog.LevelError, op, why.failed, withField(fields, "error", err.Error()))
		return err
	}
	ledger := o.ledgerOfEntry(entry)
	if err := o.deps.DB.RequeuePausedMerge(ctx, repo, ws, lease.ID, ledger); err != nil {
		o.deps.Log.Global().Log(dlog.LevelError, op, why.failed, withField(fields, "error", err.Error()))
		return err
	}
	o.mu.Lock()
	delete(o.resumes, ws)
	o.mu.Unlock()
	o.deps.Log.Global().Log(dlog.LevelInfo, op, why.done, withField(fields, "ledger", string(ledger)))
	o.redrawQueue(ctx, repo)
	return nil
}
