package mergestate

import (
	"time"
)

// QueuedCreate is one create held until the network is restored.
type QueuedCreate struct {
	// Key is the create's normalized request: the identity two identical
	// requests share.
	Key string
	// ID is the pending create's ref (zettel.v1.PendingCreateRef.id).
	ID string
	// Spec is the create's request, encoded by the workspace package, which
	// alone reads it.
	Spec string
	// OpIDs are the option-B progress ops told the create's outcome.
	OpIDs []string
	// QueuedAt is when the create was first held.
	QueuedAt time.Time
}
