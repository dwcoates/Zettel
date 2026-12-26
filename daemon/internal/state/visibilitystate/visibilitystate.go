package visibilitystate

import (
	"fmt"

	"zettel/daemon/internal/ids"
)

// A workspace's VISIBILITY is whether it gets a number in the sidebar's Open
// section: an open workspace that no fold has rendered invisible as inactive
// (webapp/src/sidebar/AGENTS.md, "Visibility"). The selection holds its
// allocations without being visible, so Selected is the third value. It is THE ONE
// FACT every per-workspace allocation is gated on (owner-settled,
// 2026-11-21): the editor holds a perspective, a composer, a host stream and
// a page for exactly the workspaces that are not NotVisible, the daemon
// serves their web streams, reloads their pages in a deploy, and starts their
// sessions at boot (Runs). It is persisted here and kept current on every
// change of what it is derived from, by the one derivation (Visibilities),
// so no other layer works it out, and a boot or a deploy reads it before it
// allocates anything.
//
// It is NOT a keep-alive input: collapsing never touches a cache
// (KeptWarm, LetsCacheLapse).

// Visibility is a workspace's visibility.
type Visibility int

const (
	// NotVisible is a workspace the user cannot see: nothing is allocated
	// for it.
	NotVisible Visibility = iota
	// UnselectedVisible is a workspace the user can see and is not looking at.
	UnselectedVisible
	// Selected is the workspace the user is looking at, whatever the rules
	// would say of it otherwise.
	Selected
)

// String names the visibility as the store keeps it.
func (v Visibility) String() string {
	switch v {
	case NotVisible:
		return "not_visible"
	case UnselectedVisible:
		return "unselected_visible"
	case Selected:
		return "selected"
	default:
		return fmt.Sprintf("visibility(%d)", int(v))
	}
}

// Visible reports whether the user can see the workspace, selected or not.
func (v Visibility) Visible() bool { return v != NotVisible }

// VisibilityInput is what one workspace's visibility is derived from.
type VisibilityInput struct {
	// ID is the workspace.
	ID ids.WorkspaceID
	// Parent is the workspace it sits under in the Open section's tree, nil
	// for a top-level one.
	Parent *ids.WorkspaceID
	// Open reports whether the workspace is one of the Open section's rows:
	// never a hidden, closed or hidden merge workspace, nor a thread.
	Open bool
	// Covered reports whether a fold covers it: its root's nearest container's
	// (its subsection's when it sits in one, else its repository section's),
	// or any ancestor's children fold. A collapsed repository section never
	// covers the rows of a subsection that is not itself collapsed.
	Covered bool
	// Working reports whether a turn or detached work runs in it, or it asks
	// the user something.
	Working bool
	// Unviewed reports whether its last turn ended with a result the user has
	// not read: its name is still drawn full.
	Unviewed bool
	// MergeWaiting reports whether its own merge waits in a merge queue (roster
	// arm `merge_queued`): it is not visible, whatever else holds but the
	// selection (owner request, 2026-12-04).
	MergeWaiting bool
	// Evicted reports whether its merge stands off its queue, drawn with the
	// word "evicted" in the merge queue's space: a fold never hides it.
	Evicted bool
	// Starting reports whether its session is booting or not yet created: the
	// grey initializing mark (roster arm `init`) or the gap before it (`none`).
	Starting bool
	// TopPriority reports whether it has priority P0.5 or P1
	// (Workspace.TopPriority).
	TopPriority bool
	// AlwaysShown reports whether it is a standing lead or holds its
	// repository's queue bypass mode (Workspace.AlwaysShown).
	AlwaysShown bool
	// Selected reports whether it is the user's selection.
	Selected bool
	// UnfoldedLead reports whether it is the lead of an unfolded repository's
	// own space or of that repository's merge queue space: a lead takes no tab
	// (Open is false), yet its page stays loaded while its repository is
	// unfolded.
	UnfoldedLead bool
	// Lead reports whether it is a space's lead drawn as the space's header,
	// which takes no tab (Open is false).
	Lead bool
	// Attention reports whether a host notification it raised (a question or
	// a permission ask) still waits on the user: the roster's attention
	// marker.
	Attention bool
}

// VisibilityReason is WHY a workspace has its visibility: the one rule of
// the derivation (VisibilityReasons) that decided it. Every workspace has
// exactly one, so the workspaces counted by reason add up to the workspaces
// counted by visibility. Its String is the metrics' closed label vocabulary
// (zettel_workspaces_visible{reason}).
type VisibilityReason int

