package promptstate

import (
	"time"

	"zettel/daemon/internal/ids"
	conversationv1 "zettel/proto/conversation/v1"
)

// TurnStart is one recorded turn's start, with what decides whether it was an
// agent turn: its origin, and its text when that text may be a slash command.
// It is what a read over every workspace's turn history (FindWorkspaces's turn
// window) takes, without the full text of every prompt ever sent.
type TurnStart struct {
	// Workspace is the workspace the turn ran in.
	Workspace ids.WorkspaceID
	// StartedAt is when the turn was opened.
	StartedAt time.Time
	// Origin is the turn's prompt origin, decoded.
	Origin conversationv1.PromptOrigin
	// CommandText is the turn's full text when it may begin with a slash
	// command, and empty when it certainly does not.
	CommandText string
}
