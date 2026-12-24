package merge

import (
	"context"

	"zettel/daemon/internal/dlog"
)

const opQueueContext = "daemon.merge.set_context_optimization"

// ContextOptimizationChange is one change to what a repository's queue does to
// the context of a workspace entering it (enqueuecompaction.go). A nil half
// is left as it stands.
type ContextOptimizationChange struct {
	Compaction, ModelSwitch *bool
}

// SetContextOptimization implements Orchestrator.
func (o *orchestrator) SetContextOptimization(ctx context.Context, scope RepositoryScope, change ContextOptimizationChange) error {
	log := o.deps.Log.Global()
	repository, key, err := o.scopedRepository(ctx, opQueueContext, "a merge queue's context optimization", scope)
	if err != nil {
		return err
	}
	fields := dlog.Context{"repo": string(key), "repository": repository.Dir}
	does, err := o.deps.DB.QueueContextOptimizationOf(ctx, key)
	if err != nil {
		log.Error(opQueueContext, "could not read the queue's context optimization", withField(fields, "error", err.Error()))
		return err
	}
	if change.Compaction != nil {
		does.Compaction = *change.Compaction
	}
	if change.ModelSwitch != nil {
		does.ModelSwitch = *change.ModelSwitch
	}
	fields["compaction"], fields["model_switch"] = does.Compaction, does.ModelSwitch
	if err := o.deps.DB.SetQueueContextOptimization(ctx, key, does); err != nil {
		log.Error(opQueueContext, "could not record the queue's context optimization", withField(fields, "error", err.Error()))
		return err
	}
	log.Info(opQueueContext, "set what the queue does to the context of a workspace entering it", fields)
	return nil
}