// The visibility reasons, in the PRECEDENCE the derivation applies when
// several of a workspace's inputs hold: the first that holds is its reason.
const (
	// ReasonNotOpen is a workspace that is no Open section row (backlogged,
	// closed, a hidden merge workspace, a thread) and not the selection: not
	// visible.
	ReasonNotOpen VisibilityReason = iota
	// ReasonMergeWaiting is an Open workspace whose own merge waits in a
	// merge queue, covered or not: not visible (owner request, 2026-12-04).
	ReasonMergeWaiting
	// ReasonCoveredEvicted is a covered Open workspace whose merge stands off
	// its queue (marked evicted in the merge queue's space): visible, so a
	// folded queue still shows it.
	ReasonCoveredEvicted
	// ReasonCovered is an Open workspace a fold covers with nothing that
	// keeps it visible: not visible.
	ReasonCovered
	// ReasonSelected is the user's selection, whatever else holds: Selected.
	ReasonSelected
	// ReasonUnfoldedLead is the lead of an unfolded repository's own space or
	// of its merge queue's space: visible whatever else holds, though it takes
	// no tab, so its webapp is always loaded.
	ReasonUnfoldedLead
	// ReasonUncovered is an Open workspace no fold covers.
	ReasonUncovered
	// ReasonCoveredWorking is a covered workspace a turn or detached work runs
	// in, or that asks the user something.
	ReasonCoveredWorking
	// ReasonCoveredUnviewed is a covered workspace whose last result is unread.
	ReasonCoveredUnviewed
	// ReasonCoveredStarting is a covered workspace whose session is booting
	// or not yet created.
	ReasonCoveredStarting
	// ReasonCoveredTopPriority is a covered workspace of priority P0.5 or P1.
	ReasonCoveredTopPriority
	// ReasonCoveredAlwaysShown is a covered standing lead or queue-bypass
	// holder, which a fold never hides (Workspace.AlwaysShown).
	ReasonCoveredAlwaysShown
	// ReasonLeadAwaitsUser is a lead that takes no tab whose last result is
	// unread or whose ask waits on the user: visible, though no rule above
	// makes it so, because its desktop banner may be clicked any moment and
	// a click must find its page already loaded. Its header draws no number
	// either way, so only the allocations change.
	ReasonLeadAwaitsUser
	// ReasonParentOfVisible is a covered workspace none of whose own inputs
	// keeps it visible, visible only because a workspace under it is (the
	// selection included): the unbroken chain of rows above every visible one.
	ReasonParentOfVisible
)

// VisibilityReasonsAll is every reason, in precedence order, for a caller
// that states a value for each (a gauge set to 0 for a reason none holds).
var VisibilityReasonsAll = []VisibilityReason{
	ReasonNotOpen, ReasonMergeWaiting, ReasonCoveredEvicted, ReasonCovered, ReasonSelected, ReasonUnfoldedLead, ReasonUncovered, ReasonCoveredWorking,
	ReasonCoveredUnviewed, ReasonCoveredStarting, ReasonCoveredTopPriority, ReasonCoveredAlwaysShown, ReasonLeadAwaitsUser, ReasonParentOfVisible,
}

// String names the reason as the metrics label it.
func (r VisibilityReason) String() string {
	switch r {
	case ReasonNotOpen:
		return "not_open"
	case ReasonMergeWaiting:
		return "merge_waiting"
	case ReasonCoveredEvicted:
		return "covered_evicted"
	case ReasonCovered:
		return "covered"
	case ReasonSelected:
		return "selected"
	case ReasonUnfoldedLead:
		return "unfolded_lead"
	case ReasonUncovered:
		return "uncovered"
	case ReasonCoveredWorking:
		return "covered_working"
	case ReasonCoveredUnviewed:
		return "covered_unviewed"
	case ReasonCoveredStarting:
		return "covered_starting"
	case ReasonCoveredTopPriority:
		return "covered_top_priority"
	case ReasonCoveredAlwaysShown:
		return "covered_always_shown"
	case ReasonLeadAwaitsUser:
		return "lead_awaits_user"
	case ReasonParentOfVisible:
		return "parent_of_visible"
	default:
		return fmt.Sprintf("visibility_reason(%d)", int(r))
	}
}

// Visibility answers the visibility the reason decides.
func (r VisibilityReason) Visibility() Visibility {
	switch r {
	case ReasonNotOpen, ReasonMergeWaiting, ReasonCovered:
		return NotVisible
	case ReasonSelected:
		return Selected
	case ReasonUnfoldedLead, ReasonUncovered, ReasonCoveredWorking, ReasonCoveredUnviewed, ReasonCoveredStarting,
		ReasonCoveredTopPriority, ReasonCoveredAlwaysShown, ReasonCoveredEvicted, ReasonLeadAwaitsUser, ReasonParentOfVisible:
		return UnselectedVisible
	default:
		panic(fmt.Sprintf("wsm: visibility reason %d decides no visibility", int(r)))
	}
}

