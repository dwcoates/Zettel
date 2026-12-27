package promptapi

import (
	"zettel/daemon/internal/state/promptstate"
)

const (
	// TombstoneDelivered is the kind of a retired hold that went to the session.
	TombstoneDelivered = "delivered"
)

// RetiredUnsent reports whether H left the queue without going to the session: it
// was dropped, folded into another prompt, or retired some other way that never
// delivers it.
func RetiredUnsent(h promptstate.HeldPrompt) bool {
	return h.Tombstone != nil && h.Tombstone.Kind != TombstoneDelivered
}
