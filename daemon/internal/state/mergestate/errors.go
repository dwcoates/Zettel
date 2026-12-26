package mergestate

import (
	"errors"
	"fmt"

	"zettel/daemon/internal/ids"
)

// ErrMergeLeaseGone refuses a merge hold recorded after the merge it waits on
// released its lease: the merge has already decided whether its requester
// closes, so the prompt must take the path a workspace with no merge takes.
var ErrMergeLeaseGone = errors.New("wsm: no merge lease stands to hold the prompt")

// String names a merge queue state, for logs and refusals.
func (s MergeQueueState) String() string {
	switch s {
	case MergeQueued:
		return "queued"
	case MergeAdmitted:
		return "admitted"
	case MergeRequested:
		return "requested"
	case MergeRemediating:
		return "remediating"
	default:
		return fmt.Sprintf("merge_queue_state(%d)", int(s))
	}
}

// Valid reports whether the merge queue state is one of the declared arms.
func (s MergeQueueState) Valid() bool { return s >= MergeQueued && s <= MergeRemediating }

// String names a merge source kind, for logs and refusals.
func (k MergeSourceKind) String() string {
	switch k {
	case MergeSourceOwnBranch:
		return "own_branch"
	case MergeSourceWorkspace:
		return "workspace"
	case MergeSourceBranch:
		return "branch"
	default:
		return fmt.Sprintf("merge_source(%d)", int(k))
	}
}

// valid reports whether the source kind is one of the declared arms.
func (k MergeSourceKind) valid() bool {
	return k >= MergeSourceOwnBranch && k <= MergeSourceBranch
}

// IsOneShot reports whether the source is a ONE-SHOT merge's: the requester's
// own branch, merged in place, closing the requester once it lands.
func (m MergeSource) IsOneShot() bool {
	return m.Kind == MergeSourceOwnBranch && !m.KeepOpen
}

// ParksWhileQueued reports whether the source's wait in line parks the
// requester's session: the requester's own branch. Every other source runs
// off the requester's session. The park (merge parkQueued) and its hand-back
// (merge returnSession) both read it.
func (m MergeSource) ParksWhileQueued() bool {
	return m.Kind == MergeSourceOwnBranch
}

// Validate refuses a source whose fields contradict its arm: each arm carries
// exactly its own field, so a stored row cannot name a merge nobody asked for.
func (m MergeSource) Validate() error {
	if !m.Kind.valid() {
		return fmt.Errorf("unknown merge source kind %d", int(m.Kind))
	}
	// A MERGE IS PLACED ONE WAY: at the front, or behind a named merge.
	if m.Front && m.Behind != "" {
		return fmt.Errorf("a merge is placed at the front or behind %s, not both", m.Behind)
	}
	if m.BehindName != "" && m.Behind == "" {
		return fmt.Errorf("a merge names the merge %q it is placed behind, but no such merge", m.BehindName)
	}
	if m.KeepOpen && !m.Kind.ClosesRequester() {
		return fmt.Errorf("a %s source cannot keep the requester open", m.Kind)
	}
	if (m.Workspace != "") != (m.Kind == MergeSourceWorkspace) {
		return fmt.Errorf("a %s source names workspace %q", m.Kind, m.Workspace)
	}
	// A VERSION INCREMENT moves a declared part and carries its changelog
	// line.
	if v := m.Version; v != nil {
		if err := v.Validate(); err != nil {
			return err
		}
	}
	// A WORKSPACE'S BRANCH IS RECORDED WITH THE REQUEST (the branch checked out
	// in its worktree), so every arm may name one, and the branch arm must.
	if m.Kind == MergeSourceBranch && m.Branch == "" {
		return fmt.Errorf("a %s source names no branch", m.Kind)
	}
	return nil
}

// MergeQueuedError refuses a duplicate enqueue, carrying the place the
// workspace already holds so the caller reports it rather than queueing twice.
type MergeQueuedError struct {
	// Repo is the queue the workspace is already in.
	Repo RepoKey
	// Workspace is the workspace already queued.
	Workspace ids.WorkspaceID
	// Position is the place it already holds.
	Position int
	// State is where that entry stands.
	State MergeQueueState
}

// Error implements error.
func (e *MergeQueuedError) Error() string {
	return fmt.Sprintf("wsm: workspace %s is already %s in repo %q merge queue at position %d", e.Workspace, e.State, e.Repo, e.Position)
}

// MergeOffQueueError refuses a merge request from a workspace whose merge
// stands off its queue: a request ends only by landing or by an explicit
// discard, so that request is requeued as itself (RequeueOffQueueMerge) or
// discarded (DiscardOffQueueMerge) first, never asked for a second time.
type MergeOffQueueError struct {
	// Workspace is the workspace whose request stands off its queue.
	Workspace ids.WorkspaceID
	// Cause is why it left its queue (OffQueueMerge.Cause).
	Cause string
}

// Error implements error.
func (e *MergeOffQueueError) Error() string {
	return fmt.Sprintf("wsm: workspace %s's merge left its queue (%s) and its request stands; requeue or discard it rather than asking again", e.Workspace, e.Cause)
}

// ErrMergeNotWaiting refuses a move of a merge that stands in its queue but is
// not WAITING: the merge running holds the repository's slot, and a merge
// only requested or stepped aside for a repair is in nobody's line, so none
// of them has a waiting place to move to (PlaceMerge).
var ErrMergeNotWaiting = errors.New("wsm: the merge is not waiting in line")

// ErrAnchorNotInLine refuses a move behind a merge that does not stand in
// line on the moved merge's queue, waiting or running (PlaceMerge). Nothing
// is moved.
var ErrAnchorNotInLine = errors.New("wsm: the merge to go behind does not stand in line on this queue")

// MergePlaceOutOfRangeError refuses a move to a numbered place past the last
// place of the waiting line (PlaceMerge), carrying the line's length so the
// refusal can name the last place. Nothing is moved.
type MergePlaceOutOfRangeError struct {
	// Index is the 0-based place asked for.
	Index int
	// Waiting is how many merges wait, the moved merge included.
	Waiting int
}

// Error implements error.
func (e *MergePlaceOutOfRangeError) Error() string {
	return fmt.Sprintf("wsm: waiting place %d is past the last of the %d merges waiting", e.Index, e.Waiting)
}

// ErrMergeAheadReturned refuses to take a merge off its queue for its merge
// ahead not landing (MergeLeftAheadDidNotLand) when its entry records no such
// departure: the merge ahead was requeued, and the entry waits on it again.
var ErrMergeAheadReturned = errors.New("wsm: the merge ahead stands in the queue again")
