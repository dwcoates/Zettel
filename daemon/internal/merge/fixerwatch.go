package merge

import (
	"context"
	"fmt"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/logging/logsite"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/inflight"
)

// fixerStoppedSummary is what the user is told when the lead's fix turn
// ends with no finish under way.
const fixerStoppedSummary = "the merge queue lead's turn ended without landing a fix for the problems it dispatched; the queue waits for you"

// watchFixer settles check M of queue Q, dispatched to the lead, by
// where the lead's fix turn stands: the check is escalated to the user
// when that turn ended with no finish under way (owner ruling, 2026-11-17),
// since a lead that stops without fixing would otherwise hold the queue
// forever (2026-11-17 16:20, held 45 minutes). It NEVER WAITS: a turn still
// under way ends with an edge that runs the next pass (FixerTurnEnded), and
// a turn that ended while no daemon watched has its close in the turn
// store, which the boot's pass reads. THE TURN IS THE CHECK'S OWN RECORD
// (deploystate.DeployCheck.FixerTurn), the latest brief the daemon gave the lead
// for its fix; one held or never submitted is brought on (bringTurnOn). A
// finish under way owns the queue from there (finishFromStep), and
// its failed gate briefs the lead again (briefFixer).
func (o *orchestrator) watchFixer(ctx context.Context, q checkedQueue, m deploystate.DeployCheck, fields dlog.Context) {
	finish, err := o.finishUnderWay(ctx, q.key)
	if err != nil {
		o.roundFailed(ctx, q, m, "could not read whether the merge queue lead's finish is under way", err, fields)
		return
	}
	if finish != nil {
		o.deps.Log.Global().Info(opDeployCheck, "the lead's finish is under way; the queue stays held for its deploy", withField(fields, "finishing", string(finish.Workspace)))
		return
	}
	lead, found, err := o.deps.DB.LeadOf(ctx, workspacestate.SpaceMergeQueue, q.repository.ID)
	if err != nil {
		o.roundFailed(ctx, q, m, "could not read the merge queue lead the fix is dispatched to", err, fields)
		return
	}
	// A DISPATCH IS ONLY EVER RECORDED BY THE MEDIATOR, with its turn
	// (wsm.DispatchDeployCheck refuses one without), so neither is ever
	// missing from a dispatched check.
	if !found {
		panic(fmt.Sprintf("merge: the check of %s owed at %v is dispatched with no merge queue lead recorded", q.key, m.OwedAt))
	}
	turn := m.FixerTurn
	if turn.ID == "" {
		panic(fmt.Sprintf("merge: the check of %s owed at %v is dispatched with no fix turn recorded", q.key, m.OwedAt))
	}
	fields = withField(withField(fields, "lead", string(lead.Workspace)), "turn", string(turn.ID))
	// A LEAD THAT MOVED IS WATCHED WHERE IT WENT: its brief is on record, and
	// the round of the daemon that serves the workspace next brings it on. Tried
	// here it would be refused, and the user told of a failure there is none of.
	if o.handedOn(lead.Workspace) {
		o.leadNotServed(fields, TransferringAway)
		return
	}
	place, closed, err := o.bringTurnOn(ctx, lead.Workspace, fields, turn.ID, turn.Brief, conversationv1.PromptOrigin(turn.Origin))
	if err != nil && o.handedOn(lead.Workspace) {
		o.leadNotServed(withField(fields, "cause", err.Error()), TransferringAway)
		return
	}
	if err != nil {
		o.roundFailed(ctx, q, m, "could not tell where the merge queue lead's fix turn stands", err, fields)
		return
	}
	if place == turnUnderWay {
		o.deps.Log.Global().Info(opDeployCheck, "the lead's fix turn is under way; its end runs the check's next round", fields)
		return
	}
	// A BRIEF THAT LEFT THE QUEUE UNSENT NEVER RUNS (dropped, or folded into
	// another prompt), so the lead is judged by whether it has more to do.
	if place == turnRetired {
		idle, err := o.leadIdle(ctx, lead.Workspace, "")
		if err != nil {
			o.roundFailed(ctx, q, m, "could not read whether the merge queue lead whose brief was dropped has more to do", err, fields)
			return
		}
		if !idle {
			o.deps.Log.Global().Info(opDeployCheck, "the lead's fix brief left the prompt queue unsent and the lead has more to do; its next turn's end runs the check's next round", fields)
			return
		}
	}
	// A FIX TURN THE USER INTERRUPTED IS THE USER'S (owner ruling,
	// 2026-11-18): nothing is escalated into the session they took over; the
	// queue stays held for the fix they drive the lead to.
	if closed == promptstate.CloseKilled {
		o.deps.Log.Global().Info(opDeployCheck, "the user interrupted the lead's fix turn; the fix is left to the user's turns with the lead, and nothing is escalated", fields)
		return
	}
	if err := o.escalateForLead(ctx, q.key, fixerStoppedSummary, fields); err != nil {
		o.roundFailed(ctx, q, m, "the merge queue lead stopped without a fix, and its check could not be read to escalate it", err, fields)
	}
}

