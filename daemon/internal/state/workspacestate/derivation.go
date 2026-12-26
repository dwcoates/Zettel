package workspacestate

import (
	"zettel/daemon/internal/ids"
)

// MayAct reports whether ASKER may act on the workspace's own work -- land
// it, or mark it a one-shot: the user (an empty ASKER), the workspace itself,
// its owner (its parent), or the workspace its merge lands into. Every
// workspace may land itself, whatever its context (owner request,
// 2026-11-09).
func (ws Workspace) MayAct(asker ids.WorkspaceID) bool {
	return asker == "" || asker == ws.ID || (ws.Parent != nil && asker == *ws.Parent) ||
		(ws.LandsInto != nil && asker == *ws.LandsInto)
}
