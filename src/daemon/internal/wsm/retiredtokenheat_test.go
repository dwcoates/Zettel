package wsm

import (
	"bytes"
	"context"
	"math"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	frontendv1 "zettel/proto/frontend/v1"
)

// positionedHeat is a heat as a build before layout 283 stored it: its position
// alone, which is not encoded at 0.
func positionedHeat(position float64) *frontendv1.TokenHeat {
	heat := &frontendv1.TokenHeat{}
	if position != 0 {
		heat.ProtoReflect().SetUnknown(protowire.AppendFixed64(
			protowire.AppendTag(nil, retiredHeatPositionTag, protowire.Fixed64Type), math.Float64bits(position)))
	}
	return heat
}

// bandedHeat is a heat of today's.
func bandedHeat(band frontendv1.TokenHeatBand) *frontendv1.TokenHeat {
	return &frontendv1.TokenHeat{Band: band}
}

// figureRow is a stored response whose corner and hover both draw TEXT in
// HEAT's color.
func figureRow(text string, heat *frontendv1.TokenHeat) []byte {
	return marshalledOrPanic(&frontendv1.FeedRow{
		Row: &frontendv1.FeedRow_Activity{Activity: &frontendv1.FeedTurnActivity{
			Unit: &frontendv1.FeedTurnActivity_Response{Response: &frontendv1.FeedResponse{
				Usage: &frontendv1.FeedResponseUsageStamp{Text: text, Heat: heat},
			}},
		}},
		Hover: &frontendv1.FeedHoverStamp{Tokens: &frontendv1.FeedHoverStampTokens{Text: text, Heat: heat}},
	})
}

func TestBandStoredTokenHeat(t *testing.T) {
	const (
		green  = frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_GREEN
		yellow = frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_YELLOW
		orange = frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_ORANGE
		red    = frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_RED
	)
	tests := []struct {
		name     string
		text     string
		position float64
		want     frontendv1.TokenHeatBand
	}{
		{name: "a small figure is green", text: "2.1k", position: 0.023, want: green},
		{name: "a figure the old gradient held at red is green", text: "120k", position: 1, want: green},
		{name: "a figure over 150,000 is yellow", text: "182.4k", position: 1, want: yellow},
		{name: "a figure over 250,000 is orange", text: "300k", position: 1, want: orange},
		{name: "a figure over 400,000 is red", text: "1.2M", position: 1, want: red},
		{name: "a zero figure, whose position was never encoded, is green", text: "0", want: green},
		{name: "a response that stated no usage is green", text: "", want: green},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			raw := figureRow(tt.text, positionedHeat(tt.position))

			// Act
			out, changed, err := bandStoredTokenHeat(raw)

			// Assert: the row is byte for byte the one today's build writes.
			if err != nil || !changed {
				t.Fatalf("band = (%v, %v), want a rewritten row", changed, err)
			}
			if want := figureRow(tt.text, bandedHeat(tt.want)); !bytes.Equal(out, want) {
				t.Fatalf("rewritten row = %x, want today's row %x", out, want)
			}
		})
	}
}

func TestBandStoredTokenHeatLeavesTheseRowsAlone(t *testing.T) {
	tests := []struct {
		name string
		raw  []byte
	}{
		{name: "a banded figure", raw: figureRow("2.1k", bandedHeat(frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_GREEN))},
		{name: "a figure with no heat", raw: figureRow("2.1k", nil)},
		{name: "a row with no figure", raw: storedChildRow(todaysChild())},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			out, changed, err := bandStoredTokenHeat(tt.raw)

			// Assert
			if err != nil || changed || !bytes.Equal(out, tt.raw) {
				t.Fatalf("band = (%v, %v), want the row answered as it is", changed, err)
			}
		})
	}
}

func TestBandStoredTokenHeatRefusesARowItCannotRead(t *testing.T) {
	both := positionedHeat(1)
	both.Band = frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_RED
	tests := []struct {
		name string
		raw  []byte
	}{
		{name: "a row that does not decode", raw: []byte{0xff, 0xff}},
		{name: "a figure that states no count", raw: figureRow("many", positionedHeat(1))},
		{name: "a heat with both its position and a band", raw: figureRow("2.1k", both)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, changed, err := bandStoredTokenHeat(tt.raw)

			// Assert
			if err == nil || changed {
				t.Fatalf("band = (%v, %v), want an error and nothing rewritten", changed, err)
			}
		})
	}
}

func TestTheTokenHeatStepBandsTheStoredFigures(t *testing.T) {
	// Arrange -- a layout-282 file holding a figure on the retired gradient.
	path := fixtureAt(t, 282)
	withStepsThrough(t, 283)
	execRaw(t, path, `INSERT INTO durable_feed_rows (workspace_id, row_id, plane, order_key, row) VALUES ('ws-1', 'figure', 0, 'k1', ?)`,
		figureRow("2.1k", positionedHeat(0.023)))

	// Act
	handle, err := Open(context.Background(), path, WithUnsyncedWrites())
	if err != nil {
		t.Fatalf("Open on a layout-282 database: %v", err)
	}
	defer handle.Close()

	// Assert
	row := &frontendv1.FeedRow{}
	if err := proto.Unmarshal(scalar[[]byte](t, handle.(*store), `SELECT row FROM durable_feed_rows WHERE row_id = 'figure'`), row); err != nil {
		t.Fatal(err)
	}
	usage := row.GetActivity().GetResponse().GetUsage()
	if unknownAnywhere(t, row) || usage.GetHeat().GetBand() != frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_GREEN {
		t.Fatalf("the stored figure = %v, want its green band and no retired field", row)
	}
}
