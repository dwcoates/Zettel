package merge

import (
	"context"
	"errors"
	"fmt"
	"time"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/landingbound"
	"zettel/daemon/internal/state/deploystate"
	"zettel/logging/logsite"
)

// This file is ONE RUN OF A MERGE QUEUE LEAD'S DIRECT FINISH
// (remediationfinish.go) and its MOVE WITH ITS WORKSPACE, as transfer.go is a
// queued merge's.
//
// A FINISH RUNS IN ONE DAEMON. The transfer that hands the lead's workspace on
// (SuspendForTransfer) marks the workspace handed on, cuts the run and waits
// for it to be over, all before the workspace's serving is released, and the
// successor takes a finish up only once it serves that workspace
// (takeUpFinishes). So the run here is over before one there can begin. No run
// starts here for a workspace handed on (startRemediationFinish), which is
// decided under the lock that marks it.
//
// ACTS ARE CARRIED WHOLE (finishRun.carry): the suspension and the daemon's
// exit (Drain) alike wait for one under way and cut the run right after it, and
// none begins once either has taken the run. The suspension waits up to the
// act's own bound; the exit waits within MergeGitStopBound, the time it already
// gives a merge's git, since a replacement waits no longer for this process
// (daemonaddr.ClaimWaitBound). An act still going then is an ERROR.
//   - A LANDING, from its script to its record. Its script is never signaled:
//     one still going then is left running, and the next daemon waits for it
//     (landingscript.go).
//   - PUTTING A FINISH BEFORE THE USER, its escalation and its end, which are
//     two writes: cut between them, a finish the user was asked about would run
//     its step again.
//
// So are the short store writes and redraws between the steps, which a cut would
// record as failures. Everything else is cut at once, and the step recorded is
// done again: a gate changes nothing durable, a brief that sends the lead back
// is on record with the step (sendBack), and a deploy step is started again until
// a deploy covers its landing.
//
// THE DEPLOY A FINISH STARTS MAY HAND ITS OWN WORKSPACE OVER. The finish never
// waits for it: the rollout runs off the caller (Trigger.Landed), so the
// suspension that deploy brings waits for a run that waits for nothing of it.
//
// A RESTART OF THE LEAD'S SESSION CUTS NO FINISH. It hands the workspace to
// nobody, and the finish runs nothing in the session, so the run goes on, and
// the restart's take-back finds it running.

// finishRun is one run of a lead's finish in this daemon.
type finishRun struct {
	o      *orchestrator
	ws     ids.WorkspaceID
	cancel context.CancelCauseFunc
	// ended closes once the run is over and no longer registered.
	ended chan struct{}
	// step is where the run last moved the finish, and over that it put the
	// finish before the user, which ended it; the run's own goroutine alone
	// uses them.
	step deploystate.RemediationStep
	over bool

	// The rest is guarded by the orchestrator's mutex.

	// letGo is why the run is to end, nil while it is not: the suspension that
	// handed the workspace on (errHandedOver), or the daemon's exit
	// (errFinishCutByExit). The run is cut with it at once, or right after the
	// act it carries.
	letGo error
	// carrying is the act being carried whole, the zero act for none.
	carrying carriedAct
	// outlived is set once the exit stopped waiting for the act carried.
	outlived bool
	// actErr is how the last act carried ended, nil for one that did what it
	// does.
	actErr error
	// again asks for another run once this one is over.
	again bool
	// took is when the gate of the finish the run read began (StepAt), zero
	// until it read one, and accepted the same of a finish the lead made while
	// the run was registered. They differ when the run took an earlier one.
	took, accepted time.Time
}

// finishMove is where a transfer left a workspace's finish.
type finishMove int

const (
	// finishAway is a finish handed on: no run of it starts here.
	finishAway finishMove = iota + 1
	// finishBack is one whose workspace came back (AdoptWorkspace) and that
	// has not started here since.
	finishBack
)

// errFinishCutByExit is the cause the daemon's exit cuts a finish's run with.
// It is a cancellation, so the run's end is read as the exit's cut (cutUnder).
var errFinishCutByExit = fmt.Errorf("merge: the daemon is exiting; the next one carries the finish on: %w", context.Canceled)

// carriedAct is one act a finish's run carries whole: its name in the records,
// how long a suspension waits for it, and whether what it runs goes on by itself
// once the exit stops waiting for it.
type carriedAct struct {
	name   string
	bound  time.Duration
	runsOn bool
}

