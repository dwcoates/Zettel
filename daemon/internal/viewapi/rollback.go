package viewapi

import (
	"zettel/daemon/internal/ids"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
)

// RollbackTarget is what a rollback to just before one prompt drops.
type RollbackTarget struct {
	// Turns is the prompt's turn and every turn that opened after it, oldest
	// first: the later prompts a rollback can reach, and the turns whose
	// prompts are drawn on no row (noteUndrawnTurn).
	Turns []ids.TurnID
	// Prompts is how many of Turns a reader sees a prompt row of.
	Prompts int
	// Said is the prompt as the user said it.
	Said *conversationv1.UserSaid
}

// RollbackChoice is one prompt a rollback can reach, with what tells it apart
// from the others in a reader's choice.
type RollbackChoice struct {
	// Row is the prompt's root-feed row.
	Row *frontendv1.FeedId
	// Turn is the turn the prompt opened.
	Turn ids.TurnID
	// Said is the prompt as the user said it.
	Said *conversationv1.UserSaid
	// ContextTokens is how full the main agent's context was just before the
	// prompt (context.go); nil when no reading stands between the newest
	// context cut and the prompt.
	ContextTokens *uint64
}
