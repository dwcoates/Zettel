package wsm

import (
	"bytes"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	frontendv1 "zettel/proto/frontend/v1"
)

func TestDropRetiredMergeStages(t *testing.T) {
	head := func(update *frontendv1.FeedMergeUpdate) *frontendv1.FeedRow {
		return &frontendv1.FeedRow{Row: &frontendv1.FeedRow_Activity{Activity: &frontendv1.FeedTurnActivity{
			Unit: &frontendv1.FeedTurnActivity_Merge{Merge: &frontendv1.FeedMerge{
				Result: &frontendv1.FeedMerge_Update{Update: update},
			}},
		}}}
	}
	tests := []struct {
		name    string
		retired []protowire.Number
		changed bool
	}{
		{name: "a paused badge is dropped", retired: []protowire.Number{retiredUpdatePausedTag}, changed: true},
		{name: "a waiting stage is dropped", retired: []protowire.Number{retiredUpdateWaitingTag}, changed: true},
		{name: "a merging stage and its badge are dropped", retired: []protowire.Number{retiredUpdateMergingTag, retiredUpdatePausedTag}, changed: true},
		{name: "a current head is left alone"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a head whose live arm holds the retired empty messages.
			update := &frontendv1.FeedMergeUpdate{}
			var unknown []byte
			for _, num := range tt.retired {
				unknown = protowire.AppendBytes(protowire.AppendTag(unknown, num, protowire.BytesType), nil)
			}
			update.ProtoReflect().SetUnknown(unknown)
			raw := marshalled(t, head(update))

			// Act
			out, changed, err := dropRetiredMergeStages(raw)

			// Assert
			if err != nil || changed != tt.changed {
				t.Fatalf("dropRetiredMergeStages = changed %v, %v; want changed %v", changed, err, tt.changed)
			}
			if !tt.changed && !bytes.Equal(out, raw) {
				t.Fatal("an untouched row was re-encoded")
			}
			got := &frontendv1.FeedRow{}
			if err := proto.Unmarshal(out, got); err != nil {
				t.Fatal(err)
			}
			live := got.GetActivity().GetMerge().GetUpdate()
			if live == nil || len(live.ProtoReflect().GetUnknown()) != 0 {
				t.Fatalf("head = %v, want its live arm with no retired field", got)
			}
		})
	}
}
