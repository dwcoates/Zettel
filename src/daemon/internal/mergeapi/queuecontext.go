package mergeapi

// ContextOptimizationChange is one change to what a repository's queue does to
// the context of a workspace entering it (enqueuecompaction.go). A nil half
// is left as it stands.
type ContextOptimizationChange struct {
	Compaction, ModelSwitch *bool
}
