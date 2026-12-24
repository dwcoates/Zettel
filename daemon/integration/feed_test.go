//go:build integration

package integration

import (
	"strconv"
	"strings"
	"testing"

	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
)

// A BOARD ON A DAEMON WITH NO CHECKOUT IS UNAVAILABLE, AND SAYS WHY. The
// harness states the host's explanation-engine checkout empty
// (harness.HostNeutralCheckoutEnv), so the daemon's real board backend cannot
// ready a widget, and the bubble names the call's session and that reason.
func TestABoardCallOnADaemonWithNoCheckoutDrawsTheBoardUnavailable(t *testing.T) {
	t.Parallel()
	// Arrange
	f := newCanonical(t)
	f.submit("go", "k-board", conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT)
	tail := f.watchRootFeed()

	// Act: the agent's board call returns.
	f.shim.PushAgentFrame(mainAgent, activityFrame(mainAgent, &conversationv1.AgentActivity{
		ActivityId: activityID("board-1"),
		Item: &conversationv1.AgentActivity_ChessBoard{ChessBoard: &conversationv1.AgentChessBoard{
			Result: &conversationv1.AgentChessBoard_Success{Success: &conversationv1.AgentChessBoardSuccess{
				Session: &conversationv1.AgentChessBoardSession{SessionId: "fake-cee-session", GameId: "g-1"},
			}},
		}},
	}))

	// Assert
	row := awaitRow(t, f, tail, "the chess board, unavailable for want of a checkout", func(r *frontendv1.FeedRow) bool {
		return strings.HasPrefix(r.GetActivity().GetChessBoard().GetUnavailable().GetReason().GetText(), "The explanation-engine checkout was not found")
	})
	if got := row.GetActivity().GetChessBoard().GetHeading().GetText(); got != "Chess board · CEE session fake-cee-session" {
		t.Fatalf("heading = %q, want the call's session", got)
	}
}

// feedRowLabeledResponse builds one single-frame settled response row, used
// to pad a feed's history past whatever page size the daemon uses.
func feedRowLabeledResponse(i int) *conversationv1.AgentFrame {
	id := "wall-" + strconv.Itoa(i)
	return activityFrame(mainAgent, &conversationv1.AgentActivity{
		ActivityId: activityID(id),
		Item: &conversationv1.AgentActivity_Response{Response: &conversationv1.AgentResponse{Result: &conversationv1.AgentResponse_Success{
			Success: &conversationv1.AgentResponseSuccess{Prose: &conversationv1.AgentResponseProse{Markdown: "row " + strconv.Itoa(i)}},
		}}},
	})
}

// feedResponseFrames builds the start+success frame pair for one settled
// response unit, so callers can push a whole row in two calls.
func feedResponseFrames(activityIDValue, markdown string) [2]*conversationv1.AgentFrame {
	return [2]*conversationv1.AgentFrame{
		activityFrame(mainAgent, &conversationv1.AgentActivity{
			ActivityId: activityID(activityIDValue),
			Item:       &conversationv1.AgentActivity_Response{Response: &conversationv1.AgentResponse{Result: &conversationv1.AgentResponse_Start{Start: &conversationv1.AgentResponseStart{}}}},
		}),
		activityFrame(mainAgent, &conversationv1.AgentActivity{
			ActivityId: activityID(activityIDValue),
			Item: &conversationv1.AgentActivity_Response{Response: &conversationv1.AgentResponse{Result: &conversationv1.AgentResponse_Success{
				Success: &conversationv1.AgentResponseSuccess{Prose: &conversationv1.AgentResponseProse{Markdown: markdown}},
			}}},
		}),
	}
}
