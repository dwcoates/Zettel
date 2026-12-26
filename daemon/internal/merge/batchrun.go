package merge

import (
	"context"
	"slices"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
)

// DropFromBatch implements Orchestrator: the lead, or the batch's mediator for a
// merge of its own batch, takes a merge that cannot land off the queue, from which it can be requeued. The batch goes on without it: the
// merges after it are brought in again (batchWalk).
func (o *orchestrator) DropFromBatch(ctx context.Context, ws ids.WorkspaceID, merge, why string) error {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "merge": merge, "why": why}
	return o.asBatchLead(ws, true, fields, func(ctx context.Context, q checkedQueue) error {
		mode, err := o.deps.DB.QueueBatchingOf(ctx, q.key)
		if err != nil {
			return err
		}
		batches := slices.Clone(mode.Repairing)
		if mode.Batch != nil {
			batches = append(batches, *mode.Batch)
		}
		own := slices.Contains(mode.Mediators, ws)
		var held []mergestate.BatchMember
		for _, b := range batches {
			if !own || b.Mediator == ws {
				held = append(held, b.Members...)
			}
		}
		at := slices.IndexFunc(held, func(m mergestate.BatchMember) bool { return m.Name == merge })
		if at < 0 {
			return refuseBatch(ws, BatchRefusal{Merges: []RefusedBatchMerge{{Name: merge, Why: "no batch holds a merge under this name", Closest: closestNames(merge, batchNames(mergestate.QueueBatch{Members: held}))}}})
		}
		if err := o.leaveBatch(ctx, held[at], why); err != nil {
			return err
		}
		o.deps.Log.Global().Info(opBatching, "a merge was taken out of its batch; the rest goes on without it", withField(fields, "repo", string(q.key)))
		return nil
	})
}

// leaveBatch takes MEMBER off its queue, because WHY.
func (o *orchestrator) leaveBatch(ctx context.Context, member mergestate.BatchMember, why string) error {
	o.mu.Lock()
	o.batchDrops[member.Workspace] = why
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		delete(o.batchDrops, member.Workspace)
		o.mu.Unlock()
	}()
	return o.dequeue(ctx, member.Workspace, CauseBatchDropped)
}

// batchDropSentence is the sentence of WS's merge as the lead takes it off the
// queue, with why.
func (o *orchestrator) batchDropSentence(ws ids.WorkspaceID) string {
	o.mu.Lock()
	why := o.batchDrops[ws]
	o.mu.Unlock()
	if why == "" {
		return abandonSummaries[CauseBatchDropped]
	}
	return abandonSummaries[CauseBatchDropped] + ": " + why
}
