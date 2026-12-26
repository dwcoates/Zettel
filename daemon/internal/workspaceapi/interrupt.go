package workspaceapi

import (
	"fmt"

	"zettel/daemon/internal/ids"
)

// InterruptOutcome is what an interrupt did, which is an ANSWER in every case —
// "nothing was running" is a success, not a failure.
type InterruptOutcome struct {
	// Turn reports that the running turn was interrupted.
	Turn bool
	// DetachedCount is how many detached items were stopped, zero when none
	// were.
	DetachedCount int
	// NothingRunning reports that there was nothing to interrupt: the
	// workspace has neither a turn in flight nor live detached work.
	NothingRunning bool
	// TurnStillRunning is the turn in flight when a stop of detached work (the
	// detached or all-agents target) reached no detached work: the turn runs
	// on, untouched, and only the turn target stops it. Nil otherwise.
	TurnStillRunning *ids.TurnID
	// MergeQueueOffered reports that nothing was running and the interrupt
	// raised the merge-queue question in the workspace's pinned merge bubble
	// instead: the interrupt is about the queued merge, and changed nothing.
	MergeQueueOffered bool
	// RolledBack reports that the turn was stopped by rolling its prompt back
	// (InterruptTarget.RollBack).
	RolledBack bool
	// RollbackRefused is why the rollback a Turn stop asked for did not
	// happen: a *ShimRefusal or promptqueue.ErrHoldsChanged. The turn was
	// then stopped by the ordinary kill, so Turn is set too.
	RollbackRefused error
}

// ConfirmRequired is the challenge an unconfirmed turn interrupt raises while
// detached agents are live: killing the turn would take them with it, so the
// user is asked once, with the count, and answers by resending with confirm.
type ConfirmRequired struct {
	// LiveAgentCount is how many detached agents the interrupt would take.
	LiveAgentCount int
}

// Error renders the challenge as the intended arm, so a transport that has no
// typed arm for it still answers the exact sentence the ledger prescribes.
func (c *ConfirmRequired) Error() string {
	return fmt.Sprintf("intended arm: InterruptError.confirm_required: %d detached agents are live", c.LiveAgentCount)
}
