package sidebarapi

import (
	"strconv"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/state/workspacestate"
)

// Registry is the WSM-derived half of the roster: everything the durable
// records say. The resolver re-renders on any WSM change.
type Registry struct {
	// Workspaces are every registered workspace.
	Workspaces []workspacestate.Workspace
	// Repositories are every repository, for the repo grouping.
	Repositories []workspacestate.Repository
	// Subsections are every repository's subsections, for the repo grouping
	// and the tab bar's order (arrangement.go). Read in one snapshot with
	// Workspaces and Repositories (wsm.ReadArrangement).
	Subsections []workspacestate.Subsection
	// RepositoryBlocks are every parent's arranged order of its
	// other-repository blocks (wsm's repositoryblocks.go), read in the same
	// snapshot.
	RepositoryBlocks []viewstate.RepositoryBlock
	// QueueMediators are the mediators every merge queue's batches still hold
	// (viewstate.Arrangement.QueueMediators), read in the same snapshot, for a
	// reader that holds no queue (Tabs). The roster reads its own off the
	// queues it is told.
	QueueMediators []ids.WorkspaceID
	// Tasks are every task, for the task grouping.
	Tasks []workspacestate.Task
	// Sessions are the durable session records, one per workspace that has
	// ever had a session. They answer two things no live frame can: that a
	// workspace has NEVER had a session (the `none` arm, which is an assertion
	// rather than the absence of one), and that a session was KILLED, which
	// recedes the row exactly as a close or a merge does.
	Sessions []sessionstate.Session
	// Current is the selected workspace, nil when none is.
	Current *ids.WorkspaceID
	// View is the sidebar's durable view state that belongs to no row: the
	// recently-merged band's fold and the grouping every page shows
	// (viewstate.DefaultSidebarView when nobody has changed it). Its grouping is
	// always one of the two; SetRegistry refuses anything else.
	View viewstate.SidebarView
	// Revision is the stored registry's revision this was read at
	// (viewstate.Arrangement.Revision): it holds every write up to it. It draws
	// nothing; the workspace verbs order their installs by it.
	Revision int64
}

// SelectStamp is what the roster states about the select that made a
// workspace current (frontend.v1.RosterCurrentWorkspace.selection_id and
// .switch_started_at_ms). The zero stamp states nothing.
type SelectStamp struct {
	// ID is the select's own id, minted per select.
	ID string
	// SwitchStartedAt is when the user's switch began, nil when the select
	// carried no instant.
	SwitchStartedAt *time.Time
}

// Mark is a workspace's published status MARK: everything its row's status
// mark is drawn from (frontend.v1.RosterRow.status, .one_shot, .merge_turn,
// .merge_paused), with the arm's canonical color name (render-colors.json's
// `roster_status`).
type Mark struct {
	Arm, Tone                       string
	OneShot, MergeTurn, MergePaused bool
}

// VendorStart is where a workspace's vendor-start run stands, as the roster
// reads it.
type VendorStart int

const (
	// VendorStartNone is no vendor-start failure standing.
	VendorStartNone VendorStart = iota
	// VendorStartRetrying is a run of retryable failures being retried.
	VendorStartRetrying
	// VendorStartStopped is a rejection, or a run whose window ran out:
	// nothing retries until a restart.
	VendorStartStopped
)

// String names the state for a record.
func (v VendorStart) String() string {
	switch v {
	case VendorStartNone:
		return "none"
	case VendorStartRetrying:
		return "retrying"
	case VendorStartStopped:
		return "stopped"
	default:
		return "vendor_start(" + strconv.Itoa(int(v)) + ")"
	}
}
