package merge

import (
	"context"
	"errors"
	"fmt"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/logging/logsite"
)

// A WORKSPACE ENTERS THE MERGE QUEUE COMPACTED, ON SONNET (owner ruling,
// 2026-11-26). Once a finish's finish stage has run, and before its merge
// takes its place in line, the daemon compacts the workspace's conversation
// for remediation (conversation.v1.PromptOrigin.
// PROMPT_ORIGIN_MERGE_ENQUEUE_COMPACTION) and switches its session to the
// latest Sonnet. Every keep-alive while the merge waits, and every turn the
// queue hands the workspace (a failing test gate, a conflict), then reads a
// small Sonnet context. A merge that ends without landing hands the
// workspace back on the model it ran before, with no second compaction.
//
// THE ORDER IS STRUCTURAL: the compaction ends, then the session switches to
// Sonnet, then the merge is put in line. The compaction has ended before the
// switch is asked for (Deps.CompactForQueue answers only then), so nothing
// the queue sends can reach the uncompacted conversation. The switch is
// applied before the merge is put in line (Deps.ApplyModel answers only once
// the session runs on Sonnet, waiting out any work held ahead of it), so no
// keep-alive while the merge waits, and no turn the queue hands the
// workspace, runs on the model it is leaving. It used to be answered once
// merely queued: a switch held behind work ahead of it let the merge go in
// line first, and the merge's hold then kept the switch from the session
// until the merge was evicted or began rebasing (2026-11-30). The restore is
// a set-model act on the workspace's prompt queue too, delivered ahead of
// every prompt queued after it (workspace.verbs.RestoreModel), so the handback
// runs on the model restored.
//
// A TEST REPAIR RUNS ON OPUS (owner ruling, 2026-12-19): the turn that repairs
// failing tests is handed over only after the session switched to Opus and
// was compacted there (intoRemediationModel), and the session returns to
// Sonnet once the repair ended (backToEnqueueModel). A conflict repair stays
// on Sonnet.
//
// EACH HALF IS ITS REPOSITORY'S TO TURN OFF (owner ruling, 2026-12-23;
// queuecontext.go): the compaction, the model switch, or both. Whether a merge
// switched its session is the model held for its return
// (wsm.MergeSwitchedModel). A merge that entered switched repairs its tests on
// RemediationModel, and so does one the user's own ask put in line unswitched
// (RequestMerge), whose model is held then; while its queue's switch is off,
// an unswitched session runs its own model through every repair, and is not
// compacted for a repair's model either.
//
// A merge that lands directly (a deploy remediation's, FinishRemediation)
// never passes through here: the merge queue lead keeps its own model.

// BriefEnqueueCompaction is the instructions of the compaction a workspace's
// merge enters the queue behind: what the summary must keep for the
// remediation turns the queue may hand the workspace.
const BriefEnqueueCompaction = "merge-enqueue-compaction"

// EnqueueModel is the model a workspace's session runs on while its merge is
// in the queue. `sonnet` is the family alias the served catalog carries, so
// it names the latest Sonnet without pinning a version.
const EnqueueModel = "sonnet"

// RemediationModel is the model a workspace's session runs on while it
// repairs its merge's failing tests (owner ruling, 2026-12-19). `opus` is the
// family alias the served catalog carries, so it names the latest Opus. A
// conflict repair stays on EnqueueModel.
const RemediationModel = "opus"

const opEnqueueCompaction = "daemon.merge.enqueue_compaction"

