package workspaceapi

import (
	"errors"
	"fmt"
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
	// MayEnd is the handles of the background work the person agreed to end
	// (sessionwatcher.LiveWorkSet.Handles); empty when nobody was asked. Work
	// live beside it refuses the rollback with a *RollbackEndsWork.
	MayEnd []string
}

// RollbackResult is a rollback that happened.
type RollbackResult struct {
	// FilesRestored is how many files the restore changed back; zero when
	// files were kept.
	FilesRestored int
}

// RollbackEndsWork is a rollback not made because it would end background work
// nobody agreed to end: the cut restarts the vendor's process, and every
// background agent, shell and monitor runs inside it. Nothing was rolled back,
// and no work was ended. The person is asked, and the rollback is made again
// with Work as its RollbackRequest.MayEnd.
type RollbackEndsWork struct {
	// Work is the handle of every live item, those already agreed to
	// included, sorted: its length is how many the person is asked about.
	Work []string
}

func (e *RollbackEndsWork) Error() string {
	return fmt.Sprintf("workspace: the rollback would end %d live background items nobody agreed to end", len(e.Work))
}

// IsRollbackRefusal reports whether ERR from RollBack is a refusal, which
// leaves the conversation whole and is answered to the caller as why, rather
// than a failure: the shim's refusal, or the queue's held prompts having
// changed since the plan. A *RollbackEndsWork is neither: it is a question for
// the person, which each caller puts or answers in its own way.
func IsRollbackRefusal(err error) bool {
	if _, ok := AsShimRefusal(err); ok {
		return true
	}
	return errors.Is(err, promptapi.ErrHoldsChanged)
}
