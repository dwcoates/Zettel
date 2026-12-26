package server

import (
	"context"
	"testing"

	"connectrpc.com/connect"

	"zettel/daemon/internal/mergefacts"
	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"
)

// foldMerge sends the reader's fold of ROW.
func foldMerge(t *testing.T, h *harness, row string, closed bool) (*connect.Response[zettelv1.FoldMergeBubbleResponse], error) {
	t.Helper()
	req := &zettelv1.FoldMergeBubbleRequest{Workspace: ref(), Row: &frontendv1.FeedId{Value: row}}
	if closed {
		req.Fold = &zettelv1.FoldMergeBubbleRequest_Close{Close: &zettelv1.FoldMergeBubbleClose{}}
	} else {
		req.Fold = &zettelv1.FoldMergeBubbleRequest_Open{Open: &zettelv1.FoldMergeBubbleOpen{}}
	}
	return h.Client.FoldMergeBubble(context.Background(), connect.NewRequest(req))
}

func TestFoldMergeBubbleRecordsTheReadersFold(t *testing.T) {
	tests := []struct {
		name   string
		closed bool
	}{
		{name: "the reader opened it", closed: false},
		{name: "the reader closed it", closed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.Feed.mergeHeads = map[string]bool{"merge-head": true}

			// Act
			resp, err := foldMerge(t, h, "merge-head", tt.closed)

			// Assert
			if err != nil || resp.Msg.GetSuccess() == nil {
				t.Fatalf("FoldMergeBubble = (%v, %v), want success", resp, err)
			}
			if got, ok := h.Feed.mergeFolds["merge-head"]; !ok || got != tt.closed {
				t.Fatalf("recorded fold = (%v, %v), want folded %v", got, ok, tt.closed)
			}
		})
	}
}

func TestFoldMergeBubbleRefusesARowThatIsNotAMergeBubble(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	resp, err := foldMerge(t, h, "final-1", false)

	// Assert
	if err != nil || resp.Msg.GetError().GetNotAMergeBubble().GetRow().GetValue() != "final-1" {
		t.Fatalf("FoldMergeBubble = (%v, %v), want not_a_merge_bubble echoing final-1", resp, err)
	}
}

func TestFoldMergeBubbleFailsWhenTheStoreFailed(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.Feed.foldOutcome = mergefacts.MergeFoldStoreFailed

	// Act
	resp, err := foldMerge(t, h, "merge-head", true)

	// Assert
	if resp != nil || connect.CodeOf(err) != connect.CodeInternal {
		t.Fatalf("FoldMergeBubble = (%v, %v), want an internal failure", resp, err)
	}
}

func TestFoldMergeBubblePanicsOnAnUnknownOutcome(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.Feed.foldOutcome = mergefacts.MergeFoldOutcome(99)
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("an unknown merge fold outcome was accepted")
		}
	}()

	// Act
	_, _ = h.Server.(*server).FoldMergeBubble(context.Background(), connect.NewRequest(&zettelv1.FoldMergeBubbleRequest{
		Workspace: ref(),
		Row:       &frontendv1.FeedId{Value: "merge-head"},
		Fold:      &zettelv1.FoldMergeBubbleRequest_Close{Close: &zettelv1.FoldMergeBubbleClose{}},
	}))
}

func TestFoldMergeBubbleRefusesARequestWithNoFold(t *testing.T) {
	// Arrange
	h := newHarness(t)
	req := &zettelv1.FoldMergeBubbleRequest{Workspace: ref(), Row: &frontendv1.FeedId{Value: "merge-head"}}

	// Act
	_, err := h.Client.FoldMergeBubble(context.Background(), connect.NewRequest(req))

	// Assert
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("FoldMergeBubble with no fold = %v, want InvalidArgument", err)
	}
}
