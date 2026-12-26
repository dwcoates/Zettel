package viewstate

import (
	"fmt"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// ShownSection is which of Open, Recently Merged and Backlog the section
// heading shows (frontend.v1.RosterShownSection). The zero value is Open.
type ShownSection int

const (
	// ShowsOpen shows the Open section, the space tree.
	ShowsOpen ShownSection = iota
	// ShowsRecentlyMerged shows the Recently Merged section.
	ShowsRecentlyMerged
	// ShowsBacklog shows the Backlog.
	ShowsBacklog
)

// Column is the section as sidebar_view.shown_section stores it.
func (s ShownSection) Column() string {
	switch s {
	case ShowsOpen:
		return "open"
	case ShowsRecentlyMerged:
		return "recently_merged"
	case ShowsBacklog:
		return "backlog"
	}
	panic(fmt.Sprintf("wsm: unknown shown section %d", int(s)))
}

// String names the section for a record.
func (s ShownSection) String() string { return s.Column() }

// SidebarView is the sidebar's durable view state that belongs to no row.
type SidebarView struct {
	// MergedFolded is whether the Recently Merged section is collapsed.
	MergedFolded bool
	// BacklogFolded is whether the backlog is collapsed.
	BacklogFolded bool
	// OpenFolded is whether the open-workspaces section is collapsed.
	OpenFolded bool
	// MergedHeight is the Recently Merged section's height.
	MergedHeight SectionHeight
	// BacklogHeight is the backlog's height.
	BacklogHeight SectionHeight
	// Shown is which of Open, Recently Merged and Backlog the section heading
	// was last picked to show. The roster draws the section the resolver
	// settled, which follows the selection (resolve/sidebar/followshown.go).
	Shown ShownSection
	// KeysNarrowedTo is the lead of the space the number keys were last
	// narrowed to by a select, nil for none. The roster narrows by it only
	// while the selection sits in that space and the space is unfolded with
	// members.
	KeysNarrowedTo *ids.WorkspaceID
}

// SectionHeight is a band section's height: FITTED by the page (the zero
// value), or SIZED to a number of lines by a drag of the rules beside it. The
// fields are unexported so a line count without the sized mark, or the mark
// without its count, cannot be built.
type SectionHeight struct {
	sized bool
	lines uint32
}

// FittedHeight is the height of a section the page fits by its share of the
// rail.
func FittedHeight() SectionHeight { return SectionHeight{} }

// SizedHeight is the height of a section sized to show LINES lines.
func SizedHeight(lines uint32) SectionHeight { return SectionHeight{sized: true, lines: lines} }

// Lines is the sized height's line count, and false for a fitted height.
func (h SectionHeight) Lines() (uint32, bool) { return h.lines, h.sized }

// BandSection names a band section a height is recorded for.
type BandSection string

// The band sections, each named by its sidebar_view column.
const (
	BandMerged  BandSection = "merged_lines"
	BandBacklog BandSection = "backlog_section_lines"
)

// SectionHeightChange is one band section's new height.
type SectionHeightChange struct {
	Section BandSection
	Height  SectionHeight
}

// Column is the sidebar_view column SECTION's height lives in. A section no
// constant names is a caller's bug.
func (b BandSection) Column() string {
	switch b {
	case BandMerged, BandBacklog:
		return string(b)
	}
	panic(fmt.Sprintf("wsm: %q names no band section", string(b)))
}

// DefaultSidebarView is the view nobody has changed: the recently-merged band
// EXPANDED, so a just-merged workspace is in sight until the user folds the
// band away (owner ruling 2026-10-08).
var DefaultSidebarView = SidebarView{MergedFolded: false}

// SectionHeightFields is the record context every height write carries: each
// section's column naming its lines, or "fitted".
func SectionHeightFields(changes []SectionHeightChange) dlog.Context {
	fields := dlog.Context{}
	for _, c := range changes {
		if lines, sized := c.Height.Lines(); sized {
			fields[c.Section.Column()] = lines
		} else {
			fields[c.Section.Column()] = "fitted"
		}
	}
	return fields
}