// compactForQueue compacts WS's conversation for remediation and switches its
// session to EnqueueModel, answering once the session runs on it, recording the model it ran on first so a merge that
// ends without landing restores it (restoreModel). REPO's queue may have
// turned either half off, which is then passed over. The request is not put in
// line unless both succeed: a merge never enters the queue on the context it
// was meant to leave behind.
//
// A COMPACTION THAT ENDED WITHOUT COMPLETING IS AN OUTCOME, NOT AN ERROR: the
// user stopped it, or the vendor failed it. It is answered as the deploy's
// one-line FAILURE, which withdraws the request and hands the workspace back
// (withdrawFinished), as a finish prompt hook that did not complete does. It
// used to be answered as an error, which left the request recorded with no
// wait standing, so the merge waited for the next daemon boot (2026-12-15: a
// user's stop of the compaction).
//
// An error is a step that could not be run at all, and the caller withdraws
// the request off its queue (withdrawEnqueueFailed), where requeue and discard
// reach it. It is recorded here at ERROR while the request stands; a withdrawn request's error (its context ended, as a deploy
// handover's transfer of the workspace ends it) is recorded by the caller as
// a withdrawal, not here as an error, and one the workspace's move to the
// successor daemon answered (bounce.ErrMovedAway) is recorded here and by the
// caller at INFO, the successor carrying the request on (enqueueFailed).
func (o *orchestrator) compactForQueue(ctx context.Context, ws ids.WorkspaceID, repo mergestate.RepoKey) (failure string, err error) {
	log := o.log(ctx, ws)
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws)}
	does, err := o.deps.DB.QueueContextOptimizationOf(ctx, repo)
	if err != nil {
		return "", o.enqueueFailed(ctx, log, logsite.Msg("could not read whether the queue compacts and switches the workspaces entering it; the merge is not put in line"), fields, err)
	}
	fields["compaction"], fields["model_switch"] = does.Compaction, does.ModelSwitch
	session, found, err := o.deps.DB.Session(ctx, ws)
	if err != nil {
		return "", o.enqueueFailed(ctx, log, logsite.Msg("could not read the session whose merge enters the queue; it is not compacted"), fields, err)
	}
	// THE FINISH WAS ASKED FROM A TURN, so a session stands; one missing is
	// a defect in what recorded the request.
	if !found {
		err := fmt.Errorf("merge: %s finished with no session recorded", ws)
		return "", o.enqueueFailed(ctx, log, logsite.Msg("the workspace whose merge enters the queue has no session; it is not compacted"), fields, err)
	}
	fields["model"] = session.Model
	if does.ModelSwitch {
		if err := o.deps.DB.HoldMergeRestoreModel(ctx, ws, session.Model); err != nil {
			return "", o.enqueueFailed(ctx, log, logsite.Msg("could not record the model the workspace returns to; it is not compacted"), fields, err)
		}
	} else {
		// A request the daemon re-runs may have been switched before the
		// repository turned the switch off: it goes back to its own model.
		// A RESTORE CUT SHORT ENDS THE REQUEST HERE, its model still held: the
		// request was withdrawn, or the successor daemon carries it on and
		// restores the model itself. Any other failure is recorded, and the
		// merge goes in line on the model it stands on.
		if failed := o.restoreModel(ctx, ws); failed != nil {
			err := o.enqueueFailed(ctx, log, failed.message, failed.fields, failed.err)
			if restoreCut(ctx, err) {
				return "", err
			}
		}
	}
	if does.Compaction {
		if failure, err := o.compactEntering(ctx, ws, log, fields); failure != "" || err != nil {
			return failure, err
		}
	}
	if does.ModelSwitch {
		fields["switched_to"] = EnqueueModel
		if err := o.deps.ApplyModel(ctx, ws, EnqueueModel); err != nil {
			return "", o.enqueueFailed(ctx, log, logsite.Msg("could not switch the compacted workspace's model; the merge is not put in line"), fields, err)
		}
	}
	log.Info(opEnqueueCompaction, "readied the workspace's context for the queue; its merge goes in line", fields)
	return "", nil
}

// compactEntering is compactForQueue's compaction, answering as it does.
func (o *orchestrator) compactEntering(ctx context.Context, ws ids.WorkspaceID, log dlog.Logger, fields dlog.Context) (failure string, err error) {
	instructions, err := o.deps.Briefs(BriefEnqueueCompaction, nil)
	if err != nil {
		return "", o.enqueueFailed(ctx, log, logsite.Msg("could not compose the compaction's instructions; it is not compacted"), fields, err)
	}
	closed, err := o.deps.CompactForQueue(ctx, ws, instructions)
	if err != nil {
		return "", o.enqueueFailed(ctx, log, logsite.Msg("the compaction of the workspace whose merge enters the queue could not be run; the merge is not put in line"), fields, err)
	}
	if closed != promptstate.CloseCompleted {
		log.Info(opEnqueueCompaction, "the compaction of the workspace whose merge enters the queue did not complete; the deploy is withdrawn", withField(fields, "close", closed.String()))
		return fmt.Sprintf("its enqueue compaction ended %s, not completed", closed), nil
	}
	return "", nil
}

