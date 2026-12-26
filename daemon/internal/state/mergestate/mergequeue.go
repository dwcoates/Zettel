package mergestate

import (
	"zettel/daemon/internal/ids"
)

// MergeReturn is where ReturnRemediatedMerge put a merge back in line.
type MergeReturn struct {
	// Position is the merge's one-based place among the entries in line.
	Position int
	// Behind is the merge directly ahead of it in line, empty when it heads.
	Behind ids.WorkspaceID
	// Lease is the merge lease the return dropped, empty when it held none.
	Lease ids.LeaseID
}

// MergeStepFixes is the step a merge's progress record names while it fixes
// its tests and once it is back in line from doing so. It is THE ONE
// SPELLING: the merge package's TabFixes is this constant, so the record the
// merge package writes and the store's read of it (takeFirstWaitingPlace)
// cannot drift apart. The layout-126 step reads the same spelling, as
// shipped.
const MergeStepFixes = "fixes"

// Skipped reports that the entry waits at its place and is passed over: its
// workspace stands at its cold gate, or is disabled. A merge being worked on
// when its workspace is disabled is no waiting one: it is put back first.
func (e MergeQueueEntry) Skipped() bool {
	return e.ColdGated || (e.Disabled && e.State == MergeQueued)
}
