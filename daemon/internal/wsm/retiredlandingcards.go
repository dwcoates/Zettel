package wsm

import (
	"context"
	"database/sql"
	"fmt"

	frontendv1 "zettel/proto/frontend/v1"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/leadlanding"
)

// THE STORED GATE AND HOT-RELOAD CARDS ARE CARRIED INTO LANDINGS. A
// merge queue lead's gate attempts and its deploy's hot reload were each a
// bubble of their own, `fix_gate` (13) and `hot_reload` (14), until one bubble
// drew a landing whole (owner ruling, 2026-12-25): FeedTurnActivity reserves
// both, and each stored one becomes a landing of that one tab, under its own
// row id, where it stood.
//
// NO STORED CARD IS CARRIED WHILE A BUILD FROM BEFORE LAYOUT 274 CAN READ THE
// FILE: that build has no descriptor for a landing and refuses the row. They
// are carried in the background once none can (alone.go, rowmove.go), and this
// build carries a stored card as it reads the row too (DecodeDurableFeedRow), so
// it draws every one until then.

// landingLayout is the first layout whose builds draw a landing.
const landingLayout = 274

// The retired activity units this step carries.
const (
	retiredFixGateTag   protowire.Number = 13 // FeedTurnActivity.fix_gate
	retiredHotReloadTag protowire.Number = 14 // FeedTurnActivity.hot_reload
)

// MoveRetiredLandingCards carries every stored gate and hot-reload card into a
// landing. Every other row is left byte for byte. It is asked for once this
// handle's daemon is alone on the file (Alone), and does nothing when an
// earlier start finished it.
func (s *store) MoveRetiredLandingCards(ctx context.Context) error {
	return s.moveDurableRows(ctx, "daemon.wsm.move_retired_landing_cards", landingLayout, moveLandingCardRow)
}

// moveLandingCardRow is what the move does to one stored row: carries a
// retired card, which writes nothing beside the row, and leaves every other.
func moveLandingCardRow(_ durableRowKey, raw []byte) (rowMove, error) {
	row, changed, err := CarryRetiredLandingCard(raw)
	if err != nil || !changed {
		return rowMove{}, err
	}
	return rowMove{changed: true, row: row, size: len(row), beside: func(context.Context, *sql.Tx) error { return nil }}, nil
}

// CarryRetiredLandingCard re-encodes one stored frontend.v1.FeedRow carrying a
// retired gate or hot-reload card as a landing of that one tab, and reports
// whether it did. Every other row is answered as it is. A card beside another
// unit, or one that does not decode, is an error: no build wrote either.
func CarryRetiredLandingCard(raw []byte) ([]byte, bool, error) {
	return editFeedRow(raw, func(row *frontendv1.FeedRow) (bool, error) {
		act := row.GetActivity()
		if act == nil {
			return false, nil
		}
		carry := func(num protowire.Number, card proto.Message, of func() *frontendv1.FeedLanding) (bool, error) {
			return carryUnknown(act.ProtoReflect(), num, act.GetUnit() != nil, func(v []byte) error {
				if err := proto.Unmarshal(v, card); err != nil {
					return fmt.Errorf("a retired %s does not decode: %w", card.ProtoReflect().Descriptor().FullName(), err)
				}
				act.Unit = &frontendv1.FeedTurnActivity_Landing{Landing: of()}
				return nil
			})
		}
		gate, reload := &frontendv1.FeedFixGate{}, &frontendv1.FeedHotReload{}
		if changed, err := carry(retiredFixGateTag, gate, func() *frontendv1.FeedLanding { return leadlanding.OfRetiredGate(gate) }); err != nil || changed {
			return changed, err
		}
		return carry(retiredHotReloadTag, reload, func() *frontendv1.FeedLanding { return leadlanding.OfRetiredReload(reload) })
	})
}
