package promptstate

import (
	"time"

	"zettel/daemon/internal/ids"
)

// ConversationPrompt is one prompt of a workspace's conversation as a reader of
// its PROMPTS sees it: its own turns, and the turns it inherited through its
// fork lineage.
type ConversationPrompt struct {
	// Workspace is the workspace that recorded the turn: the reader's own, or
	// the ancestor it was inherited from.
	Workspace ids.WorkspaceID
	// Turn is the turn's identity, as the recording workspace minted it.
	Turn ids.TurnID
	// Ordinal is the prompt's place in the answer, oldest first, from zero.
	Ordinal int64
	// Text is the prompt's full text.
	Text string
	// Origin is the prompt's origin, in the spelling `turns` carries.
	Origin string
	// StartedAt is when the turn opened in the workspace that recorded it.
	StartedAt time.Time
}
