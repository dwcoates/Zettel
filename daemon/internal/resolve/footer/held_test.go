package footer

import (
	"testing"

	"google.golang.org/protobuf/proto"

	frontendv1 "zettel/proto/frontend/v1"
)

// THE FOOTER CARRIES THE MERGE'S RECORD IN EVERY ARM: the word, the paused mark
// and the times are read from it, a running turn's arm included.
func TestTheFooterCarriesTheMergesRecordInEveryArm(t *testing.T) {
	record := &frontendv1.MergeRecord{Merge: &frontendv1.MergeRef{Id: "m1"}, Revision: 3,
		Word: &frontendv1.MergeWord{Text: "testing"}}
	tests := []struct {
		name  string
		facts MergeFacts
		turn  bool
		arm   string
	}{
		{name: "a merge in flight", facts: MergeFacts{State: "merging", Step: StepTesting, Record: record}, arm: "merging"},
		{name: "a merge whose session runs a turn", facts: MergeFacts{State: "merging", Step: StepTesting, Record: record}, turn: true, arm: "working"},
		{name: "a landed merge", facts: MergeFacts{State: "merged", Record: record}, arm: "merged"},
		{name: "a failed merge", facts: MergeFacts{State: "failed", FailedArea: FailedTests, Record: record}, arm: "merge_failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			connected(h)
			if tt.turn {
				h.r.SetTurn(testWS, &TurnStarted{At: instant, Act: ActPrompt})
				h.r.AckTurn(testWS)
			}

			// Act
			h.r.SetMerge(testWS, tt.facts)

			// Assert
			if got := h.status(t); got != tt.arm {
				t.Fatalf("status = %q, want %q", got, tt.arm)
			}
			if got := h.view(t).GetStrip().GetStatus().GetMerge(); !proto.Equal(got, record) {
				t.Fatalf("merge = %v, want the record %v", got, record)
			}
		})
	}
}
