package health

import (
	"context"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/faultstate"
	"zettel/daemon/internal/state/workspacestate"
)

// State is what the health surface asks of the daemon's durable state: the
// faults it opens, closes and reports, and the workspace a fault stands on. The
// state client is one (internal/wsm, whose DB says what each method promises).
type State interface {
	Workspace(ctx context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error)
	OpenFault(ctx context.Context, f faultstate.Fault) (ids.FaultID, error)
	CloseFault(ctx context.Context, id ids.FaultID, at time.Time) error
	OpenFaults(ctx context.Context, scope faultstate.FaultScope) ([]faultstate.Fault, error)
}
