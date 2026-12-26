package deployapi

import (
	"fmt"

	"zettel/daemon/internal/ids"
)

// ErrAlreadyRollingOut refuses a second handover while one is in flight.
//
// A HANDOVER IN FLIGHT IS NEVER STARTED AGAIN. It may stand for as long as a
// workspace stays busy, and its successor was spawned from the build on disk
// when it began; a second handover would spawn a second successor beside the
// first, and the two would race for every workspace this daemon releases.
type ErrAlreadyRollingOut struct {
	// WaitingOn is the workspaces the handover in flight has not transferred.
	WaitingOn []ids.WorkspaceID
}

func (e *ErrAlreadyRollingOut) Error() string {
	return fmt.Sprintf("rollout: a handover is already in flight, waiting on %d workspace(s)", len(e.WaitingOn))
}
