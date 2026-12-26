package viewstate

import (
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/workspacestate"
)

// Selection is what one Select changed, READ BACK INSIDE THE WRITE'S OWN
// TRANSACTION: the rows as the write left them, so a caller that keeps the
// registry in memory takes the selection from the same decision the store
// recorded, and the two can never disagree.
type Selection struct {
	// Current is the workspace the select made current.
	Current ids.WorkspaceID
	// Again is true when Current was current already: a RE-SELECTION, which
	// changes no view, so the current flag and every instant stand and only
	// the attention marker is cleared.
	Again bool
	// Previous is the workspace that stopped being current, nil when none
	// was or on a re-selection.
	Previous *ids.WorkspaceID
	// Workspaces are the rows of every workspace the write touched: the one
	// made current first, then the one that stopped being current and a
	// recency walk's landing it committed. Each appears once.
	Workspaces []workspacestate.Workspace
	// Repository is the repository holding Current, its section expanded.
	Repository workspacestate.Repository
	// Subsection is the subsection Current's family sits in, expanded; nil
	// when it sits in none.
	Subsection *workspacestate.Subsection
	// KeysNarrowedTo is the narrowing the write recorded beside the selection
	// (SidebarView.KeysNarrowedTo), nil for none.
	KeysNarrowedTo *ids.WorkspaceID
}
