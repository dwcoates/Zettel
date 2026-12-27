package kit

import (
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
)

// EndsTurn matches TURN's FeedTurnEnded row.
func EndsTurn(turn *conversationv1.TurnId) func(*frontendv1.FeedRow) bool {
	return func(row *frontendv1.FeedRow) bool {
		return row.GetTurn().GetValue() == turn.GetValue() && row.GetTurnEnded() != nil
	}
}
