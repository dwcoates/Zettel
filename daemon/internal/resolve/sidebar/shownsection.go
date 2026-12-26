package sidebar

import (
	"fmt"

	"zettel/daemon/internal/state/viewstate"
	frontendv1 "zettel/proto/frontend/v1"
	"zettel/protohelpers/rosterwalk"

	"zettel/daemon/internal/ids"
)

// THE ONE SECTION HEADING (docs/design/protobuf-design/2026-12-05-section-heading-menu.md;
// A6, A14, B25 of docs/archive/PLAN-sidebar-spaces-and-leads.md): Open, Recently
// Merged and Backlog are mutually exclusive, the heading's menu picks the one
// shown (viewstate.SidebarView.Shown), and the number keys number that section's
// rows: Open's tabs, or the backlog's rows (backlogKeyNumbers), or the merged
// rows in the section's canonical order (mergedKeyNumbers).

// MergedKeyTargets is how many merged workspaces the Recently Merged section
// names as number keys' targets: `M-1` to `M-9`.
const MergedKeyTargets = 9

// sectionMenuLabels are the menu's options in drawn order, each with its
// label. Every ShownSection is one.
var sectionMenuLabels = []struct {
	section viewstate.ShownSection
	label   string
}{
	{viewstate.ShowsOpen, OpenSectionLabel},
	{viewstate.ShowsRecentlyMerged, MergedSectionLabel},
	{viewstate.ShowsBacklog, BacklogSectionLabel},
}

// sectionMenu states the heading's menu with SHOWN checked.
func sectionMenu(shown viewstate.ShownSection) *frontendv1.RosterSectionMenu {
	out := &frontendv1.RosterSectionMenu{Shown: shownSectionArm(shown)}
	for _, option := range sectionMenuLabels {
		drawn := &frontendv1.RosterSectionMenuOption{
			Label:   &frontendv1.RosterSectionMenuOptionLabel{Text: option.label},
			Section: shownSectionArm(option.section),
		}
		if option.section == shown {
			drawn.Shown = &frontendv1.RosterSectionMenuOptionShown{}
		}
		out.Options = append(out.Options, drawn)
	}
	return out
}

// shownSectionArm is SECTION on the wire. A section with no arm is a
// ShownSection value no store reads back (wsm's shownSectionOf), and panics.
func shownSectionArm(section viewstate.ShownSection) *frontendv1.RosterShownSection {
	switch section {
	case viewstate.ShowsOpen:
		return &frontendv1.RosterShownSection{Section: &frontendv1.RosterShownSection_Open{Open: &frontendv1.RosterShownSectionOpen{}}}
	case viewstate.ShowsRecentlyMerged:
		return &frontendv1.RosterShownSection{Section: &frontendv1.RosterShownSection_RecentlyMerged{RecentlyMerged: &frontendv1.RosterShownSectionRecentlyMerged{}}}
	case viewstate.ShowsBacklog:
		return &frontendv1.RosterShownSection{Section: &frontendv1.RosterShownSection_Backlog{Backlog: &frontendv1.RosterShownSectionBacklog{}}}
	}
	panic(fmt.Sprintf("sidebar: shown section %d has no arm", int(section)))
}

// unnumberOpen draws every numbered row of SPACES unnumbered: another
// section than Open is shown, so its rows take the keys and the tab bar
// keeps every tab (B24).
func unnumberOpen(spaces []*frontendv1.RosterOpenRow) {
	for _, row := range rosterwalk.FlattenOpen(spaces) {
		if row.GetTab().GetNumbered() != nil {
			row.Tab = unnumbered()
		}
	}
}

// numberBacklog numbers ROWS from 1 in the backlog's order while the Backlog
// is shown.
func numberBacklog(rows []*frontendv1.RosterBacklogRow) {
	for i, row := range rows {
		row.KeyNumber = &frontendv1.RosterBacklogRowKeyNumber{Number: uint32(i + 1)}
	}
}

// mergedKeysShown reports whether the merged rows carry their number keys:
// Recently Merged is the section shown.
func (r *resolver) mergedKeysShown() bool {
	return r.state.follow.shown == viewstate.ShowsRecentlyMerged
}

// mergedKeyNumbers answers each merged workspace's number key while Recently
// Merged is shown, nil otherwise: its place in the section's CANONICAL ORDER,
// newest merge first over every repository the registry carries, whatever
// order or filter a page draws it under. It is the one numbering of merged
// rows, for the pages and the section's targets.
func (r *resolver) mergedKeyNumbers() map[ids.WorkspaceID]*frontendv1.RosterMergedRowKeyNumber {
	if !r.mergedKeysShown() {
		return nil
	}
	out := map[ids.WorkspaceID]*frontendv1.RosterMergedRowKeyNumber{}
	number := uint32(0)
	for _, ws := range r.state.index.mergedNewest {
		if _, ok := r.repositoryOf(ws); !ok {
			continue
		}
		number++
		out[ws.ID] = &frontendv1.RosterMergedRowKeyNumber{Number: number}
	}
	return out
}

// mergedKeyTargets answers the merged workspaces numbered 1 to
// MergedKeyTargets, in number order, for the editor's number keys: empty
// while another section is shown.
func (r *resolver) mergedKeyTargets() []*frontendv1.RosterMergedKeyTarget {
	numbers := r.mergedKeyNumbers()
	if len(numbers) == 0 {
		return nil
	}
	var out []*frontendv1.RosterMergedKeyTarget
	for _, ws := range r.state.index.mergedNewest {
		n, ok := numbers[ws.ID]
		if !ok || n.GetNumber() > MergedKeyTargets {
			continue
		}
		out = append(out, &frontendv1.RosterMergedKeyTarget{Number: n.GetNumber(), Workspace: ws.Ref()})
	}
	return out
}
