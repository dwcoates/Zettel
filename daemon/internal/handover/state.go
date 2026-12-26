package handover

import (
	"context"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/sessionstate"
)

// IntakeStore is the hold on a workspace's intake, taken and let go. The state
// client is one (internal/wsm, whose DB says what each method promises).
type IntakeStore interface {
	AcquireLease(ctx context.Context, id ids.WorkspaceID, holder sessionstate.LeaseHolder, policy sessionstate.LeasePolicy) (sessionstate.Lease, error)
	ReleaseLease(ctx context.Context, leaseID ids.LeaseID) error
	Lease(ctx context.Context, id ids.WorkspaceID) (sessionstate.Lease, bool, error)
}
