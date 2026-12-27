package turnpathtest

import (
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"

	frontendv1 "zettel/proto/frontend/v1"
)

func text(markdown string) *frontendv1.FeedUserPromptBody {
	return &frontendv1.FeedUserPromptBody{Blocks: []*frontendv1.FeedUserPromptBlock{{Block: &frontendv1.FeedUserPromptBlock_Text{
		Text: &frontendv1.FeedTextBlock{Prose: &frontendv1.ParsedProse{Source: &frontendv1.ProseSource{Markdown: markdown}}},
	}}}}
}

func TestARowIsSaidInAReadersWords(t *testing.T) {
	tests := []struct {
		name string
		row  *frontendv1.FeedRow
		want string
	}{
		{"a prompt", &frontendv1.FeedRow{Row: &frontendv1.FeedRow_UserPrompt{UserPrompt: &frontendv1.FeedUserPrompt{
			Result: &frontendv1.FeedUserPrompt_Success{Success: &frontendv1.FeedUserPromptSuccess{Body: text("do it")}},
		}}}, "prompt: do it"},
		{"any other row", &frontendv1.FeedRow{Row: &frontendv1.FeedRow_Child{Child: &frontendv1.FeedChild{}}}, "child"},
		{"no row at all", &frontendv1.FeedRow{}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := rowSays(tt.row); got != tt.want {
				t.Fatalf("rowSays = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAHeldPromptIsSaidWithWhyItWaits(t *testing.T) {
	held := func(prompt *frontendv1.HeldPrompt) *frontendv1.FeedHeldItem {
		return &frontendv1.FeedHeldItem{Item: &frontendv1.FeedHeldItem_Prompt{Prompt: prompt}}
	}
	tests := []struct {
		name string
		item *frontendv1.FeedHeldItem
		want string
	}{
		{"for the turn's end", held(&frontendv1.HeldPrompt{
			Body: text("next"), Classification: &frontendv1.HeldPrompt_HoldForTurnEnd{HoldForTurnEnd: &frontendv1.HeldPromptHoldForTurnEnd{}},
		}), "next (hold_for_turn_end)"},
		{"for a hold of the daemon's", held(&frontendv1.HeldPrompt{
			Body: text("next"), Classification: &frontendv1.HeldPrompt_DaemonHeld{DaemonHeld: &frontendv1.HeldPromptDaemonHeld{}},
			Hold: &frontendv1.HeldPrompt_Reconnect{Reconnect: &frontendv1.HeldPromptReconnectHold{}},
		}), "next (daemon_held, reconnect)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := heldSays(tt.item); got != tt.want {
				t.Fatalf("heldSays = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAStatusIsItsArmAndWhatIsUnderIt(t *testing.T) {
	tests := []struct {
		name string
		of   proto.Message
		want string
	}{
		{"a status with a step", &frontendv1.FooterStatus{Status: &frontendv1.FooterStatus_Working{Working: &frontendv1.FooterStatusWorking{
			Substatus: &frontendv1.FooterStatusWorking_Thinking{Thinking: &frontendv1.FooterSubStatusWorkingThinking{}},
		}}}, "working.thinking"},
		{"a status with none", &frontendv1.RosterRow{Status: &frontendv1.RosterRow_Ready{Ready: &frontendv1.RosterRowStatusReady{}}}, "ready"},
		{"a view that draws no status", &frontendv1.FooterStatus{}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := status(tt.of); got != tt.want {
				t.Fatalf("status = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestARowWalkIsEveryStatusTheRosterPublishedInOrder(t *testing.T) {
	// Arrange
	d := New(t)
	ws, other := d.OpenWorkspace("feature"), d.OpenWorkspace("other")

	// Act: two steps, with another workspace's row moving between them.
	walk := ws.RowWalk(func() {
		ws.Submit("first")
		other.Submit("elsewhere")
		ws.Answer("one")
	})

	// Assert
	if want := []string{"ready", "thinking", "done"}; !slices.Equal(walk, want) {
		t.Fatalf("the walk = %v, want %v", walk, want)
	}
}
