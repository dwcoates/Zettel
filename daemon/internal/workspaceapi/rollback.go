package workspaceapi

import (
	"errors"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/promptapi"
)

// RollbackRequest is a rollback the user confirmed.
type RollbackRequest struct {
	// Turns is the prompt's turn and every later turn the rollback drops,
	// oldest first.
	Turns []ids.TurnID
	// Since is when the prompt's turn was opened: held prompts queued at or
	// after it are dropped.
	Since time.Time
	// DropHeld is the held prompts the confirmed plan said would be dropped.
	DropHeld []ids.TurnID
	// RestoreFiles restores the files and stops the dropped turns' detached
	// work.
	RestoreFiles bool
}

// RollbackResult is a rollback that happened.
type RollbackResult struct {
	// FilesRestored is how many files the restore changed back; zero when
	// files were kept.
	FilesRestored int
}

// IsRollbackRefusal reports whether ERR from RollBack is a refusal, which
// leaves the conversation whole and is answered to the caller as why, rather
// than a failure: the shim's refusal, or the queue's held prompts having
// changed since the plan.
func IsRollbackRefusal(err error) bool {
	if _, ok := AsShimRefusal(err); ok {
		return true
	}
	return errors.Is(err, promptapi.ErrHoldsChanged)
}
