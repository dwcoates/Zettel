package wsm

import (
	"bytes"
	"context"
	"testing"

	frontendv1 "zettel/proto/frontend/v1"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

// retiredGate and retiredReload are the cards an earlier build stored.
func retiredGate() *frontendv1.FeedFixGate {
	return &frontendv1.FeedFixGate{
		Head: &frontendv1.FeedFixGateHead{Label: &frontendv1.FeedFixGateLabel{Text: "testing the fix"}, Attempt: 2, MaxAttempts: 4},
		State: &frontendv1.FeedFixGate_Settled{Settled: &frontendv1.FeedMergeTabSettled{StartedAtMs: 1, EndedAtMs: 2,
			Outcome: &frontendv1.FeedMergeTabSettled_Succeeded{Succeeded: &frontendv1.FeedMergeTabSucceeded{}}}},
	}
}

func retiredReload() *frontendv1.FeedHotReload {
	return &frontendv1.FeedHotReload{State: &frontendv1.FeedHotReload_Live{Live: &frontendv1.FeedMergeTabLive{StartedAtMs: 7}}}
}

// retiredCardRow is a stored row whose activity ACT carries retired unit NUM
// holding CARD.
func retiredCardRow(act *frontendv1.FeedTurnActivity, num protowire.Number, card []byte) []byte {
	return marshalledOrPanic(&frontendv1.FeedRow{Row: &frontendv1.FeedRow_Activity{Activity: withRetiredBytes(act, num, card)}})
}

func TestCarryRetiredLandingCard(t *testing.T) {
	tests := []struct {
		name string
		raw  []byte
		want string
	}{
		{"a gate attempt", retiredCardRow(&frontendv1.FeedTurnActivity{}, retiredFixGateTag, marshalledOrPanic(retiredGate())), "testing-2"},
		{"a hot reload", retiredCardRow(&frontendv1.FeedTurnActivity{}, retiredHotReloadTag, marshalledOrPanic(retiredReload())), "reloading-7"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			out, changed, err := CarryRetiredLandingCard(tt.raw)

			// Assert
			if err != nil || !changed {
				t.Fatalf("carry = (%v, %v), want a carried row", changed, err)
			}
			row := &frontendv1.FeedRow{}
			if err := proto.Unmarshal(out, row); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			tabs := row.GetActivity().GetLanding().GetTabs()
			if len(tabs) != 1 || tabs[0].GetId().GetValue() != tt.want || len(row.GetActivity().ProtoReflect().GetUnknown()) != 0 {
				t.Fatalf("row = %v, want a landing of tab %s and no retired field left", row, tt.want)
			}
		})
	}
}

func TestCarryRetiredLandingCardLeavesEveryOtherRowAlone(t *testing.T) {
	tests := []struct {
		name string
		raw  []byte
	}{
		{"another unit", storedHeadRow(&frontendv1.FeedMergeHead{})},
		{"a row that is no activity", marshalledOrPanic(&frontendv1.FeedRow{})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			out, changed, err := CarryRetiredLandingCard(tt.raw)

			// Assert
			if err != nil || changed || string(out) != string(tt.raw) {
				t.Fatalf("carry = (%v, %v), want the row answered as it is", changed, err)
			}
		})
	}
}

func TestCarryRetiredLandingCardRefuses(t *testing.T) {
	today := &frontendv1.FeedTurnActivity{Unit: &frontendv1.FeedTurnActivity_Landing{Landing: &frontendv1.FeedLanding{}}}
	tests := []struct {
		name string
		raw  []byte
	}{
		{"a card beside another unit", retiredCardRow(today, retiredFixGateTag, marshalledOrPanic(retiredGate()))},
		{"a gate that does not decode", retiredCardRow(&frontendv1.FeedTurnActivity{}, retiredFixGateTag, []byte{0xff})},
		{"a hot reload that does not decode", retiredCardRow(&frontendv1.FeedTurnActivity{}, retiredHotReloadTag, []byte{0xff})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, changed, err := CarryRetiredLandingCard(tt.raw)

			// Assert
			if err == nil || changed {
				t.Fatalf("carry = (%v, %v), want an error and nothing carried", changed, err)
			}
		})
	}
}

