package drain

import (
	"context"

	"zettel/daemon/internal/bringup"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/workspacestate"
)

// State is what the drain reads and writes of the daemon's durable state: its
// own schedule, the hold a stand-down takes, and what says whether a session
// may be stood down. The state client is one (internal/wsm, whose DB says what
// each method promises).
type State interface {
	bringup.QueueLister
	bringup.RepositoryLister

	Workspace(ctx context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error)
	ListWorkspaces(ctx context.Context) ([]workspacestate.Workspace, error)
	Session(ctx context.Context, id ids.WorkspaceID) (sessionstate.Session, bool, error)
	Sessions(ctx context.Context) ([]sessionstate.Session, error)
	SetShimPID(ctx context.Context, id ids.WorkspaceID, pid *int) error
	SetSpawnedShim(ctx context.Context, id ids.WorkspaceID, spawn *ids.ProcessIdentity) error
	AcquireLease(ctx context.Context, id ids.WorkspaceID, holder sessionstate.LeaseHolder, policy sessionstate.LeasePolicy) (sessionstate.Lease, error)
	ReleaseLease(ctx context.Context, leaseID ids.LeaseID) error
	MergeQueue(ctx context.Context, repo mergestate.RepoKey) ([]mergestate.MergeQueueEntry, error)
	MergeRequestedOf(ctx context.Context, id ids.WorkspaceID) (bool, error)
	PutDrainSchedule(ctx context.Context, s deploystate.DrainSchedule) error
	ClearDrainSchedule(ctx context.Context) error
	DrainSchedule(ctx context.Context) (*deploystate.DrainSchedule, error)
}
