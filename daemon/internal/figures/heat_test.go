package figures

import (
	"testing"

	frontendv1 "zettel/proto/frontend/v1"
)

func TestTokenHeatClassifiesACountIntoItsBand(t *testing.T) {
	tests := []struct {
		name   string
		tokens uint64
		want   frontendv1.TokenHeatBand
	}{
		{name: "nothing is green", tokens: 0, want: frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_GREEN},
		{name: "green through 150k", tokens: 150_000, want: frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_GREEN},
		{name: "yellow past 150k", tokens: 150_001, want: frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_YELLOW},
		{name: "yellow through 250k", tokens: 250_000, want: frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_YELLOW},
		{name: "orange past 250k", tokens: 250_001, want: frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_ORANGE},
		{name: "orange through 400k", tokens: 400_000, want: frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_ORANGE},
		{name: "red past 400k", tokens: 400_001, want: frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_RED},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := TokenHeat(tc.tokens).GetBand()

			// Assert
			if got != tc.want {
				t.Fatalf("TokenHeat(%d) = %v, want %v", tc.tokens, got, tc.want)
			}
		})
	}
}