// storedCard writes a retired gate card at row GATE of WS into PATH, as a build
// from before layout 274 stored it, and answers its bytes.
func storedCard(t *testing.T, path string, ws WorkspaceID) []byte {
	t.Helper()
	card := retiredCardRow(&frontendv1.FeedTurnActivity{}, retiredFixGateTag, marshalledOrPanic(retiredGate()))
	execRaw(t, path, `INSERT INTO durable_feed_rows (workspace_id, row_id, plane, order_key, row) VALUES (?, 'gate', 2, '2a', ?)`, ws, card)
	return card
}

func TestTheStepsLeaveAStoredLandingCardForTheOlderBuild(t *testing.T) {
	// Arrange
	path := fixtureAt(t, landingLayout-1)
	card := storedCard(t, path, "ws")

	// Act
	handle, err := Open(context.Background(), path, WithUnsyncedWrites())
	if err != nil {
		t.Fatalf("Open on a layout-%d database: %v", landingLayout-1, err)
	}
	defer handle.Close()

	// Assert
	if got := rawScalar[[]byte](t, path, `SELECT row FROM durable_feed_rows WHERE row_id = 'gate'`); !bytes.Equal(got, card) {
		t.Fatal("a step rewrote the stored card, which an older build may still read")
	}
	if err := handle.MoveRetiredLandingCards(context.Background()); err == nil {
		t.Fatal("the cards were moved before the file was this build's alone")
	}
}

func TestMoveRetiredLandingCardsCarriesEveryCardAndLeavesTheRest(t *testing.T) {
	// Arrange
	s, log := fileStore(t)
	ws := testWorkspace(t, s)
	storedCard(t, s.path, ws.ID)
	plain := storedHeadRow(&frontendv1.FeedMergeHead{})
	execRaw(t, s.path, `INSERT INTO durable_feed_rows (workspace_id, row_id, plane, order_key, row) VALUES (?, 'plain', 2, '2b', ?)`, ws.ID, plain)

	// Act
	err := s.MoveRetiredLandingCards(context.Background())

	// Assert
	if err != nil {
		t.Fatalf("MoveRetiredLandingCards: %v", err)
	}
	row := &frontendv1.FeedRow{}
	if err := proto.Unmarshal(rawScalar[[]byte](t, s.path, `SELECT row FROM durable_feed_rows WHERE row_id = 'gate' AND order_key = '2a'`), row); err != nil || row.GetActivity().GetLanding() == nil {
		t.Fatalf("row = %v (%v), want it stored as a landing under its own id and key", row, err)
	}
	if got := rawScalar[[]byte](t, s.path, `SELECT row FROM durable_feed_rows WHERE row_id = 'plain'`); !bytes.Equal(got, plain) {
		t.Fatal("the row that is no card was rewritten, want it left byte for byte")
	}
	if record, ok := recordFor(log, "daemon.wsm.move_retired_landing_cards", "info", "moved every stored feed row to its newer form"); !ok || record.Context["moved"] != 1 || record.Context["rows"] != 2 {
		t.Fatalf("records = %v, want the finished move recorded with 1 of 2 rows", log.Records())
	}
}

func TestMoveRetiredLandingCardsLeavesACardThatDoesNotDecode(t *testing.T) {
	// Arrange
	s, log := fileStore(t)
	ws := testWorkspace(t, s)
	bad := retiredCardRow(&frontendv1.FeedTurnActivity{}, retiredFixGateTag, []byte{0xff})
	execRaw(t, s.path, `INSERT INTO durable_feed_rows (workspace_id, row_id, plane, order_key, row) VALUES (?, 'bad', 2, '2a', ?)`, ws.ID, bad)

	// Act
	err := s.MoveRetiredLandingCards(context.Background())

	// Assert
	if err != nil {
		t.Fatalf("MoveRetiredLandingCards = %v, want the pass to go on past a refused row", err)
	}
	if got := rawScalar[[]byte](t, s.path, `SELECT row FROM durable_feed_rows WHERE row_id = 'bad'`); !bytes.Equal(got, bad) {
		t.Fatal("the refused card was rewritten, want it left as it is")
	}
	if _, ok := recordFor(log, "daemon.wsm.move_retired_landing_cards", "error", "a stored feed row could not be moved and is left as it is"); !ok {
		t.Fatalf("records = %v, want the refusal recorded at ERROR", log.Records())
	}
}
