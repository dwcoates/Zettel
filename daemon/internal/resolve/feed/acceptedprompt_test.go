package feed

import (
	"errors"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/pullrefs"
	"zettel/daemon/internal/replyquote"
	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
)

// saidWords is a prompt of TEXT alone.
func saidWords(text string) *conversationv1.UserSaid {
	return &conversationv1.UserSaid{Content: &conversationv1.UserContent{Blocks: []*conversationv1.UserContentBlock{
		{Block: &conversationv1.UserContentBlock_Text{Text: &conversationv1.TextBlock{Text: text}}},
	}}}
}

// saidWithImage is a prompt of TEXT and the image at PATH, in the order the
// composer sends them.
func saidWithImage(text, path string) *conversationv1.UserSaid {
	said := saidWords(text)
	said.Content.Blocks = append(said.Content.Blocks, &conversationv1.UserContentBlock{
		Block: &conversationv1.UserContentBlock_Image{Image: pathBlock(path, "image/png")},
	})
	return said
}

// acceptUsers draws SAID as the user's own accepted prompt of turn-1.
func (h *harness) acceptUsers(said *conversationv1.UserSaid) {
	h.resolver.DrawAcceptedPrompt(testWorkspace, "turn-1", conversationv1.PromptOrigin_PROMPT_ORIGIN_USER_SENT, said)
}

// acceptedBlocks are the blocks the one drawn accepted prompt carries.
func (h *harness) acceptedBlocks() []*frontendv1.FeedUserPromptBlock {
	h.t.Helper()
	return h.only(rootFeed()).GetUserPrompt().GetSuccess().GetBody().GetBlocks()
}

func TestAnAcceptedPromptDrawsItsWordsStampedWithItsTurn(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	h.acceptUsers(saidWords("hello"))

	// Assert
	row := h.only(rootFeed())
	if got := row.GetTurn().GetValue(); got != "turn-1" {
		t.Fatalf("turn = %q, want the accepted prompt's", got)
	}
	blocks := h.acceptedBlocks()
	if len(blocks) != 1 || blocks[0].GetText().GetProse().GetSource().GetMarkdown() != "hello" {
		t.Fatalf("blocks = %v, want the words", blocks)
	}
}

func TestAnAcceptedPromptDrawsItsPullReferencesLinked(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.resolver.SetPullTarget(testWorkspace, &pullrefs.Target{Owner: "ChessCom", Repo: "explanation-engine"})

	// Act
	h.acceptUsers(saidWords("review #12"))

	// Assert
	got := h.acceptedBlocks()[0].GetText().GetProse().GetBlocks()[0].GetPlain().GetMarkdown()
	if want := "review [#12](https://github.com/ChessCom/explanation-engine/pull/12)"; got != want {
		t.Fatalf("the drawn prompt = %q, want %q", got, want)
	}
}

// THE ACCEPTED DRAW IS THE ONLY ONE A LIVE SESSION GETS. Nothing brings a
// delivered user prompt back on the watch, so a draw that drops the image block
// leaves an attached image invisible until some later page replays history,
// which is exactly what it did.
func TestAnAcceptedPromptDrawsAnAttachedImageBesideTheWords(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.resolver.deps.ResolveImage = func(b *conversationv1.ImageBlock) (string, string, error) {
		return "src:" + b.GetPath().GetPath(), "alt", nil
	}

	// Act
	h.acceptUsers(saidWithImage("what is in this picture?", "/w/clip.png"))

	// Assert
	blocks := h.acceptedBlocks()
	if len(blocks) != 2 {
		t.Fatalf("the row carries %d blocks, want the words and the image: %v", len(blocks), blocks)
	}
	if got := blocks[1].GetImage().GetSrc(); got != "src:/w/clip.png" {
		t.Fatalf("the image src = %q, want the image resolver's own answer", got)
	}
}

// An image nothing can place is NAMED in the row, never dropped: the person is
// told something they attached could not be drawn.
func TestAnAcceptedPromptNamesAnUnresolvableImage(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.resolver.deps.ResolveImage = func(*conversationv1.ImageBlock) (string, string, error) {
		return "", "", errors.New("no producer resolves this reference")
	}

	// Act
	h.acceptUsers(saidWithImage("look", "/w/clip.png"))

	// Assert
	blocks := h.acceptedBlocks()
	if len(blocks) != 2 {
		t.Fatalf("the row carries %d blocks, want the words and the named refusal: %v", len(blocks), blocks)
	}
	if got := blocks[1].GetUnsupported().GetKind(); got != "image" {
		t.Fatalf("the refusal names %q, want \"image\"", got)
	}
}

