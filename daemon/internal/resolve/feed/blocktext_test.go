package feed

import (
	"fmt"
	"slices"
	"testing"

	"zettel/daemon/internal/state/displaystate"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
)

// THE TEXT OF AN OPEN BLOCK is one rule for prose and for reasoning, so every
// case here runs over both.

// streamedKind drives one kind of block through its frames.
type streamedKind struct {
	name string
	// start is a start carrying the text so far, nil for an empty one.
	start func(unit string, soFar *string) *conversationv1.AgentActivity
	// fragment is one streamed piece, at is nil for one that states no position.
	fragment func(unit string, at *uint64, text string) *conversationv1.AgentActivity
	settle   func(unit, whole string) *conversationv1.AgentActivity
	// rows answers the kind's bubbles on the root feed.
	rows func(h *harness) []*frontendv1.FeedResponse
}

var streamedKinds = []streamedKind{
	{
		name: "response",
		start: func(unit string, soFar *string) *conversationv1.AgentActivity {
			return responseFrame(unit, &conversationv1.AgentResponseStart{MarkdownSoFar: soFar}, nil)
		},
		fragment: func(unit string, at *uint64, text string) *conversationv1.AgentActivity {
			return responseFrame(unit, &conversationv1.AgentResponseUpdate{NewMarkdown: text, BeginsAtByte: at}, nil)
		},
		settle: func(unit, whole string) *conversationv1.AgentActivity {
			return responseFrame(unit, &conversationv1.AgentResponseSuccess{
				Prose: &conversationv1.AgentResponseProse{Markdown: whole},
			}, nil)
		},
		rows: func(h *harness) []*frontendv1.FeedResponse {
			var out []*frontendv1.FeedResponse
			for _, row := range h.responseRows() {
				out = append(out, row.GetActivity().GetResponse())
			}
			return out
		},
	},
	{
		name: "thinking",
		start: func(unit string, soFar *string) *conversationv1.AgentActivity {
			return thinkingResultFrame(unit, &conversationv1.AgentThinkingStart{TextSoFar: soFar})
		},
		fragment: func(unit string, at *uint64, text string) *conversationv1.AgentActivity {
			return thinkingResultFrame(unit, &conversationv1.AgentThinkingUpdate{
				Reasoning: &conversationv1.AgentThinkingUpdate_Text{
					Text: &conversationv1.AgentThinkingTextDelta{NewText: text, BeginsAtByte: at},
				},
			})
		},
		settle: func(unit, whole string) *conversationv1.AgentActivity {
			return thinkingResultFrame(unit, thinkingTextSuccess(whole))
		},
		rows: func(h *harness) []*frontendv1.FeedResponse { return h.thinkingRows() },
	},
}

// at is a stated position.
func at(n uint64) *uint64 { return &n }

// soFar is a start's stated text.
func soFar(text string) *string { return &text }

// deliver routes ACTS, the main agent's, in order.
func (h *harness) deliver(acts ...*conversationv1.AgentActivity) {
	h.t.Helper()
	for _, act := range acts {
		h.resolver.OnActivity(testWorkspace, mainAgent(), act, nil, nil)
	}
}

// arrivingText is the text of KIND's only bubble, which must still be arriving.
func (h *harness) arrivingText(kind streamedKind) string {
	h.t.Helper()
	rows := kind.rows(h)
	if len(rows) != 1 || rows[0].GetUpdate() == nil {
		h.t.Fatalf("%s bubbles = %+v, want exactly one still arriving", kind.name, rows)
	}
	return rows[0].GetUpdate().GetProse().GetProse().GetSource().GetMarkdown()
}

