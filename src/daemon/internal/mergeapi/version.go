package mergeapi

// This file is a deploy's VERSION INCREMENT
// (zettel.v1.MergeWorkspaceVersionIncrement): the check that a request
// carries its changelog line exactly where it must, and the annotated version
// tag the landing creates (docs/design/protobuf-design/merge-version-increment.md).
// The landing decides which part moves (semver.PartFor).
//
// THE VERSION IS COMPUTED WHEN THE MERGE LANDS, from the highest version tag
// reachable from the tip it lands on, so merges reordered in the queue still
// produce consecutive versions. The tag is created in the committing step
// itself, right after the target moves: a restart that finds the target
// carrying the recorded merge commit re-enters that step's landed path
// (resumeCommit), which creates the tag if it is still missing. When another
// landing stands on the merge commit by then, the version counts from the
// target's tip: it is higher than the tag above it, and never one already taken.

// The version refusals' arms (zettel.v1.FinishWorkspaceError).
const (
	// ArmVersionIncrementRequired is an agent's deploy onto a versioned
	// repository's main branch that gives no changelog line.
	ArmVersionIncrementRequired = "version_increment_required"
	// ArmVersionIncrementUnexpected is a line or major on a deploy that may not
	// carry one. Its `reason` field names why.
	ArmVersionIncrementUnexpected = "version_increment_unexpected"
)
