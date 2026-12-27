package mergestate

// QueueContextOptimization is what one repository's merge queue does to the
// context of a workspace entering it (src/daemon/internal/merge's
// enqueuecompaction.go). Each half is on unless the repository turned it off
// (owner ruling, 2026-12-23).
type QueueContextOptimization struct {
	// Compaction is the compaction of the entering workspace's conversation.
	Compaction bool
	// ModelSwitch is the switch of its session to the queue's own model.
	ModelSwitch bool
}
