package workspaceapi

import (
	"fmt"

	"zettel/daemon/internal/sessionapi"
)

// ErrTurnMovedAway is what a turn wait answers when a handover took the
// workspace from this daemon under it: the turn goes on, and its end is the
// next daemon's to tell. It wraps sessionapi.ErrWatcherClosed, so a caller
// that only asks whether the watcher closed still reads that.
var ErrTurnMovedAway = fmt.Errorf("workspace: the workspace was handed to another daemon, where the turn goes on: %w", sessionapi.ErrWatcherClosed)
