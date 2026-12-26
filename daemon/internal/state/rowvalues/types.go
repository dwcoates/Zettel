package rowvalues

import (
	"zettel/daemon/internal/ids"
)

// TurnResult is the roster's durable read of a workspace's last turn result.
type TurnResult struct {
	// End is the turn-end arm the last turn resolved to.
	End TurnResultEnd
}

// TurnResultEnd is a turn-end arm, spelled as the roster's status arm.
type TurnResultEnd string

// The turn-end arms a result can stand on. A closed set: a stored value
// outside it is a corrupt row.
const (
	TurnResultDone        TurnResultEnd = "done"
	TurnResultInterrupted TurnResultEnd = "interrupted"
	TurnResultFailed      TurnResultEnd = "turn_failed"
)

// Valid reports whether an end is one of the declared arms.
func (e TurnResultEnd) Valid() bool {
	switch e {
	case TurnResultDone, TurnResultInterrupted, TurnResultFailed:
		return true
	}
	return false
}

// LandingEffects are what a ONE-SHOT does once its own branch lands, beyond
// landing it, fixed when it was created (zettel.v1.CreateWorkspaceOneShot):
// its creator decided them, never the one-shot. A workspace created with none
// records nil.
type LandingEffects struct {
	// CloseAfter is another workspace closed once the one-shot lands
	// (zettel.v1.CreateWorkspaceOneShot.close_after), empty for none.
	// Never the one-shot itself or its requester.
	CloseAfter ids.WorkspaceID
	// CleanupDir is the worktree that had the one-shot's source branch checked
	// out when it was created, removed once the one-shot lands
	// (zettel.v1.CreateWorkspaceOneShot.cleanup_source_worktree); empty
	// when none was asked for or none qualified (a registered workspace's,
	// the requester's, the main worktree).
	CleanupDir string
	// CompactRequester compacts the requesting workspace's conversation once
	// the one-shot lands
	// (zettel.v1.CreateWorkspaceOneShot.compact_requester_after).
	CompactRequester bool
	// ProfileGate profiles the one-shot's merge test gate
	// (zettel.v1.CreateWorkspaceOneShot.profile_gate).
	ProfileGate bool
}

// Zero reports whether the effects do nothing beyond the landing.
func (e LandingEffects) Zero() bool { return e == LandingEffects{} }