func TestAFragmentIsPlacedWhereItBegins(t *testing.T) {
	tests := []struct {
		name string
		held string
		at   *uint64
		text string
		want string
	}{
		{name: "one that begins at the end is added", held: "hello", at: at(5), text: " world", want: "hello world"},
		{name: "one already covered at the end is dropped", held: "hello world", at: at(5), text: " world", want: "hello world"},
		{name: "one already covered in the middle is dropped", held: "hello world", at: at(2), text: "ll", want: "hello world"},
		{name: "one that begins past the end is not added", held: "hello", at: at(9), text: "ld", want: "hello"},
		{name: "one that begins inside and ends past the end is not added", held: "hello", at: at(3), text: "lo world", want: "hello"},
		{name: "one that states no position is added", held: "hello", text: " world", want: "hello world"},
		{name: "a position counts UTF-8 bytes, not characters", held: "né", at: at(3), text: "e", want: "née"},
		{name: "a position counts UTF-8 bytes, not UTF-16 units", held: "ok 🙂", at: at(7), text: "!", want: "ok 🙂!"},
	}
	for _, kind := range streamedKinds {
		for _, tt := range tests {
			t.Run(kind.name+"/"+tt.name, func(t *testing.T) {
				// Arrange.
				h := newHarness(t)
				h.deliverPrompt("turn-1", "hello")
				h.deliver(kind.start("unit-1", nil), kind.fragment("unit-1", at(0), tt.held))

				// Act.
				h.deliver(kind.fragment("unit-1", tt.at, tt.text))

				// Assert.
				if got := h.arrivingText(kind); got != tt.want {
					t.Fatalf("text = %q, want %q", got, tt.want)
				}
			})
		}
	}
}

func TestAStartSetsTheTextSoFar(t *testing.T) {
	tests := []struct {
		name string
		// held is the text a fragment brought before the start, "" for none.
		held string
		text *string
		want string
	}{
		{name: "on an empty block", text: soFar("hello"), want: "hello"},
		{name: "on a block holding a beginning of it", held: "hel", text: soFar("hello"), want: "hello"},
		{name: "on a block holding the same", held: "hello", text: soFar("hello"), want: "hello"},
		{name: "a shorter one leaves the longer text", held: "hello world", text: soFar("hello"), want: "hello world"},
		{name: "an empty one leaves the text", held: "hello", want: "hello"},
		{name: "one that is no beginning of the text replaces it", held: "world", text: soFar("hello world"), want: "hello world"},
	}
	for _, kind := range streamedKinds {
		for _, tt := range tests {
			t.Run(kind.name+"/"+tt.name, func(t *testing.T) {
				// Arrange.
				h := newHarness(t)
				h.deliverPrompt("turn-1", "hello")
				if tt.held != "" {
					h.deliver(kind.fragment("unit-1", nil, tt.held))
				}

				// Act.
				h.deliver(kind.start("unit-1", tt.text))

				// Assert.
				if got := h.arrivingText(kind); got != tt.want {
					t.Fatalf("text = %q, want %q", got, tt.want)
				}
			})
		}
	}
}

func TestAFragmentGoesOnFromAStartsText(t *testing.T) {
	for _, kind := range streamedKinds {
		t.Run(kind.name, func(t *testing.T) {
			// Arrange: the book was opened in the middle of the block.
			h := newHarness(t)
			h.deliverPrompt("turn-1", "hello")
			h.deliver(kind.start("unit-1", soFar("hello")))

			// Act.
			h.deliver(kind.fragment("unit-1", at(5), " world"))

			// Assert.
			if got := h.arrivingText(kind); got != "hello world" {
				t.Fatalf("text = %q, want the start's text and the fragment after it", got)
			}
		})
	}
}

func TestAStartOfASettledBlockDrawsNothing(t *testing.T) {
	for _, kind := range streamedKinds {
		t.Run(kind.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			h.deliverPrompt("turn-1", "hello")
			h.deliver(kind.settle("unit-1", "hello world"))

			// Act.
			h.deliver(kind.start("unit-1", soFar("hello")))

			// Assert.
			rows := kind.rows(h)
			if len(rows) != 1 || rows[0].GetSuccess().GetProse().GetProse().GetSource().GetMarkdown() != "hello world" {
				t.Fatalf("bubbles = %+v, want the settled whole alone", rows)
			}
		})
	}
}

func TestAGapIsRecordedOnce(t *testing.T) {
	for _, kind := range streamedKinds {
		t.Run(kind.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			h.deliverPrompt("turn-1", "hello")
			h.deliver(kind.fragment("unit-1", at(0), "hello"))

			// Act: every fragment from here on is past the hole.
			h.deliver(kind.fragment("unit-1", at(9), "ld"), kind.fragment("unit-1", at(11), "!"))

			// Assert.
			records := h.recordsAt("error", "daemon.feed.fragment_misplaced")
			if len(records) != 1 || records[0].Context["begins_at"] != uint64(9) || records[0].Context["held_bytes"] != uint64(5) {
				t.Fatalf("ERROR records = %+v, want the gap once, with its position and the length held", records)
			}
			if got := h.arrivingText(kind); got != "hello" {
				t.Fatalf("text = %q, want the bubble left as it was", got)
			}
		})
	}
}

