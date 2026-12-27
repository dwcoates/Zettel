package wsm

import (
	"bytes"
	"context"
	"slices"
	"testing"

	"zettel/daemon/internal/feedid"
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

// storedLanding is the landing ROW carries in its stored form, which must be all
// its activity carries.
func storedLanding(t *testing.T, row *frontendv1.FeedRow) *frontendv1.FeedLanding {
	t.Helper()
	unknown := row.GetActivity().ProtoReflect().GetUnknown()
	num, _, n := protowire.ConsumeTag(unknown)
	if n < 0 || num != retiredLandingTag {
		t.Fatalf("row = %v, want a stored landing", row)
	}
	raw, m := protowire.ConsumeBytes(unknown[n:])
	if m < 0 || n+m != len(unknown) {
		t.Fatalf("row = %v, want a stored landing and no retired field left", row)
	}
	l := &frontendv1.FeedLanding{}
	if err := proto.Unmarshal(raw, l); err != nil {
		t.Fatal(err)
	}
	return l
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
			tabs := storedLanding(t, row).GetTabs()
			if len(tabs) != 1 || tabs[0].GetId().GetValue() != tt.want {
				t.Fatalf("row = %v, want a stored landing of tab %s", row, tt.want)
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
	today := &frontendv1.FeedTurnActivity{Unit: &frontendv1.FeedTurnActivity_Merge{Merge: &frontendv1.FeedMerge{}}}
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
	if err := handle.MoveStoredRows(context.Background()); err == nil {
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
	if err := proto.Unmarshal(rawScalar[[]byte](t, s.path, `SELECT row FROM durable_feed_rows WHERE row_id = 'gate' AND order_key = '2a'`), row); err != nil {
		t.Fatalf("row = %v (%v), want it stored under its own id and key", row, err)
	}
	storedLanding(t, row)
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

// storedLandingRow is a stored row of the landing begun at 1000 carrying L.
func storedLandingRow(l []byte) []byte {
	id := feedid.Encode(feedid.Ref{WS: "ws", Feed: feedid.Feed{Root: true}, Row: feedid.RowKey{Kind: feedid.KindLanding, ID: "1000"}})
	return marshalledOrPanic(&frontendv1.FeedRow{Id: id, Row: &frontendv1.FeedRow_Activity{
		Activity: withRetiredBytes(&frontendv1.FeedTurnActivity{}, retiredLandingTag, l)}})
}

// gatePhase is a stored landing's gate that settled from STARTED to ENDED, failed with
// FAILURE when it is not empty.
func gatePhase(started, ended int64, failure string) *frontendv1.FeedLandingTab {
	return &frontendv1.FeedLandingTab{Phase: &frontendv1.FeedLandingTab_Testing{Testing: &frontendv1.FeedFixGate{
		State: &frontendv1.FeedFixGate_Settled{Settled: settledSpan(started, ended, failure)}}}}
}

func settledSpan(started, ended int64, failure string) *frontendv1.FeedMergeTabSettled {
	st := &frontendv1.FeedMergeTabSettled{StartedAtMs: started, EndedAtMs: ended,
		Outcome: &frontendv1.FeedMergeTabSettled_Succeeded{Succeeded: &frontendv1.FeedMergeTabSucceeded{}}}
	if failure != "" {
		st.Outcome = &frontendv1.FeedMergeTabSettled_Failed{Failed: &frontendv1.FeedMergeTabFailed{Summary: failure}}
	}
	return st
}

func TestAStoredLandingReadsAsTheMergeBubbleOfItsPhases(t *testing.T) {
	reload := &frontendv1.FeedLandingTab{Phase: &frontendv1.FeedLandingTab_Reloading{Reloading: &frontendv1.FeedHotReload{
		State: &frontendv1.FeedHotReload_Settled{Settled: settledSpan(5000, 6000, "")}}}}
	tests := []struct {
		name    string
		landing *frontendv1.FeedLanding
		steps   []string
		word    string
	}{
		{name: "landed after a failed gate", landing: &frontendv1.FeedLanding{
			State: &frontendv1.FeedLanding_Settled{Settled: settledSpan(1000, 6000, "")},
			Tabs:  []*frontendv1.FeedLandingTab{gatePhase(1000, 2000, "red"), gatePhase(3000, 4000, ""), reload}},
			steps: []string{"testing", "fixing tests", "testing", "committing", "deploying"}, word: "merged"},
		{name: "given up at its gate", landing: &frontendv1.FeedLanding{
			State: &frontendv1.FeedLanding_Settled{Settled: settledSpan(1000, 2000, "red")},
			Tabs:  []*frontendv1.FeedLandingTab{gatePhase(1000, 2000, "red")}},
			steps: []string{"testing"}, word: "merge failed"},
		{name: "still under way as it was stored", landing: &frontendv1.FeedLanding{
			State: &frontendv1.FeedLanding_Live{Live: &frontendv1.FeedMergeTabLive{StartedAtMs: 1000}},
			Tabs:  []*frontendv1.FeedLandingTab{gatePhase(1000, 2000, "")}},
			steps: []string{"testing", "committing"}, word: "abandoned"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			row, _, err := DecodeDurableFeedRow(storedLandingRow(marshalledOrPanic(tt.landing)))

			// Assert
			if err != nil {
				t.Fatalf("DecodeDurableFeedRow: %v", err)
			}
			merge := row.GetActivity().GetMerge()
			var steps []string
			for _, tab := range merge.GetHead().GetRecord().GetTabs() {
				for _, step := range tab.GetSteps() {
					steps = append(steps, step.GetWord().GetText())
				}
			}
			if !slices.Equal(steps, tt.steps) || merge.GetHead().GetRecord().GetWord().GetText() != tt.word || merge.GetResult() == nil || merge.GetUpdate() != nil {
				t.Fatalf("merge = %v, want steps %v, %s", merge, tt.steps, tt.word)
			}
		})
	}
}

func TestCarryRetiredLandingRefuses(t *testing.T) {
	good := marshalledOrPanic(&frontendv1.FeedLanding{})
	tests := []struct {
		name string
		raw  []byte
	}{
		{"a landing that does not decode", storedLandingRow([]byte{0xff})},
		{"a landing whose row names no address", retiredCardRow(&frontendv1.FeedTurnActivity{}, retiredLandingTag, good)},
		{"a landing beside another unit", retiredCardRow(&frontendv1.FeedTurnActivity{Unit: &frontendv1.FeedTurnActivity_Merge{Merge: &frontendv1.FeedMerge{}}}, retiredLandingTag, good)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, changed, err := CarryRetiredLanding(tt.raw)

			// Assert
			if err == nil || changed {
				t.Fatalf("carry = (%v, %v), want an error and nothing carried", changed, err)
			}
		})
	}
}