// ownReason answers the reason IN's own inputs give it, before any chain or
// selection: the first of the precedence that holds.
func ownReason(in VisibilityInput) VisibilityReason {
	switch {
	case in.UnfoldedLead:
		return ReasonUnfoldedLead
	case in.Lead && (in.Unviewed || in.Attention):
		return ReasonLeadAwaitsUser
	case !in.Open:
		return ReasonNotOpen
	case in.Evicted && in.Covered:
		return ReasonCoveredEvicted
	case in.MergeWaiting:
		return ReasonMergeWaiting
	case !in.Covered:
		return ReasonUncovered
	case in.Working:
		return ReasonCoveredWorking
	case in.Unviewed:
		return ReasonCoveredUnviewed
	case in.Starting:
		return ReasonCoveredStarting
	case in.TopPriority:
		return ReasonCoveredTopPriority
	case in.AlwaysShown:
		return ReasonCoveredAlwaysShown
	default:
		return ReasonCovered
	}
}

// Visibilities derives every workspace's visibility from INPUTS, THE ONE
// DERIVATION (owner-settled, 2026-11-21):
//
//   - only an Open workspace can be visible;
//   - one whose own merge waits in a merge queue (MergeWaiting) is not
//     visible, covered or not, unless it is the selection;
//   - one a fold covers whose merge stands off its queue (Evicted) is visible,
//     even if its own merge would otherwise wait;
//   - an Open workspace no fold covers is visible (every top-level workspace
//     of an unfolded subsection, or of an unfolded section when it sits in no
//     subsection, and every child of an uncovered, unfolded parent);
//   - one a fold covers, at any depth, is visible when it is Working,
//     Unviewed or Starting, and an Open workspace of priority P0.5 or P1
//     (TopPriority), a standing lead or a queue-bypass holder
//     (AlwaysShown) is always visible, whatever covers it;
//   - the lead of an unfolded repository's space or of its merge queue's space
//     (UnfoldedLead) is visible though it takes no tab;
//   - any other lead that takes no tab (Lead) is visible while its last
//     result is unread (Unviewed) or its ask waits on the user (Attention),
//     so the click on its desktop banner finds its page loaded;
//   - the parent of a visible workspace is visible, recursively, so every
//     visible workspace has an unbroken chain of rows above it;
//   - the selection is Selected, whatever the rules above say.
//
// Every input's workspace answers; a parent the inputs do not carry ends the
// chain there. It is the visibility of each workspace's reason
// (VisibilityReasons), so the two can never disagree.
func Visibilities(inputs []VisibilityInput) map[ids.WorkspaceID]Visibility {
	reasons := VisibilityReasons(inputs)
	out := make(map[ids.WorkspaceID]Visibility, len(reasons))
	for id, r := range reasons {
		out[id] = r.Visibility()
	}
	return out
}

// VisibilityReasons derives every workspace's visibility reason from INPUTS
// by the rules Visibilities states. A workspace whose own inputs keep it
// visible has that reason (ownReason's precedence); a covered one visible
// only through the chain above a visible workspace is ReasonParentOfVisible;
// the selection is ReasonSelected.
func VisibilityReasons(inputs []VisibilityInput) map[ids.WorkspaceID]VisibilityReason {
	byID := make(map[ids.WorkspaceID]VisibilityInput, len(inputs))
	out := make(map[ids.WorkspaceID]VisibilityReason, len(inputs))
	for _, in := range inputs {
		byID[in.ID] = in
		out[in.ID] = ownReason(in)
	}
	// mark makes every Open workspace from PARENT up the chain visible: one
	// covered with no reason of its own is visible as a parent. The chain
	// ends at a workspace that is not Open, or not carried, or already
	// visible (whose own chain was marked when it was).
	mark := func(parent *ids.WorkspaceID) {
		for parent != nil {
			id := *parent
			in, ok := byID[id]
			if !ok || !in.Open || out[id].Visibility().Visible() {
				return
			}
			out[id] = ReasonParentOfVisible
			parent = in.Parent
		}
	}
	for _, in := range inputs {
		if out[in.ID].Visibility().Visible() {
			mark(in.Parent)
		}
	}
	for _, in := range inputs {
		if !in.Selected {
			continue
		}
		// THE SELECTION'S PARENTS ARE VISIBLE TOO: the selection is a kind
		// of visible, so the chain above it is unbroken.
		mark(in.Parent)
		out[in.ID] = ReasonSelected
	}
	return out
}
