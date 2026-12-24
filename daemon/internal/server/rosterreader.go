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
// zettel.v1.WatchWorkspaceRosterReaderEditor states. The daemon publishes a
// roster whenever a fold covers a row or the recency reach moves, several times
// a minute, and each such tree cost the editor a walk of every workspace for a
// value it never read.
func trimForEditor(tree *frontendv1.WorkspaceRoster) {
	tree.ColdGates = nil
	if backlog := tree.GetBacklog(); backlog != nil {
		backlog.Spaces = nil
	}
	for _, row := range rosterwalk.OpenRows(tree) {
		row.FoldCover, row.RecencyGutter, row.FoldHides = nil, nil, nil
	}
}
