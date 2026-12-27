package wsm

import (
	"bytes"
	"testing"

	"google.golang.org/protobuf/proto"

	frontendv1 "zettel/proto/frontend/v1"
)

// mergeHeadRow is a stored merge bubble with HEAD.
func mergeHeadRow(head *frontendv1.FeedMergeHead) []byte {
	return marshalledOrPanic(&frontendv1.FeedRow{Row: &frontendv1.FeedRow_Activity{Activity: &frontendv1.FeedTurnActivity{
		Unit: &frontendv1.FeedTurnActivity_Merge{Merge: &frontendv1.FeedMerge{Head: head}}}}})
}

// foldedHead is a merge head as a build that still wrote its fold stored it.
func foldedHead() *frontendv1.FeedMergeHead {
	head := todaysHead()
	withRetiredBytes(head, retiredHeadFoldTag, []byte{0x08, 0x01, 0x12, 0x00})
	return head
}

func todaysHead() *frontendv1.FeedMergeHead {
	return &frontendv1.FeedMergeHead{Runtime: &frontendv1.FeedMergeRuntime{StartedAtMs: 1000}}
}

func TestDecodeDurableFeedRowDropsAMergeHeadsRetiredFold(t *testing.T) {
	// Act
	row, raw, err := DecodeDurableFeedRow(mergeHeadRow(foldedHead()))

	// Assert: the row and its bytes are the ones today's build writes.
	if err != nil {
		t.Fatalf("DecodeDurableFeedRow: %v", err)
	}
	if want := mergeHeadRow(todaysHead()); !bytes.Equal(raw, want) || !proto.Equal(row.GetActivity().GetMerge().GetHead(), todaysHead()) {
		t.Fatalf("row = %v (%x), want its head with no fold (%x)", row, raw, want)
	}
}

func TestDropRetiredMergeFoldLeavesTheseRowsAlone(t *testing.T) {
	tests := []struct {
		name string
		raw  []byte
	}{
		{name: "a merge head with no fold", raw: mergeHeadRow(todaysHead())},
		{name: "a merge with no head", raw: mergeHeadRow(nil)},
		{name: "a row that is no merge", raw: storedChildRow(todaysChild())},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			out, changed, err := dropRetiredMergeFold(tt.raw)

			// Assert
			if err != nil || changed || !bytes.Equal(out, tt.raw) {
				t.Fatalf("drop = (%v, %v), want the row answered as it is", changed, err)
			}
		})
	}
}

func TestDropRetiredMergeFoldRefusesARowThatDoesNotDecode(t *testing.T) {
	// Act
	_, changed, err := dropRetiredMergeFold([]byte{0xff, 0xff})

	// Assert
	if err == nil || changed {
		t.Fatalf("drop = (%v, %v), want an error and nothing dropped", changed, err)
	}
}
