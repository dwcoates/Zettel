//go:build integration

package integration

import (
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
)

// relaunchTurn is the ONE turn a stored conversation holds in these tests: the
// delivered prompt and the settled answer, which are the two bubbles the
// conversation must still be drawing once a later daemon or session reads it
// back.
const (
	relaunchTurnID = "turn-relaunch"
	relaunchPrompt = "what did we decide"
	relaunchAnswer = "we decided to rehydrate"
)

// relaunchPromptEntry is the store's own record of the delivered prompt.
func relaunchPromptEntry() *conversationv1.HistoryEntry {
	return &conversationv1.HistoryEntry{
		Entry: &conversationv1.HistoryEntry_UserPrompt{UserPrompt: &conversationv1.AgentPrompt{
			Id:     &conversationv1.TurnId{Value: relaunchTurnID},
			Agent:  &conversationv1.AgentId{Value: mainAgent},
			Origin: conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT,
			Said:   said(relaunchPrompt),
		}},
	}
}

// relaunchAnswerEntry is the store's own record of the settled answer.
func relaunchAnswerEntry() *conversationv1.HistoryEntry {
	return &conversationv1.HistoryEntry{
		Entry: &conversationv1.HistoryEntry_AgentFrame{
			AgentFrame: feedResponseFrames("resp-relaunch", relaunchAnswer)[1],
		},
	}
}

// pageProse reports whether a page carries a settled answer with this prose.
func pageProse(page *frontendv1.FeedPage, markdown string) bool {
	for _, row := range page.GetSuccess().GetRows() {
		if row.GetActivity().GetResponse().GetSuccess().GetProse().GetProse().GetSource().GetMarkdown() == markdown {
			return true
		}
	}
	return false
}

// pagePrompt reports whether a page carries the delivered prompt of a turn.
func pagePrompt(page *frontendv1.FeedPage, turn string) bool {
	for _, row := range page.GetSuccess().GetRows() {
		if row.GetUserPrompt() != nil && row.GetTurn().GetValue() == turn {
			return true
		}
	}
	return false
}
