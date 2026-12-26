package mergestate

import (
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/sessionstate"
)

// OrphanedMergeState is what one sweep of the merge state no queue entry
// names removed.
type OrphanedMergeState struct {
	// ProgressRecords is how many progress records were dropped.
	ProgressRecords int
	// ClosedRounds are the live ledger rounds settled as abandoned, each as
	// it stood before the sweep settled it.
	ClosedRounds []AbandonedRound
	// ReleasedLeases are the merge leases released, each as it stood.
	ReleasedLeases []sessionstate.Lease
}

// AbandonedRound is one live ledger round the sweep settled as abandoned.
type AbandonedRound struct {
	// Lease is the ledger the round belongs to.
	Lease ids.LeaseID
	// Workspace is the workspace whose merge ran under that ledger.
	Workspace ids.WorkspaceID
	// Round and Kind name the round within its ledger.
	Round int
	Kind  string
	// HeldSince is when the merge was suspended at the round, nil when it
	// was not held. The sweep clears the hold as it settles the round: a
	// settled round is never held (HoldMergeRound).
	HeldSince *time.Time
}
