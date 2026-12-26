package sessionstate

import (
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/promptstate"
)

// OwedField is OWED as a record field: "none", "compact" or
// "summary_of:<id>". It is the one spelling every package's records use.
func OwedField(owed *promptstate.OwedStartWork) string {
	switch {
	case owed == nil:
		return "none"
	case owed.Compact:
		return "compact"
	}
	return "summary_of:" + owed.SummaryOf
}

// ByWorkspace indexes the sessions of ONE read by their workspaces.
//
// It is the one way a pass over many workspaces reads their sessions: the
// roster, the idle sweep and the handover manifest each used to read one per
// workspace, and on the one connection the store then had every such read
// queued behind every other reader.
func ByWorkspace(all []Session) map[ids.WorkspaceID]Session {
	out := make(map[ids.WorkspaceID]Session, len(all))
	for _, session := range all {
		out[session.Workspace] = session
	}
	return out
}