// enqueueFailed records ERR, a failure of a compactForQueue step, at ERROR
// under opEnqueueCompaction with MESSAGE (the caller's own logsite.Msg, so
// each record keeps the caller's site), FIELDS and the error, and answers
// it. When CTX has ended the request was withdrawn mid-compaction: nothing is
// recorded here, since the caller's withdrawal record is the one record of
// that designed outcome, and the error is still answered.
//
// AN ERR OF bounce.ErrMovedAway IS A HANDOVER, NOT A FAILURE: the workspace
// moved to the successor daemon while its enqueue compaction was asked of
// this one, and the successor, which re-runs the request on adoption, carries
// it on. It is recorded at INFO and still answered, so the caller puts
// nothing in line here.
func (o *orchestrator) enqueueFailed(ctx context.Context, log dlog.Logger, message logsite.Message, fields dlog.Context, err error) error {
	switch {
	case ctx.Err() != nil:
	case errors.Is(err, bounce.ErrMovedAway):
		log.Info(opEnqueueCompaction, "the workspace moved to the successor daemon during its enqueue compaction; the successor carries the request on", withField(fields, "cause", err.Error()))
	default:
		log.Log(dlog.LevelError, opEnqueueCompaction, message, withField(fields, "error", err.Error()))
	}
	return err
}

// restoreModel switches WS's session back to the model it ran on before its
// merge entered the queue, when one is recorded: the merge ended without
// landing and the workspace is handed back, or its queue no longer switches
// models. Nothing is compacted. A failure is answered for the caller to
// record, nil when there was none.
//
// THE MODEL STAYS HELD UNTIL THE SWITCH BACK IS MADE. It used to be cleared as
// it was read, so a switch cut short, by a withdrawal or a handover, lost the
// model for good. One that could not be made for any other reason is
// forgotten: the workspace is handed back as it stands, and a later merge
// holds the model it runs then.
func (o *orchestrator) restoreModel(ctx context.Context, ws ids.WorkspaceID) *restoreFailure {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws)}
	model, held, err := o.deps.DB.MergeRestoreModel(ctx, ws)
	if err != nil {
		return &restoreFailure{message: logsite.Msg("could not read the model the handed-back workspace returns to; its model is not restored"), fields: fields, err: err}
	}
	if !held {
		return nil
	}
	fields["model"] = model
	restoreErr := o.deps.RestoreModel(ctx, ws, model)
	if restoreErr != nil && restoreCut(ctx, restoreErr) {
		return &restoreFailure{message: logsite.Msg("could not switch the handed-back workspace back to its model; the model stays held"), fields: fields, err: restoreErr}
	}
	// THE CLEAR RECORDS WHAT THE SWITCH DECIDED, so the context's end does not
	// cut it.
	clearErr := o.deps.DB.ClearMergeRestoreModel(context.WithoutCancel(ctx), ws)
	if restoreErr != nil {
		return &restoreFailure{message: logsite.Msg("could not switch the handed-back workspace back to its model"), fields: fields, err: errors.Join(restoreErr, clearErr)}
	}
	if clearErr != nil {
		return &restoreFailure{message: logsite.Msg("switched the handed-back workspace back to its model but could not forget it; the model stays held"), fields: fields, err: clearErr}
	}
	o.log(ctx, ws).Info(opEnqueueCompaction, "switched the handed-back workspace back to the model it ran before its merge", fields)
	return nil
}

// restoreFailure is a restoreModel that did not go through: the record its
// caller makes of it, and its error.
type restoreFailure struct {
	message logsite.Message
	fields  dlog.Context
	err     error
}

// restoreCut reports whether a switch back that answered ERR was cut short
// rather than failed: CTX ended, or the workspace moved to the successor
// daemon.
func restoreCut(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, bounce.ErrMovedAway)
}

