package health

import (
	"context"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/faultstate"
)

// State is what the health surface asks of the daemon's durable state: the
// faults it opens, closes and reports, and the directory of the workspace a fault
// stands on. The state client answers the faults (internal/wsm, whose DB says what
// each method promises), and turnpath.HealthState the directory, so that this package names
// no workspace row.
type State interface {
	// StoredDir is the directory a workspace's row holds, read from the database at
	// each call: a health answer that cannot read its workspace says so. An unknown
	// workspace is ErrNotFound.
	StoredDir(ctx context.Context, id ids.WorkspaceID) (string, error)
	OpenFault(ctx context.Context, f faultstate.Fault) (ids.FaultID, error)
	CloseFault(ctx context.Context, id ids.FaultID, at time.Time) error
	OpenFaults(ctx context.Context, scope faultstate.FaultScope) ([]faultstate.Fault, error)
}
