package feed

import (
	"context"
	"testing"

	"google.golang.org/protobuf/proto"

	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
)

// firstTextAt is when the shim received the text, in these tests.
const firstTextAt = int64(1_700_000_000_123)

// prose is one live response fragment, stamped with a first text's receipt
// instant when AT is not zero.
func (h *harness) prose(text string, at int64) {
	h.t.Helper()
	update := &conversationv1.AgentResponseUpdate{NewMarkdown: text}
	if at != 0 {
		update.FirstTextReceivedAtUnixMs = proto.Int64(at)
	}
	h.resolver.OnActivity(testWorkspace, mainAgent(), responseFrame("unit-1", update, nil), nil, nil)
}

// openTail opens the root feed's tail from its present end.
func openTail(t *testing.T, h *harness) <-chan Publication {
	t.Helper()
	_, token := h.openPage(rootFeed(), "reader-1")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	tail, err := h.resolver.Tail(ctx, testWorkspace, rootFeed(), token)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	pubs, _ := tail.Publications(ctx)
	return pubs
}

func TestTheFirstTextsInstantReachesAnOpenTailOnceBesideItsRow(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.prose("", 0)
	pubs := openTail(t, h)

	// Act.
	h.prose("Hello", firstTextAt)
	h.prose(", world", 0)

	// Assert.
	first, second := <-pubs, <-pubs
	if first.FirstTextReceivedAtMs != firstTextAt || first.Row.GetId().GetValue() != activityRowID(rootFeed(), "unit-1") {
		t.Fatalf("first publication = %+v, want unit-1's row with the receipt instant", first)
	}
	if second.Row == nil || second.FirstTextReceivedAtMs != 0 {
		t.Fatalf("second publication = %+v, want the grown row with no instant", second)
	}
}

func TestATailReplayingTheLogIsHandedNoFirstTextInstant(t *testing.T) {
	// Arrange: the text is drawn after the page is read and before its tail
	// opens, so the tail replays it.
	h := newHarness(t)
	h.prose("", 0)
	_, token := h.openPage(rootFeed(), "reader-1")
	h.prose("Hello", firstTextAt)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Act.
	tail, err := h.resolver.Tail(ctx, testWorkspace, rootFeed(), token)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	pubs, _ := tail.Publications(ctx)
	replayed := <-pubs

	// Assert.
	if replayed.Row == nil || replayed.FirstTextReceivedAtMs != 0 {
		t.Fatalf("replayed = %+v, want the row with no instant", replayed)
	}
}

func TestAQuietFeedReleasesAFirstTextUntimed(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	gate := h.quietGate()
	h.prose("", 0)
	pubs := openTail(t, h)
	gate.Set(true)
	h.prose("Hello", firstTextAt)

	// Act.
	gate.Set(false)
	released := <-pubs

	// Assert.
	if released.Row == nil || released.FirstTextReceivedAtMs != 0 {
		t.Fatalf("released = %+v, want the held row with no instant: nobody was watching when it came", released)
	}
}

func TestAReplayedFragmentKeepsNoFirstTextInstant(t *testing.T) {
	// Arrange: a fold drawing history rather than the live plane.
	s := &wsState{plane: planeHistory}
	response := &conversationv1.AgentResponse{Result: &conversationv1.AgentResponse_Update{
		Update: &conversationv1.AgentResponseUpdate{NewMarkdown: "Hello", FirstTextReceivedAtUnixMs: proto.Int64(firstTextAt)},
	}}
	row := &frontendv1.FeedId{Value: "row-1"}

	// Act.
	s.noteFirstText(row, response)

	// Assert.
	if got := s.takeFirstText(row); got != 0 {
		t.Fatalf("instant = %d, want none on a replay", got)
	}
}

func TestAnUnpublishedFirstTextIsForgotten(t *testing.T) {
	// Arrange: a fragment that adds nothing to its row carries an instant, and
	// the unchanged row is not published.
	h := newHarness(t)
	h.prose("Hello", 0)
	pubs := openTail(t, h)
	h.prose("", firstTextAt)

	// Act.
	h.prose(", world", 0)

	// Assert.
	if grown := <-pubs; grown.Row == nil || grown.FirstTextReceivedAtMs != 0 {
		t.Fatalf("publication = %+v, want the grown row with no instant of a fragment before it", grown)
	}
}
