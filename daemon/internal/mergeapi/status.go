package mergeapi

import (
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
