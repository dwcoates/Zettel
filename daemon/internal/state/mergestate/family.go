package mergestate

import (
	"slices"

	idspkg "zettel/daemon/internal/ids"
)

// LandingCloses answers what a merge of this source closes once it lands,
// REQUESTER being the workspace whose queue entry it is and EFFECTS the
// requester's own landing effects (nil for none):
//
//   - CLOSES, the workspace the source itself concludes: the requester for an
//     own-branch merge that does not keep it open and for a branch already
//     merged upstream, the other workspace for a workspace source, none for a
//     named branch;
//   - ALSO, the other workspace a one-shot was created to close once it lands
//     (LandingEffects.CloseAfter), which its own-branch merge closes as well.
//
// The merge run reads its subject's closes from here, so the family rules and
// the landing can never disagree about what a merge closes.
func (m MergeSource) LandingCloses(requester idspkg.WorkspaceID, effects *LandingEffects) (closes, also idspkg.WorkspaceID) {
	switch m.Kind {
	case MergeSourceOwnBranch:
		if !m.KeepOpen {
			closes = requester
		}
		if effects != nil {
			also = effects.CloseAfter
		}
	case MergeSourceWorkspace:
		closes = m.Workspace
	}
	return closes, also
}

// Closes answers every workspace a merge of this source closes once it lands:
// LandingCloses's two, each once, none empty. closingSQL is its SQL spelling.
func (m MergeSource) Closes(requester idspkg.WorkspaceID, effects *LandingEffects) []idspkg.WorkspaceID {
	closes, also := m.LandingCloses(requester, effects)
	var out []idspkg.WorkspaceID
	for _, ws := range []idspkg.WorkspaceID{closes, also} {
		if ws != "" && !slices.Contains(out, ws) {
			out = append(out, ws)
		}
	}
	return out
}
