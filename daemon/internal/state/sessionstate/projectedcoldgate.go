package sessionstate

import (
	"time"

	"zettel/daemon/internal/ids"
	conversationv1 "zettel/proto/conversation/v1"
)

// ProjectedColdGate is one workspace's projected cold gate.
type ProjectedColdGate struct {
	Workspace ids.WorkspaceID
	// DueAt is when the cache lapses if no keep-alive follows: the instant
	// the gate is due.
	DueAt time.Time
	// Cold is the gate's facts as the shim projected them.
	Cold *conversationv1.SessionCold
}
