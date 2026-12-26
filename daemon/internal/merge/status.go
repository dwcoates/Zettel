package merge

import (
	"context"
	"fmt"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/workspacestate"
)

// QueueStatus is one registered repository's queue as it stands.
type QueueStatus struct {
	// Repository is the registered repository the queue belongs to.
	Repository workspacestate.Repository
	// Queue is its queue, every started member's step filled in.
	Queue QueueSnapshot
	// OffQueue are its merges that left the queue without landing and whose
	// requests still stand, oldest departure first (offqueue.go).
	OffQueue []OffQueueMember
	// DeployCheck is the deploy check the queue waits on, nil while it owes
	// none (owedDeployCheck).
	DeployCheck *OwedDeployCheck
	// Deploying is the queue's landed merge whose deploy's check is still
	// owed, listed at the front as running its deploying step until the
	// check ends (deployingstage.go); nil while none stands.
	Deploying *QueueMember
	// ContextOptimization is what the queue does to the context of a workspace
	// entering it (queuecontext.go).
	ContextOptimization mergestate.QueueContextOptimization
	// Batching is whether the queue lands its merges in batches, and the batch
	// at hand (batching.go).
	Batching BatchingStatus
}

// Status implements Orchestrator.
func (o *orchestrator) Status(ctx context.Context, scope *RepositoryScope) ([]QueueStatus, error) {
	const op = "daemon.merge.status"
	var queues []registeredQueue
	if scope != nil {
		repository, key, err := o.readScopedRepository(ctx, op, "a merge queue status", *scope)
		if err != nil {
			return nil, err
		}
		queues = []registeredQueue{{repository: repository, key: key}}
	} else {
		// ONE UNREADABLE REGISTRATION NEVER FAILS THE REST: a repository
		// whose queue key cannot be resolved (its checkout deleted) is
		// passed over at WARN, as every other sweep of the registry does.
		all, err := o.registeredQueues(ctx, op)
		if err != nil {
			o.deps.Log.Global().Error(op, "could not read the repository registry to answer the merge queues' status", dlog.WithCause(nil, err))
			return nil, fmt.Errorf("merge: reading the repository registry: %w", err)
		}
		queues = all
	}
	// THE MERGES OFF THEIR QUEUES ARE JUDGED NOW: a status read is an
	// agent's, which may wait on git, and it answers what holds now.
	if o.judgeOffQueue(ctx) {
		o.publishOffQueue(ctx)
	}
	out := make([]QueueStatus, 0, len(queues))
	for _, registered := range queues {
		repository, key := registered.repository, registered.key
		queue, err := o.readQueueToAnswer(ctx, key)
		if err != nil {
			o.deps.Log.Global().Error(op, "could not read a repository's merge queue", dlog.WithCause(dlog.Context{"repository": string(repository.ID), "repo": string(key)}, err))
			return nil, fmt.Errorf("merge: reading the queue of %s: %w", repository.ID, err)
		}
		o.events.mu.Lock()
		for i := range queue.Members {
			if queue.Members[i].Started {
				queue.Members[i].Step = o.events.steps[queue.Members[i].Workspace]
			}
		}
		o.events.mu.Unlock()
		off, err := o.offQueueOf(ctx, repository)
		if err != nil {
			o.deps.Log.Global().Error(op, "could not read a repository's merges off its queue", dlog.WithCause(dlog.Context{"repository": string(repository.ID)}, err))
			return nil, fmt.Errorf("merge: reading the merges off the queue of %s: %w", repository.ID, err)
		}
		deployCheck, err := o.owedDeployCheck(ctx, key)
		if err != nil {
			o.deps.Log.Global().Error(op, "could not read the deploy check a repository's queue waits on", dlog.WithCause(dlog.Context{"repository": string(repository.ID)}, err))
			return nil, fmt.Errorf("merge: reading the deploy check of %s: %w", repository.ID, err)
		}
		deploying, err := o.deps.DB.DeployingMergeOf(ctx, key)
		if err != nil {
			o.deps.Log.Global().Error(op, "could not read a repository's landed merge still deploying", dlog.WithCause(dlog.Context{"repository": string(repository.ID)}, err))
			return nil, fmt.Errorf("merge: reading the merge still deploying in %s: %w", repository.ID, err)
		}
		optimization, err := o.deps.DB.QueueContextOptimizationOf(ctx, key)
		if err != nil {
			o.deps.Log.Global().Error(op, "could not read what a repository's queue does to the context of a workspace entering it", dlog.WithCause(dlog.Context{"repository": string(repository.ID)}, err))
			return nil, fmt.Errorf("merge: reading the context optimization of %s: %w", repository.ID, err)
		}
		batching, err := o.batchingStatusOf(ctx, key)
		if err != nil {
			o.deps.Log.Global().Error(op, "could not read whether a repository's queue lands its merges in batches", dlog.WithCause(dlog.Context{"repository": string(repository.ID)}, err))
			return nil, fmt.Errorf("merge: reading the batching of %s: %w", repository.ID, err)
		}
		status := QueueStatus{Repository: repository, Queue: queue, OffQueue: off, DeployCheck: deployCheck, ContextOptimization: optimization, Batching: batching}
		if deploying != nil {
			member := deployingMember(*deploying)
			status.Deploying = &member
		}
		out = append(out, status)
	}
	return out, nil
}

// readQueueToAnswer reads REPO's queue as readQueue does, and says of each
// merge waiting for a workspace another daemon serves which one, and which
// daemon (WaitElsewhere).
func (o *orchestrator) readQueueToAnswer(ctx context.Context, repo mergestate.RepoKey) (QueueSnapshot, error) {
	stored, err := o.deps.DB.MergeQueue(ctx, repo)
	if err != nil {
		return QueueSnapshot{}, err
	}
	queue, err := o.snapshotOf(ctx, o.deps.DB, repo, stored)
	if err != nil {
		return QueueSnapshot{}, err
	}
	// THE LINE'S MEMBERS ARE ITS ENTRIES, IN ORDER (snapshotOf).
	for i, entry := range inLine(stored) {
		queue.Members[i].Elsewhere = o.waitElsewhereOf(entry, queue.Members[i].Name)
	}
	return queue, nil
}