func TestAStartThatFillsTheGapEndsIt(t *testing.T) {
	// Arrange: a gap, and the start that brings the whole text.
	h := newHarness(t)
	kind := streamedKinds[0]
	h.deliverPrompt("turn-1", "hello")
	h.deliver(kind.fragment("unit-1", at(0), "hello"), kind.fragment("unit-1", at(9), "ld"),
		kind.start("unit-1", soFar("hello world")))

	// Act.
	h.deliver(kind.fragment("unit-1", at(20), "again"))

	// Assert.
	if got := len(h.recordsAt("error", "daemon.feed.fragment_misplaced")); got != 2 {
		t.Fatalf("ERROR records = %d, want one for each gap", got)
	}
}

func TestAStartThatFillsNothingLeavesTheGap(t *testing.T) {
	// Arrange: the start says no more of the block than the feed holds.
	h := newHarness(t)
	kind := streamedKinds[0]
	h.deliverPrompt("turn-1", "hello")
	h.deliver(kind.fragment("unit-1", at(0), "hello"), kind.fragment("unit-1", at(9), "ld"),
		kind.start("unit-1", soFar("hello")))

	// Act.
	h.deliver(kind.fragment("unit-1", at(11), "!"))

	// Assert.
	if got := len(h.recordsAt("error", "daemon.feed.fragment_misplaced")); got != 1 {
		t.Fatalf("ERROR records = %d, want the one gap recorded once", got)
	}
}

// TestAfterAGapTheClosingFrameAndAnotherLineAreDrawn: a gap costs its own block's
// text until it closes, and no other line anything.
func TestAfterAGapTheClosingFrameAndAnotherLineAreDrawn(t *testing.T) {
	for _, kind := range streamedKinds {
		t.Run(kind.name, func(t *testing.T) {
			// Arrange: two blocks, the first with a hole in its text.
			h := newHarness(t)
			h.deliverPrompt("turn-1", "hello")
			h.deliver(kind.fragment("unit-1", at(0), "one"), kind.fragment("unit-2", at(0), "two"),
				kind.fragment("unit-1", at(9), "ld"))

			// Act.
			h.deliver(kind.settle("unit-2", "two, whole"), kind.settle("unit-1", "one, whole"))

			// Assert.
			var texts []string
			for _, row := range kind.rows(h) {
				texts = append(texts, row.GetSuccess().GetProse().GetProse().GetSource().GetMarkdown())
			}
			slices.Sort(texts)
			if want := []string{"one, whole", "two, whole"}; !slices.Equal(texts, want) {
				t.Fatalf("settled bubbles = %q, want %q", texts, want)
			}
		})
	}
}

func TestAPagesFragmentWithoutItsTextIsNoError(t *testing.T) {
	// Arrange: a row an older store wrote as a fragment, drawn from a page.
	h := newHarness(t)
	h.deliverPrompt("turn-1", "hello")
	h.resolver.state(testWorkspace).plane = planeHistory

	// Act.
	h.deliver(streamedKinds[0].fragment("unit-1", at(9), "ld"))

	// Assert.
	if got := len(h.recordsAt("error", "daemon.feed.fragment_misplaced")); got != 0 {
		t.Fatalf("ERROR records = %d, want none for a page's row", got)
	}
	if got := len(h.recordsAt("info", "daemon.feed.fragment_without_its_text")); got != 1 {
		t.Fatalf("INFO records = %d, want the row recorded once", got)
	}
}

func TestAnArrivingBubbleCarriesItsTextAndItsPaceWhenAsked(t *testing.T) {
	for _, paced := range []bool{true, false} {
		t.Run(fmt.Sprintf("paced %v", paced), func(t *testing.T) {
			// Arrange: a live block with "hello" in its fold.
			h, _ := newPacedHarness(t)
			r := h.resolver
			s := r.state(testWorkspace)

			// Act.
			update := r.arrivingBubble(s, &proseState{markdown: "hello"}, revealSource{kind: displaystate.RevealKindProse, live: true}, paced).Update

			// Assert.
			if got := update.GetProse().GetProse().GetSource().GetMarkdown(); got != "hello" {
				t.Fatalf("text = %q, want the fold's", got)
			}
			if got := update.GetRevealPace() != nil; got != paced {
				t.Fatalf("carries a pace = %v, want %v", got, paced)
			}
		})
	}
}