// intoRemediationModel readies WS's session for a test-repair turn: it
// switches to RemediationModel, answering once the session runs on it, then
// compacts the conversation there, so the repair reads a context that Opus
// itself summarized. The turn is never handed to the session unless both
// succeed. A compaction that ended without completing is an error here: the
// repair turn is the merge's own and has no outcome of its own to answer it
// with. A repair delivered again after a restart switches and compacts again.
// A session its merge has not switched is left on its own model as it stands
// where the queue's switch is off; where it is on, the model it runs is held
// first, for its return. A queue whose compaction is off switches without
// compacting.
// A failure is recorded here at ERROR, once, and answered.
func (o *orchestrator) intoRemediationModel(ctx context.Context, ws ids.WorkspaceID) error {
	log := o.log(ctx, ws)
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws)}
	switched, err := o.deps.DB.MergeSwitchedModel(ctx, ws)
	if err != nil {
		return o.remediationModelFailed(ctx, log, logsite.Msg("could not read whether the merge switched the workspace's model; the repair is not handed to it"), fields, err)
	}
	does, queued, err := o.repairContext(ctx, ws)
	if err != nil {
		return o.remediationModelFailed(ctx, log, logsite.Msg("could not read whether the queue compacts before a test repair; the repair is not handed to the workspace"), fields, err)
	}
	fields["switched_to"], fields["compaction"] = RemediationModel, does.Compaction
	if !switched {
		if !does.ModelSwitch {
			delete(fields, "switched_to")
			log.Debug(opEnqueueCompaction, "the workspace repairs its tests on its own model: its queue switches none", fields)
			return nil
		}
		if err := o.holdRepairedModel(ctx, ws, queued); err != nil {
			return o.remediationModelFailed(ctx, log, logsite.Msg("could not record the model the workspace returns to; the repair is not handed to it"), fields, err)
		}
	}
	if err := o.deps.ApplyModel(ctx, ws, RemediationModel); err != nil {
		return o.remediationModelFailed(ctx, log, logsite.Msg("could not switch the workspace to the model that repairs its tests; the repair is not handed to it"), fields, err)
	}
	if !does.Compaction {
		log.Info(opEnqueueCompaction, "switched the workspace to the model that repairs its tests; its repair turn is handed over", fields)
		return nil
	}
	instructions, err := o.deps.Briefs(BriefEnqueueCompaction, nil)
	if err != nil {
		return o.remediationModelFailed(ctx, log, logsite.Msg("could not compose the compaction's instructions before the test repair; the repair is not handed to the workspace"), fields, err)
	}
	closed, err := o.deps.CompactForQueue(ctx, ws, instructions)
	if err != nil {
		return o.remediationModelFailed(ctx, log, logsite.Msg("the compaction before the test repair could not be run; the repair is not handed to the workspace"), fields, err)
	}
	if closed != promptstate.CloseCompleted {
		err := fmt.Errorf("merge: the compaction before the test repair of %s ended %s, not completed", ws, closed)
		return o.remediationModelFailed(ctx, log, logsite.Msg("the compaction before the test repair did not complete; the repair is not handed to the workspace"), withField(fields, "close", closed.String()), err)
	}
	log.Info(opEnqueueCompaction, "switched the workspace to the model that repairs its tests and compacted it; its repair turn is handed over", fields)
	return nil
}

// repairContext answers what the queue WS's tests are repaired for does to a
// workspace's context, and whether WS has a merge in that queue. A repair with
// none is the merge queue lead's, whose own finish lands directly
// (FinishRemediation): its queue is the one it leads. A repair of neither kind
// has no queue that could have turned anything off.
func (o *orchestrator) repairContext(ctx context.Context, ws ids.WorkspaceID) (does mergestate.QueueContextOptimization, queued bool, err error) {
	repo, err := o.queueOf(ctx, ws)
	if refusal, refused := Refused(err); refused && refusal.Arm == ArmNoSuchQueuedMerge {
		var leads bool
		if repo, leads, err = o.queueOfLead(ctx, workspacestate.SpaceMergeQueue, ws); err == nil && !leads {
			return mergestate.QueueContextOptimization{Compaction: true, ModelSwitch: true}, false, nil
		}
	} else {
		queued = true
	}
	if err != nil {
		return mergestate.QueueContextOptimization{}, false, err
	}
	does, err = o.deps.DB.QueueContextOptimizationOf(ctx, repo)
	return does, queued, err
}

