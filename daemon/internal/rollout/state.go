package rollout

import (
	"context"

	"zettel/daemon/internal/bringup"
	"zettel/daemon/internal/health"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/workspacestate"
)

// State is the daemon's durable state as a handover moves it between daemons:
// who serves each workspace, the holds and the parks, and the statements only the
// last daemon may make. The state client is one (internal/wsm, whose DB says what
// each method promises).
type State interface {
	bringup.SessionLister
	bringup.SessionReader
	health.FaultRecorder
	health.FaultStore

	ReadOnly() bool
	Promote(ctx context.Context) error
	ConfirmOlderRefused(ctx context.Context) error
	ApplyContracts(ctx context.Context, last lastdaemon.Last) error
	Changes(ctx context.Context) (<-chan error, func())
	Workspace(ctx context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error)
	ListWorkspaces(ctx context.Context) ([]workspacestate.Workspace, error)
	RetireParksInRemoteControl(ctx context.Context) ([]ids.WorkspaceID, error)
	SetShimPID(ctx context.Context, id ids.WorkspaceID, pid *int) error
	AcquireLease(ctx context.Context, id ids.WorkspaceID, holder sessionstate.LeaseHolder, policy sessionstate.LeasePolicy) (sessionstate.Lease, error)
	ReleaseLease(ctx context.Context, leaseID ids.LeaseID) error
	Lease(ctx context.Context, id ids.WorkspaceID) (sessionstate.Lease, bool, error)
	ForeignLeases(ctx context.Context) ([]sessionstate.Lease, error)
	ReleaseStrandedHold(ctx context.Context, hold ids.LeaseID, daemon ids.InstanceID, gone lastdaemon.Departed) (bool, error)
	ReleaseForeignLease(ctx context.Context, lease sessionstate.Lease, proof lastdaemon.Departed) (bool, error)
	HandOffLease(id ids.LeaseID)
	TakeBackLease(id ids.LeaseID)
	LeaseHandedOff(id ids.LeaseID) bool
	AllMergeQueues(ctx context.Context) (map[mergestate.RepoKey][]mergestate.MergeQueueEntry, error)
	OwedMoveOf(ctx context.Context, id ids.WorkspaceID) (workspacestate.OwedMove, bool, error)
	OwedMoves(ctx context.Context) ([]workspacestate.OwedMove, error)
	ClaimServing(ctx context.Context, id ids.WorkspaceID, daemon ids.InstanceID) error
	ClaimUnownedServing(ctx context.Context, id ids.WorkspaceID, daemon ids.InstanceID) (sessionstate.ServingClaim, error)
	ClaimUnownedServingEvenFinished(ctx context.Context, id ids.WorkspaceID, daemon ids.InstanceID) (sessionstate.ServingClaim, error)
	ReleaseFinishedServing(ctx context.Context, daemon ids.InstanceID) ([]sessionstate.ServingRelease, error)
	Serving(ctx context.Context, id ids.WorkspaceID) (*ids.InstanceID, error)
	ServingOf(ctx context.Context, ids []ids.WorkspaceID) (map[ids.WorkspaceID]*ids.InstanceID, error)
	ReleaseServing(ctx context.Context, id ids.WorkspaceID, daemon ids.InstanceID) error
	ServedByOthers(ctx context.Context, daemon ids.InstanceID) ([]sessionstate.ServingRelease, error)
	ReleaseOthersServing(ctx context.Context, last lastdaemon.Last) ([]sessionstate.ServingRelease, error)
	ReleaseEndedServing(ctx context.Context, ended lastdaemon.Ended) ([]sessionstate.ServingRelease, error)
}
