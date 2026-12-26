package displaystate

import (
	"zettel/daemon/internal/ids"
)

// DurableFeedRow is one daemon-synthesized feed row a new daemon draws again:
// the row as last published, and the place it was first drawn at.
type DurableFeedRow struct {
	// Workspace owns the row.
	Workspace ids.WorkspaceID
	// RowID is the row's FeedId value, unique within the workspace.
	RowID string
	// Plane is the feed plane the row was first drawn in, as the feed resolver
	// numbers it.
	Plane int
	// OrderKey is the order key the row was first drawn at, which every later
	// publication restates — or, on the one publication that SETTLES a pinned
	// row, the key it settles at.
	OrderKey string
	// SettledFrom is set on the one publication that settles a pinned row
	// (frontend.v1 FeedRowOrder.pinned): the pin key the row is recorded at
	// now, which OrderKey replaces. The replacement is a compare-and-set — it
	// is refused unless the recorded key is exactly this one — so a row moves
	// at most once and only from where the caller believes it stands. Empty on
	// every other publication, whose key must match the recorded one.
	SettledFrom string
	// Row is the encoded frontend.v1.FeedRow as last published.
	Row []byte
}