// A REPLY'S QUOTE IS DRAWN AS ITS OWN BLOCK, as the replayed row draws it, so
// the collapsed bubble shows the words alone from the moment it lands.
func TestAnAcceptedPromptDrawsAReplysQuoteAsItsOwnBlock(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	h.acceptUsers(replyquote.Quote(saidWords("and its population?"), "Paris.", false, ""))

	// Assert
	blocks := h.acceptedBlocks()
	if len(blocks) != 2 {
		t.Fatalf("the row carries %d blocks, want the quote and the words: %v", len(blocks), blocks)
	}
	want := &frontendv1.FeedQuoteBlock{Heading: replyquote.LabelResponse, Quoted: "Paris.", Closing: replyquote.ClosingMarker}
	if got := blocks[0].GetQuote(); !proto.Equal(got, want) {
		t.Fatalf("the quote = %v, want %v", got, want)
	}
	if got := blocks[1].GetText().GetProse().GetSource().GetMarkdown(); got != "and its population?" {
		t.Fatalf("the words = %q, want the person's own", got)
	}
}

func TestAnAcceptedPromptDrawsWithoutItsSentinelSpans(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.resolver.deps.StripSentinels = func(s string) string { return strings.ReplaceAll(s, "INJECTED", "") }

	// Act
	h.acceptUsers(saidWords("userINJECTED"))

	// Assert
	if drawn := h.acceptedBlocks()[0].GetText().GetProse().GetSource().GetMarkdown(); drawn != "user" {
		t.Fatalf("drawn = %q, want the sentinel span stripped", drawn)
	}
}

func TestAnAcceptedPromptOfAnotherWorkspacesAgentIsHeadedByIt(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.names = map[ids.WorkspaceID]string{senderWorkspace: "parser-fix"}
	sender := senderWorkspace
	h.resolver.HandTurn(promptstate.Turn{ID: "turn-1", Workspace: testWorkspace, SentBy: &sender})

	// Act
	h.resolver.DrawAcceptedPrompt(testWorkspace, "turn-1", conversationv1.PromptOrigin_PROMPT_ORIGIN_AGENT_SENT, saidWords("hello"))

	// Assert
	if got := addressLine(h.only(rootFeed()).GetAgentPrompt().GetAddress()); got != "← workspace parser-fix" {
		t.Fatalf("address = %q, want the sending workspace", got)
	}
}

// A MERGE'S OWN PROMPT DRAWS IN ITS TAB, under that feed's identity and not the
// root's, and every other turn's on the root feed.
func TestAnAcceptedPromptDrawsWhereItsTurnDraws(t *testing.T) {
	lease := ids.LeaseID("lease-1")
	merge := feedid.Feed{Merge: &lease}
	tests := []struct {
		name string
		addr *promptstate.OutputAddress
		want feedid.Feed
	}{
		{"a merge's turn", &promptstate.OutputAddress{Feed: merge}, merge},
		{"a turn with no address", nil, rootFeed()},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.resolver.HandTurn(promptstate.Turn{ID: "turn-1", Workspace: testWorkspace, Address: tc.addr})

			// Act
			h.acceptUsers(saidWords("resolve the conflict"))

			// Assert
			want := testEncode(feedid.Ref{WS: testWorkspace, Feed: tc.want, Row: feedid.RowKey{Kind: feedid.KindPrompt, ID: "turn-1"}})
			if got := h.only(tc.want).GetId().GetValue(); got != want.GetValue() {
				t.Fatalf("row id = %q, want %q", got, want.GetValue())
			}
		})
	}
}

// The daemon's own instruction to a session it brought back is under the hood:
// the turn shows as running, and no row says what it was told.
func TestAnAcceptedResumptionDrawsNoRow(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	h.resolver.DrawAcceptedPrompt(testWorkspace, "turn-1", conversationv1.PromptOrigin_PROMPT_ORIGIN_RESUME_AFTER_RESTART, saidWords("carry on"))

	// Assert
	if rows := h.rows(rootFeed()); len(rows) != 0 {
		t.Fatalf("rows = %d, want none", len(rows))
	}
}

// A prompt handed over after its workspace was released draws nothing and wakes
// nothing: another daemon serves the workspace now.
func TestALateAcceptedPromptHoldsNothing(t *testing.T) {
	// Arrange
	h := drawnWorkspace(t)
	h.resolver.ReleaseWorkspace(testWorkspace)

	// Act
	h.resolver.HandTurn(promptstate.Turn{ID: "turn-1", Workspace: testWorkspace})
	h.acceptUsers(saidWords("hello"))

	// Assert
	h.assertNothingHeld(testWorkspace)
}
