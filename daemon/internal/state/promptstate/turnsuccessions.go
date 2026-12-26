package promptstate

import (
	"time"

	"zettel/daemon/internal/ids"
)

// TurnSuccessionKind is how a prompt left its turn for another. ITS SPELLINGS
// ARE DURABLE.
type TurnSuccessionKind string

// The succession kinds.
const (
	// SuccessionFolded is a prompt the vendor folded into the turn already
	// running (conversation.v1.AgentPrompt.folded_into): that turn answers it.
	SuccessionFolded TurnSuccessionKind = "folded"
	// SuccessionReheld is a prompt held again under a new turn: a join the
	// vendor gave back before taking it in, or a try the vendor blocked.
	SuccessionReheld TurnSuccessionKind = "reheld"
	// SuccessionResubmitted is a prompt submitted again as a new turn: one
	// folded into a turn that then failed, or one a merge displaced and put
	// back.
	SuccessionResubmitted TurnSuccessionKind = "resubmitted"
	// SuccessionResumed is a turn a stand-down cut, whose work the resumption
	// turn continues.
	SuccessionResumed TurnSuccessionKind = "resumed"
)

// Valid reports whether the kind is declared.
func (k TurnSuccessionKind) Valid() bool {
	switch k {
	case SuccessionFolded, SuccessionReheld, SuccessionResubmitted, SuccessionResumed:
		return true
	}
	return false
}

// TurnSuccession is one move of a prompt from Turn to Successor.
type TurnSuccession struct {
	Workspace ids.WorkspaceID
	Turn      ids.TurnID
	Kind      TurnSuccessionKind
	Successor ids.TurnID
	At        time.Time
}
