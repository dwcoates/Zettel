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
	"zettel/daemon/internal/wsm"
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
// ACTS ARE CARRIED WHOLE (finishRun.carry): the suspension waits for one
// under way and cuts the run right after it, and none begins once the
// workspace is handed on. The daemon's exit (Drain) waits for none: it cuts a
// run at once, whatever the run carries.
//   - A LANDING, from its script to its record. The script completes a landing
//     cut between its steps, but a git cut inside its merge can leave the main
//     checkout half written, which no later run repairs.
//   - A SEND-BACK, from the step's move to fixing to the lead's brief. A finish
//     at fixing whose lead was never briefed reads as one its lead gave up on.
//     One whose brief fails puts the finish before the user in the same act.
//
// So are the short store writes and redraws between the steps, which a cut would
// record as failures. Everything else is cut at once, and the step recorded is
// done again: a gate changes nothing durable, and a deploy step is started again
// until a deploy covers its landing.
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
	step wsm.RemediationStep
	over bool

	// The rest is guarded by the orchestrator's mutex.

	// handedOn is set once a suspension handed the workspace on.
	handedOn bool
	// carrying is the bound of the act being carried whole, zero for none.
	carrying time.Duration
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

// The bounds of the acts a suspension waits for, on top of the time a cut run
// has to let go (terminalDrainBound). Measured in the daemon's log over the 30
// hours before 2026-12-24.
const (
	// finishStoreBound is about three times the worst act of store writes and
	// one redraw: the queue's redraw took up to 3.3s.
	finishStoreBound = 10 * time.Second
	// finishSendBackBound is about twice the worst send-back, one that ends
	// before the user: the lead's failed brief and the escalation's, 1.2s
	// each, and the four redraws around them, 3.3s each. It is the longest act,
	// which every wait enclosing the transfer is derived from.
	finishSendBackBound = landingbound.FinishCarry
	// finishLandingBound is the landing script's own bound and its grace, then
	// finishStoreBound for its record and redraw. A landing took 2.6s to 6.4s from
	// its gate's pass to its record; the script alone may take its whole bound.
	finishLandingBound = landDirectBoundSeconds*time.Second + keptScriptGrace + finishStoreBound
)

// handedOnLocked reports whether a transfer handed WS's finish to another
// daemon and WS has not come back. Callers hold o.mu.
func (o *orchestrator) handedOnLocked(ws ids.WorkspaceID) bool {
	return o.finishMoves[ws] == finishAway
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

// newFinishRunLocked registers a run of WS's finish under LIFE and answers its
// context. Callers hold o.mu and found none registered.
func (o *orchestrator) newFinishRunLocked(life context.Context, ws ids.WorkspaceID) (context.Context, *finishRun) {
	ctx, cancel := context.WithCancelCause(life)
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

// carry runs ACT whole: a suspension arriving under it waits up to BOUND for
// it and cuts the run right after it, which carry then answers as
// errHandedOver. An act of a workspace already handed on never begins. CTX is
// the run's. An act that failed by itself under a suspension is an ERROR
// recorded here, since the move ends the run before its step is judged.
func (r *finishRun) carry(ctx context.Context, bound time.Duration, act func() error) error {
	r.o.mu.Lock()
	if r.handedOn {
		r.o.mu.Unlock()
		return errHandedOver
	}
	if r.carrying != 0 {
		r.o.mu.Unlock()
		panic(fmt.Sprintf("merge: the finish of %s carries one act inside another", r.ws))
	}
	r.carrying = bound
	r.o.mu.Unlock()
	err := act()
	r.o.mu.Lock()
	r.carrying = 0
	handedOn := r.handedOn
	r.o.mu.Unlock()
	if !handedOn {
		return err
	}
	if err != nil && ctx.Err() == nil {
		r.o.deps.Log.Global().Error(opRemediationFinish, "a step of the merge queue lead's finish failed while its workspace moved; the daemon that serves the workspace next runs it again",
			dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "step": string(r.step), "error": err.Error()})
	}
	r.cancel(errHandedOver)
	if err == nil {
		return errHandedOver
	}
	return err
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
	r.handedOn = true
	if r.carrying == 0 {
		r.cancel(errHandedOver)
	}
}

// awaitFinishLetGo waits for the run of WS's finish that its suspension took
// to be over, within the bound of the act it carries and the time a cut run
// has to let go. A run that outlives it is an ERROR and refuses the transfer:
// the workspace must not be served elsewhere while its finish runs here.
func (o *orchestrator) awaitFinishLetGo(ctx context.Context, ws ids.WorkspaceID, why suspension) error {
	o.mu.Lock()
	r := o.remediationRuns[ws]
	if r == nil {
		o.mu.Unlock()
		return nil
	}
	carrying := r.carrying
	o.mu.Unlock()
	bound := carrying + o.terminalDrainBound()
	log := o.deps.Log.Global()
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "bound": bound.String(), "carried_whole": carrying != 0}
	log.Info(why.op, "the merge queue lead's finish lets go before its workspace moves", fields)
	return o.awaitOwnEnd(ctx, log, why.op, ws, fields, r.ended, bound, ownEnd{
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
func (o *orchestrator) beginFinish(ctx context.Context, f wsm.RemediationFinish, fields dlog.Context) (wsm.RemediationFinish, error) {
	defer o.lockMove(f.Workspace)()
	o.mu.Lock()
	handedOn := o.handedOnLocked(f.Workspace)
	o.mu.Unlock()
	if handedOn {
		o.deps.Log.Global().Info(opRemediationFinish, "refused a remediation finish: its workspace is moving to another daemon", fields)
		return wsm.RemediationFinish{}, fmt.Errorf("merge: workspace %s is moving to another daemon, so its finish was not recorded; finish it again: %w", f.Workspace, bounce.ErrMovedAway)
	}
	if err := o.endLeakedGivenUpFinish(ctx, f.Workspace, fields); err != nil {
		return wsm.RemediationFinish{}, err
	}
	begun, err := o.deps.DB.BeginRemediationFinish(ctx, f)
	if errors.Is(err, wsm.ErrRemediationFinishing) {
		o.deps.Log.Global().Info(opRemediationFinish, "refused a remediation finish while its finish runs", fields)
		return wsm.RemediationFinish{}, refuse(ArmAlreadyMerging, f.Workspace, "this remediation's finish is already running")
	}
	if err != nil {
		o.deps.Log.Global().Error(opRemediationFinish, "could not record the remediation's finish", withField(fields, "error", err.Error()))
		return wsm.RemediationFinish{}, err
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
