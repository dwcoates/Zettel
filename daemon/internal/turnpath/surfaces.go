package turnpath

import (
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/opentabs"
)

// shimLoading tells the held section and the roster a bring-up began or
// ended, from the fleet's step (owner rulings, 2026-10-28): a prompt held for
// the session reads "after loading", and the row's name wears the reviving
// shimmer, while a shim loads.
func shimLoading(held interface{ SetShimLoading(ids.WorkspaceID, bool) }, roster interface{ SetReviving(ids.WorkspaceID, bool) }, ws ids.WorkspaceID, step opentabs.Step) {
	switch {
	case step.Begins():
		held.SetShimLoading(ws, true)
		roster.SetReviving(ws, true)
	case step.Ends():
		held.SetShimLoading(ws, false)
		roster.SetReviving(ws, false)
	}
}

// onBothStatusSurfaces answers one setter of a per-workspace fact that tells
// the footer's SET first and then the roster's, so the two status surfaces
// never stand on different facts: the roster projects the footer's status.
func onBothStatusSurfaces(footerSet, rosterSet func(ids.WorkspaceID, bool)) func(ids.WorkspaceID, bool) {
	return func(ws ids.WorkspaceID, on bool) {
		footerSet(ws, on)
		rosterSet(ws, on)
	}
}