// FixerTurnEnded implements Orchestrator: a turn of WS ended, or a prompt held
// for it left the queue unsent, and when WS is
// a merge queue lead whose check is dispatched, a pass settles that check
// (watchFixer). Any other workspace's turn is no check's.
func (o *orchestrator) FixerTurnEnded(ctx context.Context, ws ids.WorkspaceID) {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws)}
	repo, isLead, err := o.queueOfLead(ctx, workspacestate.SpaceMergeQueue, ws)
	if err != nil {
		o.deployCheckFailed(ctx, fields, logsite.Msg("could not read whether the workspace whose turn ended is a merge queue lead; its check is settled by the next pass"), err)
		return
	}
	if !isLead {
		return
	}
	m, err := o.deps.DB.DeployCheckOf(ctx, repo)
	if err != nil {
		o.deployCheckFailed(ctx, withField(fields, "repo", string(repo)), logsite.Msg("could not read the lead's check after its turn ended; it is settled by the next pass"), err)
		return
	}
	// A FINISH SENT BACK TO FIX FOR NO DISPATCHED CHECK has no fixer watch
	// (briefFixer): this turn's end settles it when the lead stopped.
	if m == nil || !m.Dispatched {
		o.settleStoppedFix(repo, ws, withField(fields, "repo", string(repo)))
		return
	}
	o.deps.Log.Global().Info(opDeployCheck, "the lead's turn ended with its fix dispatched; its check is settled", withField(fields, "repo", string(repo)))
	o.checkAgain(ctx)
}

// briefFixer submits TURN, the brief that sends lead WS back to fix, which the
// write that sent its finish back recorded (wsm.SendRemediationBack). WATCHED is
// whether it was recorded on a dispatched check too, which then waits on it
// (watchFixer), so a pass runs to wait on it. LETGO releases the hold the caller
// submits under (holdBriefs), which that pass takes in its turn.
//
// A SUBMISSION MAY BE CUT AT ANY POINT: the turn is on record, and whoever takes
// the finish up next brings it on under the same id (settleStoppedFix).
func (o *orchestrator) briefFixer(ctx context.Context, ws ids.WorkspaceID, turn deploystate.FixerTurn, watched bool, letGo func(), fields dlog.Context) error {
	fields = withField(fields, "turn", string(turn.ID))
	_, err := o.submitCheckPrompt(ctx, ws, turn.ID, turn.Brief, conversationv1.PromptOrigin(turn.Origin))
	letGo()
	if err != nil && cutUnder(ctx, err) {
		o.deps.Log.Global().Info(opDeployCheck, "the submission of the lead's brief was cut; the daemon that takes its finish up submits it", withField(fields, "cause", err.Error()))
		return err
	}
	if watched {
		// THE PASS RUNS EITHER WAY: a brief that did not reach the queue is
		// submitted again by the round that waits on it (reattachTurn). It
		// outlives the caller's work, whose context ends with it.
		defer o.checkAgain(context.WithoutCancel(ctx))
	}
	if err != nil {
		o.deps.Log.Global().Error(opDeployCheck, "the lead's brief could not be submitted", withField(withField(fields, "error", err.Error()), "watched", watched))
	}
	return err
}

// checkAgain runs a deploy check pass, as an edge that needs a round would.
func (o *orchestrator) checkAgain(ctx context.Context) {
	if !o.async {
		o.Check(ctx)
		return
	}
	inflight.Go(func() { o.Check(ctx) })
}
