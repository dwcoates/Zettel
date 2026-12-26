package mergestate

import (
	"time"

	"zettel/daemon/internal/ids"
)

// MergeProgress is one admitted merge's durable progress record.
type MergeProgress struct {
	// Workspace is the requester the merge runs in.
	Workspace ids.WorkspaceID
	// Lease is the merge's occupancy lease: its ledger and bubble identity.
	Lease ids.LeaseID
	// UpdatedAt is when the record was last written.
	UpdatedAt time.Time
	// Document is the orchestrator's record of where the merge stands. The
	// store keeps it whole and never interprets it.
	Document []byte
}
