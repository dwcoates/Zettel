package server

import (
	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/protohelpers/rosterwalk"
)

// rosterTrim cuts from a subscription's tree what its reader never draws. TREE
// is rosterwalk.Split's answer: its rows, its repository view and its backlog
// section are that call's own copies, and everything under them is shared with
// the resolver's roster, so a trim may clear their fields and never reach
// deeper.
type rosterTrim func(tree *frontendv1.WorkspaceRoster)

// rosterTrimFor answers the trim for the reader REQ states, nil for a reader
// of the whole roster (endpoint_watch_workspace_roster.proto).
func rosterTrimFor(req *zettelv1.WatchWorkspaceRosterRequest) rosterTrim {
	if req.GetEditor() != nil {
		return trimForEditor
	}
	return nil
}

// trimForEditor clears the fields only a sidebar draws, the list
// zettel.v1.WatchWorkspaceRosterReaderEditor states, so a change to nothing but
// these costs the editor no walk of every workspace. A ROW'S FOLD COVER ARM IS
// KEPT: the editor's workspace chords pass over the rows a fold hides, and only
// the arm says which those are. Its drawn_if_covered paints a sidebar's fold
// gesture and is cut.
func trimForEditor(tree *frontendv1.WorkspaceRoster) {
	tree.ColdGates = nil
	if backlog := tree.GetBacklog(); backlog != nil {
		backlog.Spaces = nil
	}
	for _, row := range rosterwalk.OpenRows(tree) {
		row.FoldHides = nil
		// A new message, because the cover is shared with the resolver's roster
		// (rosterTrim).
		if cover := row.FoldCover; cover != nil {
			row.FoldCover = &frontendv1.RosterOpenRowFoldCover{Cover: cover.Cover}
		}
	}
}