// The acts carried whole.
var (
	actStoreWrite    = carriedAct{name: "store_write", bound: finishStoreBound}
	actPutBeforeUser = carriedAct{name: "put_before_user", bound: finishBeforeUserBound}
	actLanding       = carriedAct{name: "landing", bound: finishLandingBound, runsOn: true}
)

// The bounds of the acts a suspension waits for, on top of the time a cut run
// has to let go (terminalDrainBound). Measured in the daemon's log over the 30
// hours before 2026-12-24.
const (
	// finishStoreBound is about three times the worst act of store writes and
	// one redraw: the queue's redraw took up to 3.3s.
	finishStoreBound = landingbound.FinishStore
	// finishBeforeUserBound is about twice the worst of putting a finish before
	// the user: the escalation's brief, 1.2s, and the two redraws around it, 3.3s
	// each.
	finishBeforeUserBound = 16 * time.Second
	// finishLandingBound is the wait for the landing's script, then
	// finishStoreBound for its record and redraw. A landing took 2.6s to 6.4s from
	// its gate's pass to its record; the script alone may take its whole bound.
	// It is the longest act, which every wait enclosing a transfer is derived from.
	finishLandingBound = landingbound.FinishCarry
)

// handedOnLocked reports whether a transfer handed WS's finish to another
// daemon and WS has not come back. Callers hold o.mu.
func (o *orchestrator) handedOnLocked(ws ids.WorkspaceID) bool {
	return o.finishMoves[ws] == finishAway
}

// handedOn is handedOnLocked, for a caller that does not hold o.mu.
func (o *orchestrator) handedOn(ws ids.WorkspaceID) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.handedOnLocked(ws)
}

// finishCameBack marks WS's finish as this daemon's again, when a transfer had
// handed it on.
func (o *orchestrator) finishCameBack(ws ids.WorkspaceID) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.handedOnLocked(ws) {
		o.finishMoves[ws] = finishBack
	}
}

// newFinishRunLocked registers a run of WS's finish and answers its context.
// Callers hold o.mu and found none registered.
//
// LIFE'S END DOES NOT CUT IT: the exit ends that lifetime under whatever runs
// in it, and an act carried whole must outlast that. The run ends by its own
// cancel alone (letGoLocked).
func (o *orchestrator) newFinishRunLocked(life context.Context, ws ids.WorkspaceID) (context.Context, *finishRun) {
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(life))
	r := &finishRun{o: o, ws: ws, cancel: cancel, ended: make(chan struct{})}
	o.remediationRuns[ws] = r
	return ctx, r
}

// end takes R off the register and tells whoever waits for it, answering
// whether another run was asked for meanwhile.
func (r *finishRun) end() bool {
	r.o.mu.Lock()
	delete(r.o.remediationRuns, r.ws)
	again := r.again || !r.accepted.IsZero() && !r.accepted.Equal(r.took)
	r.o.mu.Unlock()
	r.cancel(nil)
	close(r.ended)
	return again
}

// letGoLocked takes run R for WHY, cutting it unless it is carrying an act
// whole, which cuts it at its end. Callers hold o.mu.
func (r *finishRun) letGoLocked(why error) {
	r.letGo = why
	if r.carrying == (carriedAct{}) {
		r.cancel(why)
	}
}

// carry does ACT whole by running DO: a suspension or the daemon's exit
// arriving under it waits for it and cuts the run right after it, which carry
// then answers with the cause (letGo). No act of a run already taken begins.
// CTX is the run's. An act that failed by itself under either is an ERROR
// recorded here, since the run ends before its step is judged; a landing left
// running was recorded where it was left.
func (r *finishRun) carry(ctx context.Context, act carriedAct, do func() error) error {
	r.o.mu.Lock()
	if r.letGo != nil {
		defer r.o.mu.Unlock()
		return r.letGo
	}
	if r.carrying != (carriedAct{}) {
		r.o.mu.Unlock()
		panic(fmt.Sprintf("merge: the finish of %s carries one act inside another", r.ws))
	}
	r.carrying = act
	r.o.mu.Unlock()
	err := do()
	r.o.mu.Lock()
	r.carrying, r.actErr = carriedAct{}, err
	why := r.letGo
	r.o.mu.Unlock()
	if why == nil {
		return err
	}
	if err != nil && ctx.Err() == nil && !errors.Is(err, errLandingLeft) {
		fields := dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "step": string(r.step), "act": act.name, "error": err.Error()}
		if errors.Is(why, errHandedOver) {
			r.o.deps.Log.Global().Error(opRemediationFinish, "a step of the merge queue lead's finish failed while its workspace moved; the daemon that serves the workspace next runs it again", fields)
		} else {
			r.o.deps.Log.Global().Error(opRemediationFinish, "a step of the merge queue lead's finish failed while the daemon was exiting; the next daemon runs it again", fields)
		}
	}
	r.cancel(why)
	return errors.Join(why, err)
}

