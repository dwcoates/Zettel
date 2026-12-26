package boot

import (
	"context"

	"zettel/daemon/internal/bringup"
	"zettel/daemon/internal/health"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/workspacestate"
)

// State is what the boot reads and settles of the daemon's durable state: the
// registry, the parks, the holds and serving rows an ended daemon left, and
// the standing faults. The state client is one (internal/wsm, whose DB says what
// each method promises).
type State interface {
	bringup.SessionLister
	bringup.SessionReader
	health.FaultStore

	Workspace(ctx context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error)
	ListWorkspaces(ctx context.Context) ([]workspacestate.Workspace, error)
	ListRepositories(ctx context.Context) ([]workspacestate.Repository, error)
	MarkFinished(ctx context.Context, id ids.WorkspaceID, finish workspacestate.Finish) error
	RetireRepository(ctx context.Context, id ids.RepoID) (workspacestate.RetireReport, error)
	Lease(ctx context.Context, id ids.WorkspaceID) (sessionstate.Lease, bool, error)
	ForeignLeases(ctx context.Context) ([]sessionstate.Lease, error)
	ReleaseForeignLease(ctx context.Context, lease sessionstate.Lease, proof lastdaemon.Departed) (bool, error)
	AllHeldPrompts(ctx context.Context) ([]promptstate.HeldPrompt, error)
	Serving(ctx context.Context, id ids.WorkspaceID) (*ids.InstanceID, error)
	ReleaseOthersServing(ctx context.Context, last lastdaemon.Last) ([]sessionstate.ServingRelease, error)
}
