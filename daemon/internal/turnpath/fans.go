package turnpath

import (
	"zettel/daemon/internal/children"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/latebound"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/resolve/topbar"
	"zettel/daemon/internal/state/workspacestate"
)

// childrenForwarder carries the roster's registries and arm moves, and the
// summary keeper's summaries, to the children tracker, which draws into the
// feed resolver built after the roster. The roster renders nothing before a
// registry, and the first registry is installed at the boot's bring-up, after
// the graph that binds the tracker, so a fact reaching it unbound is a defect
// in the graph's order, and panics.
type childrenForwarder struct {
	latebound.Ref[*children.Tracker]
}

func (f *childrenForwarder) tracker() *children.Tracker {
	target, ok := f.Load()
	if !ok {
		panic("zettel: a child's fact arrived before the children tracker existed")
	}
	return target
}

// SetRegistry reaches the tracker (sidebar.RegistrySink).
func (f *childrenForwarder) SetRegistry(reg sidebar.Registry) { f.tracker().SetRegistry(reg) }

// SetMark reaches the tracker (sidebar.MarkSink).
func (f *childrenForwarder) SetMark(ws ids.WorkspaceID, mark sidebar.Mark) {
	f.tracker().SetMark(ws, mark)
}

// SetSharedColumns reaches the tracker (topbar.SharedColumnsSink, through
// the writer that takes it off the topbar's lock).
func (f *childrenForwarder) SetSharedColumns(ws ids.WorkspaceID, columns topbar.SharedColumns) {
	f.tracker().SetSharedColumns(ws, columns)
}

// columnsFan hands a workspace's topbar shared columns to the children
// tracker, whose parent footer rows repeat them, and its title to the roster,
// whose row detail draws it.
type columnsFan struct {
	children topbar.SharedColumnsSink
	title    func(ws ids.WorkspaceID, title string)
}

// SetSharedColumns states COLUMNS to both (a topbar.SharedColumnsSink).
func (f columnsFan) SetSharedColumns(ws ids.WorkspaceID, columns topbar.SharedColumns) {
	f.children(ws, columns)
	f.title(ws, columns.Title)
}

// summaryFan installs every summary in the topbar and hands it to the
// children tracker, the summary keeper's one Topbar.
type summaryFan struct {
	topbar   topbar.Resolver
	children *childrenForwarder
}

// SetSummary installs SUMMARY in both.
func (f summaryFan) SetSummary(ws ids.WorkspaceID, summary workspacestate.WorkspaceSummary) {
	f.topbar.SetSummary(ws, summary)
	f.children.tracker().SetSummary(ws, summary)
}
