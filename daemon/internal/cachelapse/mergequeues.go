package cachelapse

import (
	"context"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/mergestate"
)

// MergeQueueSink is told of every entry entering or leaving a merge queue
// once it is recorded. The Keeper is the production one.
type MergeQueueSink interface {
	MergeEnteredQueue(ws ids.WorkspaceID)
	MergeLeftQueue(ws ids.WorkspaceID)
}

// MergeQueueStore is the state client's writes that put a merge in its queue
// and take one out of it.
type MergeQueueStore interface {
	QueueMerge(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, ledger ids.LeaseID) (int, error)
	RemoveMergeQueueEntry(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, cause string) error
	LeaveQueueDeploying(ctx context.Context, m deploystate.DeployingMerge, cause string) (*deploystate.DeployingMerge, error)
	DropAdmittedMerge(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, lease ids.LeaseID, cause string) error
}

// ObserveMergeQueues answers the writes that put a merge in its queue
// (QueueMerge) and take one out of it (RemoveMergeQueueEntry,
// LeaveQueueDeploying, DropAdmittedMerge), each made through DB and then told to
// SINK. The composition puts them in front of the whole state client's own
// (wsm.Beneath).
//
// EVERY END OF A MERGE REACHES THE KEEPER. A merge leaves its queue when it
// lands, fails, is taken off, or a restart or a fork failure ends it, and each
// of those writes the removal through this one client; told after the write,
// the keeper reads the queues without the entry. A write that failed recorded
// nothing, so the sink is not told.
func ObserveMergeQueues(db MergeQueueStore, sink MergeQueueSink) *MergeQueueObserver {
	return &MergeQueueObserver{db: db, sink: sink}
}

// MergeQueueObserver is a MergeQueueStore that tells its sink
// (ObserveMergeQueues).
type MergeQueueObserver struct {
	db   MergeQueueStore
	sink MergeQueueSink
}

// QueueMerge records the entry, then tells the sink.
func (o *MergeQueueObserver) QueueMerge(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, ledger ids.LeaseID) (int, error) {
	place, err := o.db.QueueMerge(ctx, repo, id, ledger)
	if err != nil {
		return place, err
	}
	o.sink.MergeEnteredQueue(id)
	return place, nil
}

// RemoveMergeQueueEntry records the removal, then tells the sink.
func (o *MergeQueueObserver) RemoveMergeQueueEntry(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, cause string) error {
	if err := o.db.RemoveMergeQueueEntry(ctx, repo, id, cause); err != nil {
		return err
	}
	o.sink.MergeLeftQueue(id)
	return nil
}

// LeaveQueueDeploying records a landing's removal as it records it
// deploying, then tells the sink.
func (o *MergeQueueObserver) LeaveQueueDeploying(ctx context.Context, m deploystate.DeployingMerge, cause string) (*deploystate.DeployingMerge, error) {
	replaced, err := o.db.LeaveQueueDeploying(ctx, m, cause)
	if err != nil {
		return nil, err
	}
	o.sink.MergeLeftQueue(m.Workspace)
	return replaced, nil
}

// DropAdmittedMerge records the drop, then tells the sink.
func (o *MergeQueueObserver) DropAdmittedMerge(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, lease ids.LeaseID, cause string) error {
	if err := o.db.DropAdmittedMerge(ctx, repo, id, lease, cause); err != nil {
		return err
	}
	o.sink.MergeLeftQueue(id)
	return nil
}
