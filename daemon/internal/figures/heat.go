package figures

import frontendv1 "zettel/proto/frontend/v1"

// The largest token count of each band below red (owner, 2026-12-27).
const (
	tokenHeatGreenMax  uint64 = 150_000
	tokenHeatYellowMax uint64 = 250_000
	tokenHeatOrangeMax uint64 = 400_000
)

// TokenHeat is the color of a token count. THE ONE RULE, daemon-wide: every
// surface that draws a token count takes its color from here
// (frontend.v1 TokenHeat).
func TokenHeat(tokens uint64) *frontendv1.TokenHeat {
	band := frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_RED
	switch {
	case tokens <= tokenHeatGreenMax:
		band = frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_GREEN
	case tokens <= tokenHeatYellowMax:
		band = frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_YELLOW
	case tokens <= tokenHeatOrangeMax:
		band = frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_ORANGE
	}
	return &frontendv1.TokenHeat{Band: band}
}
