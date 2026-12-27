package displaystate

import (
	"fmt"
)

// THE COLUMN WIDTH A WORKSPACE'S NUMBERED RESPONSE TREES WRAP TO
// (zettel.v1.UpdateTreeWrapColumns). The webapp wraps each tree to the
// smaller of the bubble's measured room and this width, so a workspace
// remote-controlled from a phone can have trees drawn for the phone's narrow
// view. UNSET is the default and means the bubble's own measured width.

// The columns the daemon accepts. The floor is the narrowest a tree line
// stays legible at (a label, its connectors and a word); the ceiling is wider
// than any bubble draws, so a width above it is never a ceiling in effect.
const (
	// MinTreeWrapColumns is the fewest columns a width may name, inclusive.
	MinTreeWrapColumns = 20
	// MaxTreeWrapColumns is the most columns a width may name, inclusive.
	MaxTreeWrapColumns = 200
)

// TreeWrapRangeError is a width outside [MinTreeWrapColumns, MaxTreeWrapColumns].
type TreeWrapRangeError struct {
	Requested uint32
}

func (e *TreeWrapRangeError) Error() string {
	return fmt.Sprintf("wsm: %d tree-wrap columns is outside %d..%d", e.Requested, MinTreeWrapColumns, MaxTreeWrapColumns)
}
