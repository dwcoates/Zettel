package deploystate

import (
	"time"

	"zettel/daemon/internal/ids"
)

// UndeployedLanding is one landing waiting for the deploy that carries it.
type UndeployedLanding struct {
	// MergeWorkspace is the workspace the merge ran in; it names the row.
	MergeWorkspace ids.WorkspaceID
	// MergeName is that workspace's name, which the deploy's notice quotes.
	MergeName string
	// LandedAt is when the merge landed.
	LandedAt time.Time
}
