package workspacestate

import (
	"zettel/daemon/internal/ids"
	workspacev1 "zettel/proto/workspace/v1"
)

// WorkspaceHead is the part of a workspace's row a request is resolved by:
// its own columns, read by primary key, with none of the facts a full
// Workspace derives from other tables (its turns, its merge queue, its
// creation job).
//
// A REQUEST'S RESOLUTION READS THE HEAD, NEVER THE WHOLE ROW. The whole row
// derives a dozen facts by subquery, most of them over the workspace's every
// turn; on the 2026-11-23 19:29 handover the server read it twice per
// request, 371-512 times a second for the webapp's ClientLog burst, and those
// reads held the state database's one connection 400-800ms of every second
// while every other operation of the daemon queued behind them. A handler
// that needs a derived fact reads the whole row itself.
type WorkspaceHead struct {
	ID ids.WorkspaceID
	// Kind is what the workspace is (Workspace.Kind).
	Kind WorkspaceKind
	// Repo is the repository the worktree belongs to.
	Repo ids.RepoID
	// Dir is the normalized worktree directory.
	Dir string
	// Name is the workspace's display name.
	Name string
	// Closed reports a closed workspace.
	Closed bool
	// Merged reports that the workspace's merge landed: its merged_at is
	// recorded (Workspace.MergedAt). The instant itself is left to the full
	// row, so a head stays comparable.
	Merged bool
	// Life is the workspace's life (Workspace.Life): which life a Watcher
	// subscription taken for it belongs to.
	Life uint64
	// Leads is the kind of space the workspace leads (Workspace.Leads).
	Leads SpaceKind
}

// Head is the workspace's head: the columns WorkspaceHead reads, as this
// full row holds them.
func (ws Workspace) Head() WorkspaceHead {
	return WorkspaceHead{ID: ws.ID, Kind: ws.Kind, Repo: ws.Repo, Dir: ws.Dir, Name: ws.Name, Closed: ws.Finished, Merged: ws.MergedAt != nil, Life: ws.Life, Leads: ws.Leads}
}

// MergeSettled reports whether the workspace's merge has settled
// (Workspace.MergeSettled): it is closed and its merge landed. It is the ONE
// spelling, which the full row's answer is read through.
func (h WorkspaceHead) MergeSettled() bool { return h.Closed && h.Merged }

// InMergedBand reports whether the workspace is in the sidebar's merged set
// (Workspace.InMergedBand): its merge has settled and it is no chat thread.
// It is the ONE spelling, which the full row's answer is read through.
func (h WorkspaceHead) InMergedBand() bool { return !h.IsThread() && h.MergeSettled() }

// IsThread reports a learn chat thread (Workspace.IsThread).
func (h WorkspaceHead) IsThread() bool { return h.Kind == WorkspaceKindThread }

// Ref is the workspace as a WorkspaceRef names it (Workspace.Ref).
func (h WorkspaceHead) Ref() *workspacev1.WorkspaceRef {
	return FamilyRef{ID: h.ID, Dir: h.Dir, Name: h.Name}.Ref()
}

// MergeQueueSpaceName is the name a repository's merge queue space is
// addressed by.
const MergeQueueSpaceName = "merge queue"
