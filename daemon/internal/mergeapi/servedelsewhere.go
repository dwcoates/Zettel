package mergeapi

import (
	"zettel/daemon/internal/ids"
)

// WaitElsewhere is why a merge in line waits though its place would admit it:
// another daemon serves a workspace it touches.
type WaitElsewhere struct {
	// Workspace is that workspace, the merge's own or one its landing closes.
	Workspace ids.WorkspaceID
	// Name is its name, "" when the queue's read found none: no record of it is
	// left.
	Name string
	// Daemon names the daemon serving it, as Standing.WhoServes does.
	Daemon string
}
