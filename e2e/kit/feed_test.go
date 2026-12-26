package kit

import (
	"testing"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
)

// TestEndsTurn pins the one turn-ended match every feed wait and page scan in
// this suite goes through.
func TestEndsTurn(t *testing.T) {
	t.Parallel()
	turn := &conversationv1.TurnId{Value: "t1"}
	ended := &frontendv1.FeedRow_TurnEnded{TurnEnded: &frontendv1.FeedTurnEnded{}}
	cases := []struct {
		name string
		row  *frontendv1.FeedRow
		want bool
	}{
		{"the turn's own ended row", &frontendv1.FeedRow{Turn: turn, Row: ended}, true},
		{"another turn's ended row", &frontendv1.FeedRow{Turn: &conversationv1.TurnId{Value: "t2"}, Row: ended}, false},
		{"the turn's row that is not its end", &frontendv1.FeedRow{Turn: turn}, false},
		{"a row with no turn", &frontendv1.FeedRow{Row: ended}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Act
			got := EndsTurn(turn)(tc.row)
			// Assert
			if got != tc.want {
				t.Fatalf("EndsTurn(t1)(%v) = %v, want %v", tc.row, got, tc.want)
			}
		})
	}
}