// endFinishesLocked takes every run of a finish for the daemon's exit and
// answers those it CUT and those CARRIED to the end of the act each has under
// way. One a suspension took already keeps its cause, and one an earlier drain
// waited out (outlived) is not waited for again. Callers hold o.mu and have set
// draining, which starts no run after it.
func (o *orchestrator) endFinishesLocked() (cut []*finishRun, carried map[*finishRun]carriedAct) {
	carried = map[*finishRun]carriedAct{}
	for _, r := range o.remediationRuns {
		if act := r.carrying; act != (carriedAct{}) && !r.outlived {
			carried[r] = act
		}
		if r.letGo != nil {
			continue
		}
		if r.carrying == (carriedAct{}) {
			cut = append(cut, r)
		}
		r.letGoLocked(errFinishCutByExit)
	}
	return cut, carried
}

// awaitCarried waits, within WAIT, for every run in CARRIED to complete its act
// and end, and records what the exit waited for and how long. An act still
// going then is an ERROR naming it and the bound, and its run is cut; the
// landing's script it may leave behind is not (carriedAct.runsOn).
func (o *orchestrator) awaitCarried(op string, carried map[*finishRun]carriedAct, wait stopWait) {
	log := o.deps.Log.Global()
	for r, act := range carried {
		fields := dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "act": act.name, "bound": wait.bound.String()}
		log.Info(op, "the exit waits for the act the merge queue lead's finish carries whole", fields)
		ended := false
		select {
		case <-r.ended:
			ended = true
		case <-wait.expired:
			// AN ACT OVER BY NOW IS NO OVERRUN, whichever of the two was seen.
			select {
			case <-r.ended:
				ended = true
			default:
			}
		}
		fields = withField(fields, "waited_ms", o.deps.Now().Sub(wait.began).Milliseconds())
		if ended {
			o.recordCarried(op, r, fields)
			continue
		}
		if act.runsOn {
			log.Error(op, "the landing the merge queue lead's finish carries whole outlived the exit's bound; it is left running, and the next daemon waits for it to end", fields)
		} else {
			log.Error(op, "the act the merge queue lead's finish carries whole outlived the exit's bound; it is cut where it stands", fields)
		}
		o.mu.Lock()
		r.outlived = true
		o.mu.Unlock()
		r.cancel(errFinishCutByExit)
	}
}

// recordCarried records, with FIELDS, how the act the exit waited for in run R,
// now over, ended. One that failed, and a landing left running, were each
// recorded as an ERROR where it happened.
func (o *orchestrator) recordCarried(op string, r *finishRun, fields dlog.Context) {
	o.mu.Lock()
	err := r.actErr
	o.mu.Unlock()
	log := o.deps.Log.Global()
	switch {
	case err == nil:
		log.Info(op, "the merge queue lead's finish completed the act it carried before the exit; the next daemon carries the finish on", fields)
	case errors.Is(err, errLandingLeft):
		log.Info(op, "the landing the merge queue lead's finish carried outlived its own bound under the exit and runs on; the next daemon waits for it to end", fields)
	default:
		log.Info(op, "the act the merge queue lead's finish carried under the exit failed; the next daemon runs it again", withField(fields, "error", err.Error()))
	}
}

// handFinishOnLocked marks WS's finish handed on with its workspace, and cuts
// its run unless it is carrying an act whole. Callers hold o.mu and have just
// marked the workspace taken by WHY.
func (o *orchestrator) handFinishOnLocked(ws ids.WorkspaceID, why suspension) {
	if !why.handedOn {
		return
	}
	o.finishMoves[ws] = finishAway
	r := o.remediationRuns[ws]
	if r == nil {
		return
	}
	r.letGoLocked(errHandedOver)
}

