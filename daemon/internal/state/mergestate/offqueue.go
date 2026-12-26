package mergestate

import (
	"time"

	"zettel/daemon/internal/ids"
)

// MergeLeftAdopted is the cause an adopted record carried: a merge workspace
// found open with no request standing, its request's values lost. Only
// layout 129's adoption step (adoptOffQueueMergesDML) writes it, and layout
// 222 drops every such record (retiredAsyncMergesDDL).
const MergeLeftAdopted = "adopted"

// OffQueueMerge is one merge's request standing off its queue.
type OffQueueMerge struct {
	// Workspace is the merge's workspace, landing its own branch.
	Workspace ids.WorkspaceID
	// Cause is why it left its queue (merge.AbandonCause and the queue's
	// other causes).
	Cause string
	// LeftAt is when it left.
	LeftAt time.Time
	// RequestedAt is when the request was first put on its queue.
	RequestedAt time.Time
	// Source is the request, with no placement: Front and Behind are unset.
	Source MergeSource
}

// RequeuePlacement is where a requeued merge joins its queue: at the back
// (the zero value), at the front, or behind a merge in line (Behind, the
// merge's workspace, and BehindName, the name it was asked behind by).
type RequeuePlacement struct {
	Front      bool
	Behind     ids.WorkspaceID
	BehindName string
}

// NamedMerges are the merges one name names, by their workspaces.
type NamedMerges struct {
	// OffQueue are the workspaces of that name whose request stands off its
	// queue.
	OffQueue []ids.WorkspaceID
	// Queued are those with a queue row, whatever its state.
	Queued []ids.WorkspaceID
}
