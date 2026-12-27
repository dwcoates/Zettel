package wsm

import (
	"context"
	"database/sql"
	"fmt"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"

	"zettel/daemon/internal/figures"
	"zettel/logging/logsite"
	frontendv1 "zettel/proto/frontend/v1"
	"zettel/shared/dlog"
)

// LAYOUT 283 GIVES EVERY STORED TOKEN FIGURE ITS HEAT BAND. A token figure was
// colored by a point on a blended gradient (frontend.v1.TokenHeat.position, 1)
// until 2026-12-27 (a8f7a74c09), when the daemon's band replaced it
// (TokenHeat.band, 2) with no step for the rows already written. The resolver
// refused each stored response still carrying a position (daemon.feed.durable,
// 43 rows at that deploy's boot). A position of 0 is not encoded at all, so
// such a row passes the restore with no band, which the webapp refuses: a heat
// with no band is given one whether or not its position is there.
//
// THE BAND COMES FROM THE FIGURE'S OWN TEXT, through the one heat rule
// (figures.TokenHeat). The retired position cannot say it: it held every count
// from 100,000 tokens up at 1, and three bands begin above that.
//
// IT IS ADDITIVE: the build before it reads the band as this one does.

// retiredHeatPositionTag is the retired TokenHeat.position.
const retiredHeatPositionTag protowire.Number = 1

// bandStoredTokenHeatRows is layout 283's row rewrite.
func bandStoredTokenHeatRows(ctx context.Context, tx *sql.Tx, log dlog.Logger) error {
	return rewriteDurableRows(ctx, tx, log, logsite.Msg("gave the stored token figures their heat band"), bandStoredTokenHeat)
}

// bandStoredTokenHeat re-encodes one stored frontend.v1.FeedRow whose response
// figure or hover figure carries a heat with no band, and reports whether it
// did.
func bandStoredTokenHeat(raw []byte) ([]byte, bool, error) {
	return editFeedRow(raw, func(row *frontendv1.FeedRow) (bool, error) {
		return walkMessages(row.ProtoReflect(), func(m protoreflect.Message) (bool, error) {
			switch figure := m.Interface().(type) {
			case *frontendv1.FeedResponseUsageStamp:
				return bandHeat(figure.GetHeat(), figure.GetText())
			case *frontendv1.FeedHoverStampTokens:
				return bandHeat(figure.GetHeat(), figure.GetText())
			}
			return false, nil
		})
	})
}

// bandHeat gives HEAT, the color of the figure TEXT, its band and drops its
// retired position, and reports whether it did. An absent heat and a banded one
// are left alone. A band beside a position is refused: no build wrote both.
// An empty TEXT is a response that stated no usage, which counts nothing.
func bandHeat(heat *frontendv1.TokenHeat, text string) (bool, error) {
	if heat == nil {
		return false, nil
	}
	positioned, err := dropUnknown(heat.ProtoReflect(), retiredHeatPositionTag)
	if err != nil {
		return false, err
	}
	if heat.GetBand() != frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_UNSPECIFIED {
		if positioned {
			return false, fmt.Errorf("the token heat of figure %q carries both its retired position and a band", text)
		}
		return false, nil
	}
	var count uint64
	if text != "" {
		if count, err = figures.ParseTokens(text); err != nil {
			return false, err
		}
	}
	heat.Band = figures.TokenHeat(count).GetBand()
	return true, nil
}