// awaitFinishLetGo waits for the run of WS's finish that its suspension took
// to be over, within the bound of the act it carries and the time a cut run
// has to let go, both counted from BEGAN, when the suspension began: the run
// was cut then, and ends beside the landings the transfer waited for first. A
// run that outlives it is an ERROR and refuses the transfer: the workspace must
// not be served elsewhere while its finish runs here.
func (o *orchestrator) awaitFinishLetGo(ctx context.Context, ws ids.WorkspaceID, why suspension, began time.Time) error {
	o.mu.Lock()
	r := o.remediationRuns[ws]
	if r == nil {
		o.mu.Unlock()
		return nil
	}
	carrying := r.carrying
	o.mu.Unlock()
	bound := carrying.bound + o.terminalDrainBound()
	log := o.deps.Log.Global()
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "bound": bound.String(), "carried_whole": carrying != (carriedAct{})}
	log.Info(why.op, "the merge queue lead's finish lets go before its workspace moves", fields)
	return o.awaitOwnEnd(ctx, log, why.op, ws, fields, r.ended, deadline{bound: bound, at: began.Add(bound)}, ownEnd{
		refusal: "merge: the merge queue lead's finish of %s did not let go within %s",
		late:    logsite.Msg("the merge queue lead's finish did not let go before the transfer's bound; the transfer is refused"),
		ended:   logsite.Msg("the merge queue lead's finish let go before its workspace moved"),
	})
}

// movedUnder reports whether CTX, a finish run's, was cut because its
// workspace is handed on.
func movedUnder(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), errHandedOver)
}

// movedWithWorkspace answers whether finish run R ended with ERR because its
// workspace is handed on, recording it as moved at INFO: the daemon that
// serves the workspace next does the recorded step again, so nothing goes back
// to the lead. A step that failed by itself meanwhile fails there again.
func (o *orchestrator) movedWithWorkspace(ctx context.Context, r *finishRun, fields dlog.Context, err error) bool {
	// THE ACT REFUSED FOR THE MOVE SAYS SO ITSELF (carry), under a run the
	// daemon's exit cut first as well.
	if !movedUnder(ctx) && !errors.Is(err, errHandedOver) {
		return false
	}
	// A FINISH PUT BEFORE THE USER ENDED (endGivenUpFinish records it): nothing
	// of it moves.
	if r.over {
		return true
	}
	o.deps.Log.Global().Info(opRemediationFinish, "the merge queue lead's finish moves with its workspace; the daemon that serves the workspace next carries it on from the step recorded",
		withField(withField(fields, "step", string(r.step)), "cause", err.Error()))
	return true
}

// beginFinish records finish F at its gate, recording why when it cannot. A
// workspace handed on is refused as one that moved (bounce.ErrMovedAway).
//
// THE MOVE LOCK ORDERS IT AGAINST THE SUSPENSION: a finish recorded here was
// recorded before the workspace moved, so its next daemon finds it, and one
// handed on is never taken for a leaked one (endLeakedGivenUpFinish), whose run
// here is just as gone.
func (o *orchestrator) beginFinish(ctx context.Context, f deploystate.RemediationFinish, fields dlog.Context) (deploystate.RemediationFinish, error) {
	defer o.lockMove(f.Workspace)()
	if o.handedOn(f.Workspace) {
		o.deps.Log.Global().Info(opRemediationFinish, "refused a remediation finish: its workspace is moving to another daemon", fields)
		return deploystate.RemediationFinish{}, fmt.Errorf("merge: workspace %s is moving to another daemon, so its finish was not recorded; finish it again: %w", f.Workspace, bounce.ErrMovedAway)
	}
	if err := o.endLeakedGivenUpFinish(ctx, f.Workspace, fields); err != nil {
		return deploystate.RemediationFinish{}, err
	}
	begun, err := o.deps.DB.BeginRemediationFinish(ctx, f)
	if errors.Is(err, deploystate.ErrRemediationFinishing) {
		o.deps.Log.Global().Info(opRemediationFinish, "refused a remediation finish while its finish runs", fields)
		return deploystate.RemediationFinish{}, refuse(ArmAlreadyMerging, f.Workspace, "this remediation's finish is already running")
	}
	if err != nil {
		o.deps.Log.Global().Error(opRemediationFinish, "could not record the remediation's finish", withField(fields, "error", err.Error()))
		return deploystate.RemediationFinish{}, err
	}
	return begun, nil
}

// takeUpHandedBack takes up the finishes this daemon handed on whose
// workspaces came back to it (a transfer that failed). It runs where the pass
// itself does not (Check): a daemon whose handover still stands serves no
// queue, yet it alone serves such a lead.
func (o *orchestrator) takeUpHandedBack(ctx context.Context) {
	o.mu.Lock()
	back := map[ids.WorkspaceID]bool{}
	for ws, move := range o.finishMoves {
		if move == finishBack {
			back[ws] = true
		}
	}
	o.mu.Unlock()
	if len(back) == 0 {
		return
	}
	life, leave, entered := o.enterDeployCheck()
	if !entered {
		o.deps.Log.Global().Info(opRemediationFinish, deployCheckNotRun, nil)
		return
	}
	defer leave()
	o.takeUpFinishes(life, func(ws ids.WorkspaceID) bool { return back[ws] })
}
