package workspace

import (
	"context"
	"errors"
	"fmt"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lifecycleconfig"
	"zettel/daemon/internal/state/workspacestate"
	repoconfigv1 "zettel/proto/repoconfig/v1"
)

// THE MERGE QUEUE'S BATCH MEDIATORS (merge/batchmediator.go): each a child of the
// repository's merge queue lead, made for one batch and closed once it is done.

// opBatchMediators is the operation the mediators' verbs are recorded under.
const opBatchMediators = "daemon.workspace.batch_mediators"

// batchMediatorSpec is the create of the mediator NAME of a batch of LEAD's queue in
// the repository at REPODIR, on MODEL. It has no requester, so LEAD is told nothing of
// its turns, and no prompt: its session starts for its first repair.
func batchMediatorSpec(repoDir string, lead ids.WorkspaceID, name, model string) createRun {
	spec := createRun{CreateSpec: NewCreateSpec(lifecycleconfig.OriginatorUserOrWorkspace)}
	spec.RepoDir, spec.Name, spec.Model = repoDir, name, model
	spec.Parent = &lead
	spec.Landing = &workspacestate.LandingChoice{}
	spec.batchMediator = true
	return spec
}

// CreateBatchMediator implements Verbs. A name that cannot be taken is a refusal
// IsNameRefusal knows.
func (v *verbs) CreateBatchMediator(ctx context.Context, repoDir string, lead ids.WorkspaceID, name string, cfg *repoconfigv1.LeadAgent) (workspacestate.Workspace, error) {
	agent := LeadAgentOf(cfg)
	fields := dlog.Context{"repo": repoDir, "lead": string(lead), "name": name, "model": agent.Model}
	made, err := v.startCreate(ctx, batchMediatorSpec(repoDir, lead, name, agent.Model))
	if IsNameRefusal(err) {
		v.deps.Log.Global().Info(opBatchMediators, "a batch's mediator cannot have the name chosen for it", dlog.WithCause(fields, err))
		return workspacestate.Workspace{}, err
	}
	if err != nil {
		v.deps.Log.Global().Error(opBatchMediators, "a batch's mediator could not be made", dlog.WithCause(fields, err))
		return workspacestate.Workspace{}, fmt.Errorf("make the batch mediator %q: %w", name, err)
	}
	if err := v.setLeadEffort(ctx, made.ID, agent.Effort); err != nil {
		return workspacestate.Workspace{}, errors.Join(err, v.UndoCreation(context.WithoutCancel(ctx), made.ID))
	}
	v.deps.Log.Global().Info(opBatchMediators, "made a batch's mediator", withWorkspace(fields, made.ID))
	return made, nil
}

// CloseBatchMediator implements Verbs: finishes WS as delivered, interrupting nothing.
// What must end first is a refusal IsFinishRefusal knows.
func (v *verbs) CloseBatchMediator(ctx context.Context, ws ids.WorkspaceID) error {
	return v.finishQuietly(ctx, ws, workspacestate.FinishByDaemon, workspacestate.OutcomeDelivered, workspacestate.ChildrenHold)
}

// IsNameRefusal reports whether ERR, from a create, refuses the name it was given.
func IsNameRefusal(err error) bool {
	refused, ok := AsRefusal(err)
	if !ok {
		return false
	}
	switch refused.Arm {
	case ArmInvalidName, ArmNameReserved, ArmNameHeld, ArmNameBranchExists:
		return true
	}
	return false
}

// IsFinishRefusal reports whether ERR, from a finish, says what must end before the
// workspace can close, rather than a failure.
func IsFinishRefusal(err error) bool { return isFinishRefusal(err) }
