package viewapi

import (
	frontendv1 "zettel/proto/frontend/v1"
)

// TurnBoundaryKind is which end of a turn a TurnBoundary row is.
type TurnBoundaryKind int

const (
	// TurnBoundaryPrompt is a prompt a rollback can reach: it opens a turn.
	TurnBoundaryPrompt TurnBoundaryKind = iota
	// TurnBoundaryResponse is a final response: it concludes a turn.
	TurnBoundaryResponse
)

func (k TurnBoundaryKind) String() string {
	if k == TurnBoundaryPrompt {
		return "prompt"
	}
	return "response"
}

// TurnBoundary is one row the composer's turn-boundary step walks.
type TurnBoundary struct {
	// Row is the root-feed row.
	Row *frontendv1.FeedId
	// Kind is whether the row opens its turn or concludes it.
	Kind TurnBoundaryKind
}

// RowText is one root-feed bubble's text and which side of the conversation
// said it.
type RowText struct {
	// Markdown is the row's text as markdown source, verbatim.
	Markdown string
	// Prompt is true for a prompt (a user's, or one agent's to another) and
	// false for an agent's response bubble, so a quote can say which it quotes.
	Prompt bool
	// BeforeCompaction is true when the row sits above the feed's newest
	// compaction divider: it was said before the workspace's most recent
	// compaction. False when the feed holds no compaction divider.
	BeforeCompaction bool
}
