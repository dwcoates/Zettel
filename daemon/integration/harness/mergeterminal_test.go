package harness

import (
	"testing"

	frontendv1 "zettel/proto/frontend/v1"
)

func TestIsMergeTerminalReadsALandingOrAnErrorAndNothingElse(t *testing.T) {
	tests := []struct {
		name string
		row  *frontendv1.FeedRow
		want bool
	}{
		{name: "landed", row: &frontendv1.FeedRow{Row: &frontendv1.FeedRow_Activity{Activity: &frontendv1.FeedTurnActivity{
			Unit: &frontendv1.FeedTurnActivity_Merge{Merge: &frontendv1.FeedMerge{Result: &frontendv1.FeedMerge_Success{Success: &frontendv1.FeedMergeSuccess{}}}}}}}, want: true},
		{name: "errored", row: &frontendv1.FeedRow{Row: &frontendv1.FeedRow_Activity{Activity: &frontendv1.FeedTurnActivity{
			Unit: &frontendv1.FeedTurnActivity_Merge{Merge: &frontendv1.FeedMerge{Result: &frontendv1.FeedMerge_Error{Error: &frontendv1.FeedMergeError{}}}}}}}, want: true},
		{name: "running", row: &frontendv1.FeedRow{Row: &frontendv1.FeedRow_Activity{Activity: &frontendv1.FeedTurnActivity{
			Unit: &frontendv1.FeedTurnActivity_Merge{Merge: &frontendv1.FeedMerge{}}}}}, want: false},
		{name: "no merge", row: &frontendv1.FeedRow{}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act / Assert.
			if got := IsMergeTerminal(tt.row); got != tt.want {
				t.Fatalf("IsMergeTerminal = %v, want %v", got, tt.want)
			}
		})
	}
}