// holdRepairedModel holds the model WS's session runs on for its return, when
// WS is QUEUED: a merge that ends without landing restores it (restoreModel).
// A repair outside the queue has no such ending, so nothing is held for it.
func (o *orchestrator) holdRepairedModel(ctx context.Context, ws ids.WorkspaceID, queued bool) error {
	if !queued {
		return nil
	}
	session, found, err := o.deps.DB.Session(ctx, ws)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("merge: workspace %s has no session to repair its tests", ws)
	}
	return o.deps.DB.HoldMergeRestoreModel(ctx, ws, session.Model)
}

// remediationModelFailed records ERR at ERROR under opEnqueueCompaction with
// MESSAGE and FIELDS, unless CTX has ended (the request was withdrawn, whose
// own record stands) or the workspace moved to the successor daemon, which
// carries the repair on (bounce.ErrMovedAway, INFO), and answers it.
func (o *orchestrator) remediationModelFailed(ctx context.Context, log dlog.Logger, message logsite.Message, fields dlog.Context, err error) error {
	switch {
	case ctx.Err() != nil:
	case errors.Is(err, bounce.ErrMovedAway):
		log.Info(opEnqueueCompaction, "the workspace moved to the successor daemon before its test repair; the successor carries the merge on", withField(fields, "cause", err.Error()))
	default:
		log.Log(dlog.LevelError, opEnqueueCompaction, message, withField(fields, "error", err.Error()))
	}
	return err
}

// backToEnqueueModel switches WS's session from RemediationModel back to
// EnqueueModel once its test repair ended, so every keep-alive while its merge
// waits again, and every turn the queue hands it, reads Sonnet. A failure is
// recorded here at ERROR and the merge goes on: the repair is done, and a
// merge that ends without landing restores the model it ran before anyway. One
// the run's own end cut is no fault, and is recorded at INFO.
func (o *orchestrator) backToEnqueueModel(ctx context.Context, ws ids.WorkspaceID) {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "switched_to": EnqueueModel}
	cut := logsite.Msg("the merge's run ended while the workspace was switched back to the queue's model after its test repair")
	switched, err := o.deps.DB.MergeSwitchedModel(ctx, ws)
	if err != nil {
		recordFailedUnder(ctx, o.log(ctx, ws), opEnqueueCompaction, logsite.Msg("could not read whether the merge switched the workspace's model, to switch it back after its test repair"), cut, fields, err)
		return
	}
	if !switched {
		o.log(ctx, ws).Debug(opEnqueueCompaction, "the workspace repaired its tests on its own model, which it keeps", fields)
		return
	}
	// THE SWITCH BACK IS MADE ONCE PER REPAIR. A merge that stepped aside is
	// switched back when its repair's turn ends, and its run, resuming the
	// fixing step from the record once it heads the queue again, reaches this
	// point a second time: the session already runs the queue's model, and a
	// second switch would wake a session that has none standing.
	session, found, err := o.deps.DB.Session(ctx, ws)
	if err != nil {
		recordFailedUnder(ctx, o.log(ctx, ws), opEnqueueCompaction, logsite.Msg("could not read the session to switch back to the queue's model after its test repair"), cut, fields, err)
		return
	}
	if found && session.Model == EnqueueModel {
		o.log(ctx, ws).Debug(opEnqueueCompaction, "the workspace already runs the queue's model after its test repair; it is not switched again", fields)
		return
	}
	if err := o.deps.ApplyModel(ctx, ws, EnqueueModel); err != nil {
		recordFailedUnder(ctx, o.log(ctx, ws), opEnqueueCompaction, logsite.Msg("could not switch the workspace back to the queue's model after its test repair"), cut, fields, err)
		return
	}
	o.log(ctx, ws).Info(opEnqueueCompaction, "switched the workspace back to the queue's model after its test repair", fields)
}
