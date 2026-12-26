package hostapi

import (
	"zettel/daemon/internal/ids"
)

// Target is the workspace a banner is posted for: the id its group and its
// click name, and the directory the click's WorkspaceRef echoes.
type Target struct {
	ID  ids.WorkspaceID
	Dir string
}
