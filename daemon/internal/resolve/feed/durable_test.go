package feed

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/state/displaystate"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/commandcatalog/catalogtest"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/feedorder"
	"zettel/daemon/internal/ids"
)

// fakeDurableRows is an in-memory durable row record, shared between the
// resolvers that stand for two daemons.
type fakeDurableRows struct {
	mu   sync.Mutex
	rows map[ids.WorkspaceID]map[string]displaystate.DurableFeedRow
	// putErr, readErr and clearErr fail their call when set.
	putErr, readErr, clearErr error
	cleared                   []ids.WorkspaceID
	// holds answers every put as a read-only handle does: held, not recorded.
	holds bool
	// puts counts the puts asked for, refused and held ones included.
	puts int
	// claim is the claim every workspace is served under, zero for none.
	claim uint64
}

func (f *fakeDurableRows) ServingClaim(ids.WorkspaceID) uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.claim
}

func newFakeDurableRows() *fakeDurableRows {
	return &fakeDurableRows{claim: 1, rows: map[ids.WorkspaceID]map[string]displaystate.DurableFeedRow{}}
}

func (f *fakeDurableRows) PutDurableFeedRow(_ context.Context, row displaystate.DurableFeedRow) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.puts++
	if f.putErr != nil {
		return false, f.putErr
	}
	if f.holds {
		return false, nil
	}
	if f.rows[row.Workspace] == nil {
		f.rows[row.Workspace] = map[string]displaystate.DurableFeedRow{}
	}
	f.rows[row.Workspace][row.RowID] = row
	return true, nil
}

func (f *fakeDurableRows) DurableFeedRows(_ context.Context, id ids.WorkspaceID) ([]displaystate.DurableFeedRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readErr != nil {
		return nil, f.readErr
	}
	out := make([]displaystate.DurableFeedRow, 0, len(f.rows[id]))
	for _, row := range f.rows[id] {
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].OrderKey < out[j].OrderKey })
	return out, nil
}

func (f *fakeDurableRows) ClearDurableFeedRows(_ context.Context, id ids.WorkspaceID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.clearErr != nil {
		return f.clearErr
	}
	delete(f.rows, id)
	f.cleared = append(f.cleared, id)
	return nil
}

func (f *fakeDurableRows) DurableFeedRowRank(_ context.Context, id ids.WorkspaceID, rowID string) (int, string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readErr != nil {
		return 0, "", false, f.readErr
	}
	row, ok := f.rows[id][rowID]
	return row.Plane, row.OrderKey, ok, nil
}

// recorded answers one recorded row.
func (f *fakeDurableRows) recorded(ws ids.WorkspaceID, id string) (displaystate.DurableFeedRow, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.rows[ws][id]
	return row, ok
}

// decodeAsStored is a Deps.DecodeStoredRow that reads a row's bytes as they
// are: every row these tests record has today's shape.
func decodeAsStored(stored []byte) (*frontendv1.FeedRow, []byte, error) {
	row := &frontendv1.FeedRow{}
	if err := proto.Unmarshal(stored, row); err != nil {
		return nil, nil, err
	}
	return row, stored, nil
}

// daemonOver builds a resolver standing for one daemon over the durable
// record, with the harness's deterministic encoding.
func daemonOver(t *testing.T, store DurableRows) (*resolver, *dlog.TestLogger) {
	t.Helper()
	return daemonOverWith(t, store, nil)
}

// daemonOverWith is daemonOver with ADJUST applied to its deps first (nil
// adjusts nothing).
func daemonOverWith(t *testing.T, store DurableRows, adjust func(*Deps)) (*resolver, *dlog.TestLogger) {
	t.Helper()
	log := dlog.NewTestLogger()
	deps := requiredDeps(log)
	deps.Encode = testEncode
	deps.Decode = testDecode
	deps.EncodeFeed = testEncodeFeed
	deps.Painter = &fakePainter{}
	deps.ResolveImage = func(*conversationv1.ImageBlock) (string, string, error) { return "", "", nil }
	deps.DurableRows = store
	if adjust != nil {
		adjust(&deps)
	}
	r, err := newResolver(deps)
	if err != nil {
		t.Fatalf("newResolver: %v", err)
	}
	guardStores(t, r)
	return r, log
}

// mergeHeadRow is a merge head on the root feed with LABEL.
func mergeHeadRow(label string) *frontendv1.FeedRow {
	return &frontendv1.FeedRow{
		Id: testEncode(feedid.Ref{WS: testWorkspace, Feed: rootFeed(), Row: feedid.RowKey{Kind: feedid.KindMergeTab, ID: "lease-7", Sub: "head"}}),
		Row: &frontendv1.FeedRow_Activity{Activity: &frontendv1.FeedTurnActivity{
			Unit: &frontendv1.FeedTurnActivity_Merge{Merge: &frontendv1.FeedMerge{
				Head: &frontendv1.FeedMergeHead{
					BranchLine: &frontendv1.FeedMergeBranchLine{Source: &frontendv1.FeedMergeBranchLineSource{Text: label}},
				},
			}},
		}},
	}
}

// mergeTabRow is the tests tab of lease-7's sub-feed.
func mergeTabRow() (feedid.Feed, *frontendv1.FeedRow) {
	lease := ids.LeaseID("lease-7")
	feed := feedid.Feed{Merge: &lease}
	return feed, &frontendv1.FeedRow{
		Id:  testEncode(feedid.Ref{WS: testWorkspace, Feed: feed, Row: feedid.RowKey{Kind: feedid.KindMergeTab, ID: "lease-7", Sub: "tests:1"}}),
		Row: &frontendv1.FeedRow_MergeTab{MergeTab: liveTestsTab()},
	}
}

// liveTestsTab is a live tests tab: a merge tab of a kind every daemon draws.
func liveTestsTab() *frontendv1.FeedMergeTab {
	return &frontendv1.FeedMergeTab{
		Label: &frontendv1.FeedMergeTabLabel{Words: &frontendv1.FeedMergeTabLabel_Text{Text: "tests"}, Round: 1},
		Kind: &frontendv1.FeedMergeTab_Tests{Tests: &frontendv1.FeedMergeTabTests{
			State: &frontendv1.FeedMergeTabTests_Live{Live: &frontendv1.FeedMergeTabLive{StartedAtMs: 1}},
		}},
	}
}

// labelOf answers a merge head row's label.
func labelOf(row *frontendv1.FeedRow) string {
	return row.GetActivity().GetMerge().GetHead().GetBranchLine().GetSource().GetText()
}

func TestUpsertDurableRecordsTheRowAsPublishedAtItsOrderKey(t *testing.T) {
	// Arrange
	store := newFakeDurableRows()
	r, _ := daemonOver(t, store)
	row := mergeHeadRow("branch → master")

	// Act
	r.UpsertDurable(testWorkspace, rootFeed(), row)

	// Assert
	published := feedRows(r, rootFeed())[0]
	recorded, ok := store.recorded(testWorkspace, row.GetId().GetValue())
	if !ok {
		t.Fatal("the durable row was not recorded")
	}
	decoded := &frontendv1.FeedRow{}
	if err := proto.Unmarshal(recorded.Row, decoded); err != nil {
		t.Fatalf("the recorded row does not decode: %v", err)
	}
	if !proto.Equal(decoded, published) || recorded.OrderKey != published.GetOrder().GetKey() {
		t.Fatalf("recorded %+v at %q, want the published row %+v at %q", decoded, recorded.OrderKey, published, published.GetOrder().GetKey())
	}
}

func TestUpsertDurableRecordsTheLatestPublication(t *testing.T) {
	// Arrange
	store := newFakeDurableRows()
	r, _ := daemonOver(t, store)
	r.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("running"))
	first, _ := store.recorded(testWorkspace, mergeHeadRow("").GetId().GetValue())

	// Act
	r.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("landed"))

	// Assert
	latest, _ := store.recorded(testWorkspace, mergeHeadRow("").GetId().GetValue())
	decoded := &frontendv1.FeedRow{}
	if err := proto.Unmarshal(latest.Row, decoded); err != nil {
		t.Fatalf("the recorded row does not decode: %v", err)
	}
	if labelOf(decoded) != "landed" || latest.OrderKey != first.OrderKey {
		t.Fatalf("recorded %q at %q, want the landed row at the first key %q", labelOf(decoded), latest.OrderKey, first.OrderKey)
	}
}

func TestANewDaemonDrawsTheDurableRowsAgainWhereTheyStood(t *testing.T) {
	// Arrange: the first daemon draws a head and its tab; the second shares
	// only the record.
	store := newFakeDurableRows()
	first, _ := daemonOver(t, store)
	first.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("landed"))
	tabFeed, tab := mergeTabRow()
	first.UpsertDurable(testWorkspace, tabFeed, tab)
	wantHead := feedRows(first, rootFeed())
	wantTabs := feedRows(first, tabFeed)

	// Act: the second daemon's clock reads a minute later, so a row it
	// stamped with its own draw instant would differ.
	second, log := daemonOverWith(t, store, func(d *Deps) {
		d.Now = func() time.Time { return time.Now().Add(time.Minute) }
	})
	gotHead := feedRows(second, rootFeed())
	gotTabs := feedRows(second, tabFeed)

	// Assert
	if len(gotHead) != 1 || !proto.Equal(gotHead[0], wantHead[0]) {
		t.Fatalf("root = %+v, want %+v", gotHead, wantHead)
	}
	if len(gotTabs) != 1 || !proto.Equal(gotTabs[0], wantTabs[0]) {
		t.Fatalf("merge feed = %+v, want %+v", gotTabs, wantTabs)
	}
	if !hasRecordIn(log, "info", opDurable) {
		t.Fatalf("records = %+v, want the redraw recorded", log.Records())
	}
}

func TestARowDrawnAfterTheRedrawFollowsIt(t *testing.T) {
	// Arrange: a new daemon has drawn the bubble again.
	store := newFakeDurableRows()
	first, _ := daemonOver(t, store)
	first.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("landed"))
	second, _ := daemonOver(t, store)
	redrawn := feedRows(second, rootFeed())[0]

	// Act: the new daemon makes a row of its own.
	later := &frontendv1.FeedRow{
		Id:  testEncode(feedid.Ref{WS: testWorkspace, Feed: rootFeed(), Row: feedid.RowKey{Kind: feedid.KindSynth, ID: "after"}}),
		Row: &frontendv1.FeedRow_MergeTab{MergeTab: liveTestsTab()},
	}
	second.UpsertSynthesized(testWorkspace, rootFeed(), later)

	// Assert
	rows := feedRows(second, rootFeed())
	if len(rows) != 2 || rows[0].GetId().GetValue() != redrawn.GetId().GetValue() {
		t.Fatalf("rows = %+v, want the redrawn bubble first and the new row after it", rows)
	}
}

func TestARowDrawnAfterSeveralRedrawnRowsFollowsThemAll(t *testing.T) {
	// Arrange: the first daemon drew three rows on the merge's feed, each
	// minted to follow the one before; a new daemon has drawn them again.
	store := newFakeDurableRows()
	first, _ := daemonOver(t, store)
	tabFeed, _ := mergeTabRow()
	for _, id := range []string{"one", "two", "three"} {
		first.UpsertDurable(testWorkspace, tabFeed, &frontendv1.FeedRow{
			Id:  testEncode(feedid.Ref{WS: testWorkspace, Feed: tabFeed, Row: feedid.RowKey{Kind: feedid.KindSynth, ID: id}}),
			Row: &frontendv1.FeedRow_MergeTab{MergeTab: liveTestsTab()},
		})
	}
	second, _ := daemonOver(t, store)

	// Act: the new daemon draws a row of its own on the same feed.
	later := &frontendv1.FeedRow{
		Id:  testEncode(feedid.Ref{WS: testWorkspace, Feed: tabFeed, Row: feedid.RowKey{Kind: feedid.KindSynth, ID: "four"}}),
		Row: &frontendv1.FeedRow_MergeTab{MergeTab: liveTestsTab()},
	}
	second.UpsertDurable(testWorkspace, tabFeed, later)

	// Assert
	rows := feedRows(second, tabFeed)
	if len(rows) != 4 || rows[3].GetId().GetValue() != later.GetId().GetValue() {
		t.Fatalf("rows = %+v, want the new row after every redrawn row", rows)
	}
}

func TestARedrawnRowWhoseKeyCannotBeReadIsAnErrorAndDrawsNothing(t *testing.T) {
	// Arrange: a record whose order key carries no count after its separator.
	store := newFakeDurableRows()
	first, _ := daemonOver(t, store)
	first.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("landed"))
	for id, row := range store.rows[testWorkspace] {
		row.OrderKey = "L.zz"
		store.rows[testWorkspace][id] = row
	}

	// Act
	second, log := daemonOver(t, store)

	// Assert
	if rows := feedRows(second, rootFeed()); len(rows) != 0 {
		t.Fatalf("rows = %+v, want none drawn", rows)
	}
	if !hasRecordIn(log, "error", opDurable) {
		t.Fatalf("records = %+v, want the unreadable key recorded at ERROR", log.Records())
	}
}

func TestAFailedRecordIsAnErrorAndTheRowStillStands(t *testing.T) {
	// Arrange
	store := newFakeDurableRows()
	store.putErr = errors.New("disk I/O error")
	r, log := daemonOver(t, store)

	// Act
	r.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("landed"))

	// Assert
	if rows := feedRows(r, rootFeed()); len(rows) != 1 {
		t.Fatalf("rows = %d, want the row drawn for this daemon's readers", len(rows))
	}
	if !hasRecordIn(log, "error", opDurable) {
		t.Fatalf("records = %+v, want the failed record at error", log.Records())
	}
}

func TestADurableRowIsWrittenOnlyWhenTheRecordDoesNotHoldItAsDrawn(t *testing.T) {
	// Each case draws the head, sets the store as `between` says, and draws
	// the head again.
	tests := []struct {
		name string
		// firstPut answers the first draw's write.
		firstPut func(*fakeDurableRows)
		between  func(*resolver, *fakeDurableRows)
		redraw   string
		// want is whether the second draw is written.
		want bool
	}{
		{name: "an unchanged row is not written again", redraw: "running", want: false},
		{name: "a changed row is written", redraw: "landed", want: true},
		{
			name:     "a row whose write failed is written by its next draw",
			firstPut: func(f *fakeDurableRows) { f.putErr = errors.New("disk I/O error") },
			between:  func(_ *resolver, f *fakeDurableRows) { f.putErr = nil },
			redraw:   "running", want: true,
		},
		{
			name:     "a row a read-only handle held is written by its next draw",
			firstPut: func(f *fakeDurableRows) { f.holds = true },
			between:  func(_ *resolver, f *fakeDurableRows) { f.holds = false },
			redraw:   "running", want: true,
		},
		{
			name: "a row whose later write failed is not judged by the earlier one",
			between: func(r *resolver, f *fakeDurableRows) {
				f.putErr = errors.New("disk I/O error")
				r.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("landed"))
				f.putErr = nil
			},
			redraw: "running", want: true,
		},
		{
			name:    "a row written under an earlier claim on the workspace is written again",
			between: func(_ *resolver, f *fakeDurableRows) { f.claim++ },
			redraw:  "running", want: true,
		},
		{
			name:     "a row of a workspace this daemon does not serve is always written",
			firstPut: func(f *fakeDurableRows) { f.claim = 0 },
			redraw:   "running", want: true,
		},
		{
			name:    "a row a reset forgot is written again",
			between: func(r *resolver, _ *fakeDurableRows) { r.ResetWorkspace(testWorkspace, "a test") },
			redraw:  "running", want: true,
		},
		{
			name: "a retired row is written again",
			between: func(r *resolver, _ *fakeDurableRows) {
				r.RetireRow(testWorkspace, rootFeed(), mergeHeadRow("").GetId())
			},
			redraw: "running", want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			store := newFakeDurableRows()
			r, _ := daemonOver(t, store)
			if tt.firstPut != nil {
				tt.firstPut(store)
			}
			if !r.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("running")) {
				t.Fatal("the row's first draw was answered as already recorded")
			}
			if tt.between != nil {
				tt.between(r, store)
			}
			before := store.puts

			// Act
			written := r.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow(tt.redraw))

			// Assert
			if written != tt.want || (store.puts != before) != tt.want {
				t.Fatalf("written = %v with %d puts, want written = %v", written, store.puts-before, tt.want)
			}
			recorded, ok := store.recorded(testWorkspace, mergeHeadRow("").GetId().GetValue())
			decoded := &frontendv1.FeedRow{}
			if err := proto.Unmarshal(recorded.Row, decoded); err != nil || !ok {
				t.Fatalf("the record holds %v (found %v), want the row as last drawn", err, ok)
			}
			if labelOf(decoded) != tt.redraw {
				t.Fatalf("the record holds %q, want %q as last drawn", labelOf(decoded), tt.redraw)
			}
		})
	}
}

func TestSettlingAPinnedRowIsAlwaysWritten(t *testing.T) {
	// Arrange: a pinned head, recorded, and drawn pinned again unchanged.
	store := newFakeDurableRows()
	r, _ := daemonOver(t, store)
	r.UpsertDurablePinned(testWorkspace, rootFeed(), mergeHeadRow("running"))
	if r.UpsertDurablePinned(testWorkspace, rootFeed(), mergeHeadRow("running")) {
		t.Fatal("an unchanged pinned row was written again")
	}

	// Act
	written := r.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("running"))

	// Assert
	recorded, _ := store.recorded(testWorkspace, mergeHeadRow("").GetId().GetValue())
	if !written || recorded.SettledFrom == "" {
		t.Fatalf("written = %v, settled from %q; want the settle recorded", written, recorded.SettledFrom)
	}
}

func TestAnUnreadableRecordIsAnErrorAndDrawsNothing(t *testing.T) {
	// Arrange
	store := newFakeDurableRows()
	first, _ := daemonOver(t, store)
	first.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("landed"))
	store.readErr = errors.New("disk I/O error")

	// Act
	second, log := daemonOver(t, store)
	rows := feedRows(second, rootFeed())

	// Assert
	if len(rows) != 0 {
		t.Fatalf("rows = %+v, want nothing drawn from an unreadable record", rows)
	}
	if !hasRecordIn(log, "error", opDurable) {
		t.Fatalf("records = %+v, want the failed read at error", log.Records())
	}
}

func TestAnUndecodableRowIsAnErrorAndTheOthersAreStillDrawn(t *testing.T) {
	// Arrange: one good row, and one whose bytes are no FeedRow.
	store := newFakeDurableRows()
	first, _ := daemonOver(t, store)
	first.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("landed"))
	if _, err := store.PutDurableFeedRow(context.Background(), displaystate.DurableFeedRow{
		Workspace: testWorkspace, RowID: "row|garbage", Plane: int(planeLive), OrderKey: "2zzzz", Row: []byte{0xff, 0xff, 0xff},
	}); err != nil {
		t.Fatalf("PutDurableFeedRow: %v", err)
	}

	// Act
	second, log := daemonOver(t, store)
	rows := feedRows(second, rootFeed())

	// Assert
	if len(rows) != 1 || labelOf(rows[0]) != "landed" {
		t.Fatalf("rows = %+v, want the good row alone", rows)
	}
	if !hasRecordIn(log, "error", opDurable) {
		t.Fatalf("records = %+v, want the undecodable row at error", log.Records())
	}
}

func TestARedrawnMergeTabOfARetiredKindIsNotDrawn(t *testing.T) {
	// Arrange: a merge tab recorded with a kind arm the schema retired. Tag 5
	// was the conflicts tab; it decodes as a tab with no kind.
	store := newFakeDurableRows()
	first, _ := daemonOver(t, store)
	tabFeed, tab := mergeTabRow()
	first.UpsertDurable(testWorkspace, tabFeed, tab)
	retired, err := proto.Marshal(&frontendv1.FeedRow{
		Id:  testEncode(feedid.Ref{WS: testWorkspace, Feed: tabFeed, Row: feedid.RowKey{Kind: feedid.KindMergeTab, ID: "conflicts", Sub: "1"}}),
		Row: &frontendv1.FeedRow_MergeTab{MergeTab: &frontendv1.FeedMergeTab{Label: &frontendv1.FeedMergeTabLabel{Words: &frontendv1.FeedMergeTabLabel_Text{Text: "conflicts"}, Round: 1}}},
	})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	retired = append(retired, protowireRetiredConflictsArm()...)
	if _, err := store.PutDurableFeedRow(context.Background(), displaystate.DurableFeedRow{
		Workspace: testWorkspace, RowID: "row|retired", Plane: int(planeLive), OrderKey: "2zzzz", Row: retired,
	}); err != nil {
		t.Fatalf("PutDurableFeedRow: %v", err)
	}

	// Act
	second, log := daemonOver(t, store)
	rows := feedRows(second, tabFeed)

	// Assert: the tab with a kind is drawn, the retired one is not, and the
	// skip is recorded at INFO, never at WARN or ERROR.
	if len(rows) != 1 || rows[0].GetMergeTab().GetTests() == nil {
		t.Fatalf("rows = %+v, want the tests tab alone", rows)
	}
	if !hasRecordIn(log, "info", opDurable) {
		t.Fatalf("records = %+v, want the retired tab recorded at info", log.Records())
	}
	if hasRecordIn(log, "error", opDurable) || hasRecordIn(log, "warn", opDurable) {
		t.Fatalf("records = %+v, want no warn or error for a retired tab", log.Records())
	}
}

// A row of a retired shape is drawn as Deps.DecodeStoredRow reads it, never
// from the bytes it was stored as. What the store's own decode carries onto
// today's shape is internal/wsm's TestDecodeDurableFeedRow.
func TestARedrawnRowIsDrawnAsItsDecoderReadsIt(t *testing.T) {
	// Arrange: a merge head recorded before its branch line, carrying the
	// whole line as the retired label (2), at the key a daemon recorded it at,
	// and a decoder that reads those bytes as a head with its branch line.
	store := newFakeDurableRows()
	first, _ := daemonOver(t, store)
	row := mergeHeadRow("")
	first.UpsertDurable(testWorkspace, rootFeed(), row)
	recorded := store.rows[testWorkspace][row.GetId().GetValue()]
	row = proto.Clone(row).(*frontendv1.FeedRow)
	today := proto.Clone(row).(*frontendv1.FeedRow)
	today.GetActivity().GetMerge().GetHead().BranchLine = &frontendv1.FeedMergeBranchLine{
		Source: &frontendv1.FeedMergeBranchLineSource{Text: "feature"},
		Target: &frontendv1.FeedMergeBranchLineTarget{Text: "master"},
	}
	row.GetActivity().GetMerge().GetHead().BranchLine = nil
	label, err := proto.Marshal(&frontendv1.FeedFixGateLabel{Text: "feature → master"})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	head := row.GetActivity().GetMerge().GetHead().ProtoReflect()
	head.SetUnknown(protowire.AppendBytes(protowire.AppendTag(nil, 2, protowire.BytesType), label))
	raw, err := proto.Marshal(row)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if _, err := store.PutDurableFeedRow(context.Background(), displaystate.DurableFeedRow{
		Workspace: testWorkspace, RowID: recorded.RowID, Plane: recorded.Plane, OrderKey: recorded.OrderKey, Row: raw,
	}); err != nil {
		t.Fatalf("PutDurableFeedRow: %v", err)
	}
	carried := func(stored []byte) (*frontendv1.FeedRow, []byte, error) {
		if !bytes.Equal(stored, raw) {
			t.Errorf("decoded %x, want the bytes on record %x", stored, raw)
		}
		out, err := proto.Marshal(today)
		return proto.Clone(today).(*frontendv1.FeedRow), out, err
	}

	// Act
	r, log := daemonOverWith(t, store, func(d *Deps) { d.DecodeStoredRow = carried })
	rows := feedRows(r, rootFeed())

	// Assert: drawn with the line the decoder split into its source and
	// target, and nothing refused.
	if len(rows) != 1 {
		t.Fatalf("rows = %+v (records %+v), want the head drawn", rows, log.Records())
	}
	if line := rows[0].GetActivity().GetMerge().GetHead().GetBranchLine(); line.GetSource().GetText() != "feature" || line.GetTarget().GetText() != "master" {
		t.Fatalf("line = %+v, want the head drawn with its branch line", line)
	}
	if hasRecordIn(log, "error", opDurable) {
		t.Fatalf("records = %+v, want no error for a head carrying its retired label", log.Records())
	}
}

func TestARedrawnRowCarryingAFieldThisBuildCannotDescribeIsAnErrorAndDrawsNothing(t *testing.T) {
	// Arrange: one good row, and an agent prompt whose text block carries a
	// field number the schema has no descriptor for.
	store := newFakeDurableRows()
	first, _ := daemonOver(t, store)
	first.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("landed"))
	block := &frontendv1.FeedTextBlock{}
	block.ProtoReflect().SetUnknown(protowire.AppendString(protowire.AppendTag(nil, 1, protowire.BytesType), "raw text"))
	unknown, err := proto.Marshal(&frontendv1.FeedRow{Row: &frontendv1.FeedRow_AgentPrompt{AgentPrompt: &frontendv1.FeedAgentPrompt{
		Body: &frontendv1.FeedAgentPromptBody{Blocks: []*frontendv1.FeedAgentPromptBlock{{Block: &frontendv1.FeedAgentPromptBlock_Text{Text: block}}}},
	}}})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if _, err := store.PutDurableFeedRow(context.Background(), displaystate.DurableFeedRow{
		Workspace: testWorkspace, RowID: "row|unknown", Plane: int(planeLive), OrderKey: "2zzzz", Row: unknown,
	}); err != nil {
		t.Fatalf("PutDurableFeedRow: %v", err)
	}

	// Act
	second, log := daemonOver(t, store)
	rows := feedRows(second, rootFeed())

	// Assert
	if len(rows) != 1 || labelOf(rows[0]) != "landed" {
		t.Fatalf("rows = %+v, want the good row alone", rows)
	}
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: opDurable,
		Message: "a durable row carries fields this build has no descriptor for and is drawn nowhere"}); !ok {
		t.Fatalf("records = %+v, want the row refused at error for its unknown field", log.Records())
	}
}

// steppedReads is a durable record whose every read of a workspace's rows
// calls STEP.
type steppedReads struct {
	*fakeDurableRows
	step func()
}

func (f steppedReads) DurableFeedRows(ctx context.Context, id ids.WorkspaceID) ([]displaystate.DurableFeedRow, error) {
	f.step()
	return f.fakeDurableRows.DurableFeedRows(ctx, id)
}

// promptWithACommand records a user prompt naming /compact in STORE, as a
// daemon whose session has stated no catalog drew it.
func promptWithACommand(t *testing.T, store *fakeDurableRows) {
	t.Helper()
	row := promptRowWith("/compact now")
	row.Id = promptRowID("t1")
	first, _ := daemonOver(t, store)
	first.UpsertDurable(testWorkspace, rootFeed(), row)
}

func TestDurableRowsAreDecodedBeforeTheMutexIsTaken(t *testing.T) {
	// Arrange.
	store := newFakeDurableRows()
	first, _ := daemonOver(t, store)
	first.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("landed"))
	decoded := 0
	guard := storeGuard{t: t}
	second, _ := daemonOverWith(t, store, func(d *Deps) {
		d.Decode = func(id *frontendv1.FeedId) (feedid.Ref, error) {
			guard.check("the decoding of a durable row")
			decoded++
			return testDecode(id)
		}
	})
	guard.r = second

	// Act.
	second.prime(testWorkspace)

	// Assert: read back already, and only placed by the birth.
	if decoded != 1 {
		t.Fatalf("priming decoded %d rows, want the one recorded", decoded)
	}
	if rows := feedRows(second, rootFeed()); len(rows) != 1 || decoded != 1 {
		t.Fatalf("the birth drew %d rows and decoded %d in all, want 1 drawn and none decoded again", len(rows), decoded)
	}
}

func TestARowThatDoesNotDecodeIsRecordedOnceAsItIsDrawn(t *testing.T) {
	// Arrange.
	store := newFakeDurableRows()
	if _, err := store.PutDurableFeedRow(context.Background(), displaystate.DurableFeedRow{
		Workspace: testWorkspace, RowID: "row|garbage", Plane: int(planeLive), OrderKey: "2zzzz", Row: []byte{0xff, 0xff, 0xff},
	}); err != nil {
		t.Fatalf("PutDurableFeedRow: %v", err)
	}
	r, log := daemonOver(t, store)
	refusals := func() (n int) {
		for _, record := range log.Records() {
			if record.Level == "error" && record.Operation == opDurable {
				n++
			}
		}
		return n
	}

	// Act.
	r.prime(testWorkspace)
	primed := refusals()
	feedRows(r, rootFeed())
	feedRows(r, rootFeed())

	// Assert.
	if primed != 0 || refusals() != 1 {
		t.Fatalf("the row was refused %d times as it was read and %d in all, want once, as the feed is drawn", primed, refusals())
	}
}

func TestAFactThatChangesAfterTheReadWinsOverIt(t *testing.T) {
	// Arrange: the row is read back while the session has stated no catalog.
	store := newFakeDurableRows()
	promptWithACommand(t, store)
	var catalog *conversationv1.SessionCommandCatalog
	second, _ := daemonOverWith(t, store, func(d *Deps) {
		d.Commands = func(ids.WorkspaceID) (*conversationv1.SessionCommandCatalog, bool) { return catalog, catalog != nil }
	})
	second.prime(testWorkspace)

	// Act: the session states one before the feed is drawn.
	catalog = catalogtest.Named("compact")
	rows := feedRows(second, rootFeed())

	// Assert.
	if len(rows) != 1 || !slices.Equal(commandNames(rows[0]), []string{"compact"}) {
		t.Fatalf("rows = %+v, want the prompt naming the command the catalog now holds", rows)
	}
}

func TestAWorkspaceReleasedAfterTheReadDrawsNoneOfItsRows(t *testing.T) {
	// Arrange.
	store := newFakeDurableRows()
	first, _ := daemonOver(t, store)
	first.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("landed"))
	second, log := daemonOver(t, store)
	second.prime(testWorkspace)

	// Act.
	second.ReleaseWorkspace(testWorkspace)
	second.SetAccount(testWorkspace, "someone")

	// Assert.
	if hasRecordIn(log, "info", opDurable) || primedStands(second, testWorkspace) {
		t.Fatalf("records = %+v, want nothing drawn and nothing read kept for a released workspace", log.Records())
	}
}

// primedStands reports whether R keeps a primed entry for WS.
func primedStands(r *resolver, ws ids.WorkspaceID) bool {
	_, ok := r.primes.Load(ws)
	return ok
}

func TestARestoreRecordsWhatAskedForItAndWhatItCost(t *testing.T) {
	// Arrange: the read takes 7 ms, the decoding 3 and the placing 2.
	store := newFakeDurableRows()
	promptWithACommand(t, store)
	now := time.UnixMilli(1_700_000_000_000)
	takes := func(d time.Duration) { now = now.Add(d) }
	second, log := daemonOverWith(t, steppedReads{store, func() { takes(7 * time.Millisecond) }}, func(d *Deps) {
		d.Now = func() time.Time { return now }
		d.Decode = func(id *frontendv1.FeedId) (feedid.Ref, error) {
			takes(3 * time.Millisecond)
			return testDecode(id)
		}
		d.Commands = func(ids.WorkspaceID) (*conversationv1.SessionCommandCatalog, bool) {
			takes(2 * time.Millisecond)
			return nil, false
		}
	})

	// Act.
	second.SetAccount(testWorkspace, "someone")

	// Assert.
	record, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Operation: opDurable})
	if !ok {
		t.Fatalf("records = %+v, want the restore recorded at info", log.Records())
	}
	want := dlog.Context{"rows": 1, "call": "resolve/feed.(*resolver).SetAccount", "read_ms": 7.0, "decode_ms": 3.0, "place_ms": 2.0}
	for field, value := range want {
		if record.Context[field] != value {
			t.Errorf("the record's %s = %v, want %v", field, record.Context[field], value)
		}
	}
}

// protowireRetiredConflictsArm encodes the retired FeedRow.merge_tab (14) ->
// FeedMergeTab.conflicts (5) field as an empty message, as a row recorded
// before the arm was retired carries it.
func protowireRetiredConflictsArm() []byte {
	// merge_tab: field 14, wire type 2, holding conflicts: field 5, wire type 2,
	// length 0.
	return []byte{14<<3 | 2, 2, 5<<3 | 2, 0}
}

func TestAResetForgetsTheDurableRows(t *testing.T) {
	// Arrange
	store := newFakeDurableRows()
	r, _ := daemonOver(t, store)
	r.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("landed"))

	// Act
	r.ResetWorkspace(testWorkspace, "bound to another conversation")

	// Assert
	if _, ok := store.recorded(testWorkspace, mergeHeadRow("").GetId().GetValue()); ok {
		t.Fatal("a reset left the durable row recorded; a new daemon would draw it again")
	}
}

func TestAResetThatCannotForgetIsAnError(t *testing.T) {
	// Arrange
	store := newFakeDurableRows()
	r, log := daemonOver(t, store)
	r.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("landed"))
	store.clearErr = errors.New("disk I/O error")

	// Act
	r.ResetWorkspace(testWorkspace, "bound to another conversation")

	// Assert
	if !hasRecordIn(log, "error", opDurable) {
		t.Fatalf("records = %+v, want the failed forget at error", log.Records())
	}
}

func TestReserveOrderAdvancesTheCounterItsKeyWasMintedFrom(t *testing.T) {
	tests := []struct {
		name          string
		key           string
		wantFollowers map[string]uint32
		wantEntryRows map[string]uint32
	}{
		{name: "a follower key", key: "L.0000000a", wantFollowers: map[string]uint32{"L": 10}, wantEntryRows: map[string]uint32{}},
		{name: "an entry key", key: "E000000000000000100000002" + "00000004", wantFollowers: map[string]uint32{}, wantEntryRows: map[string]uint32{"E000000000000000100000002": 5}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := &feedState{followers: map[string]uint32{}, entryRows: map[string]uint32{}}

			// Act
			err := reserveOrder(f, tt.key)

			// Assert
			if err != nil {
				t.Fatalf("reserveOrder(%q) = %v", tt.key, err)
			}
			if !maps.Equal(f.followers, tt.wantFollowers) || !maps.Equal(f.entryRows, tt.wantEntryRows) {
				t.Fatalf("followers = %v, entryRows = %v, want %v and %v", f.followers, f.entryRows, tt.wantFollowers, tt.wantEntryRows)
			}
		})
	}
}

func TestReserveOrderNeverMovesACounterBack(t *testing.T) {
	// Arrange
	f := &feedState{followers: map[string]uint32{"L": 9}, entryRows: map[string]uint32{}}

	// Act
	err := reserveOrder(f, "L.00000002")

	// Assert
	if err != nil || f.followers["L"] != 9 {
		t.Fatalf("reserveOrder = %v, followers = %v, want L kept at 9", err, f.followers)
	}
}

func TestReserveOrderRefusesAKeyTooShortToBeAnEntryKey(t *testing.T) {
	// Arrange
	f := &feedState{followers: map[string]uint32{}, entryRows: map[string]uint32{}}

	// Act
	err := reserveOrder(f, "E01")

	// Assert
	if err == nil {
		t.Fatal("reserveOrder accepted a key too short to be an entry key")
	}
}

// A REDRAWN ROW IS JUDGED BY THE KEY ITS RECORD CARRIES: a record whose row
// carries its column's key redraws silently, and one whose column moved
// without its row (layout 228's first build, 2026-11-29) is a row restated at
// another key, recorded at ERROR.
func TestARedrawnRowIsAnOrderChangeExactlyWhenItsRowCarriesAnotherKey(t *testing.T) {
	moved := feedorder.Follower(feedorder.EntryBase(feedorder.ClassOwn, 5_000, 0), 1)
	tests := []struct {
		name        string
		moveColumn  bool
		wantChanged bool
	}{
		{name: "a row carrying its column's key redraws silently"},
		{name: "a row whose column moved without it is an order change", moveColumn: true, wantChanged: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			store := newFakeDurableRows()
			first, _ := daemonOver(t, store)
			first.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("landed"))
			if tt.moveColumn {
				id := mergeHeadRow("").GetId().GetValue()
				row := store.rows[testWorkspace][id]
				row.OrderKey = moved
				store.rows[testWorkspace][id] = row
			}

			// Act
			second, log := daemonOver(t, store)
			rows := feedRows(second, rootFeed())

			// Assert
			if len(rows) != 1 {
				t.Fatalf("rows = %+v, want the head redrawn", rows)
			}
			if got := hasRecordIn(log, "error", "daemon.feed.order_changed"); got != tt.wantChanged {
				t.Fatalf("order_changed recorded %v, want %v (records %+v)", got, tt.wantChanged, log.Records())
			}
		})
	}
}

// A ROW'S RECORD CARRIES ITS KEY IN THE ROW, pinned and settled alike, which
// is what the store refuses a record without (wsm DurableFeedRow.validate).
func TestARecordedRowCarriesTheKeyItIsRecordedAt(t *testing.T) {
	tests := []struct {
		name       string
		settle     bool
		wantPinned bool
	}{
		{name: "a pinned row carries its pin key, pinned", wantPinned: true},
		{name: "a settled row carries its settled key, placed", settle: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			store := newFakeDurableRows()
			r, _ := daemonOver(t, store)

			// Act
			r.UpsertDurablePinned(testWorkspace, rootFeed(), mergeHeadRow("queued"))
			if tt.settle {
				r.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("landed"))
			}

			// Assert
			recorded, _ := store.recorded(testWorkspace, mergeHeadRow("").GetId().GetValue())
			decoded := &frontendv1.FeedRow{}
			if err := proto.Unmarshal(recorded.Row, decoded); err != nil {
				t.Fatalf("the recorded row does not decode: %v", err)
			}
			if decoded.GetOrder().GetKey() != recorded.OrderKey || (decoded.GetOrder().GetPinned() != nil) != tt.wantPinned {
				t.Fatalf("recorded at %q carrying %v, want the row carrying its key, pinned %v", recorded.OrderKey, decoded.GetOrder(), tt.wantPinned)
			}
			if tt.settle && recorded.SettledFrom == "" {
				t.Fatalf("record = %+v, want the settle recorded", recorded)
			}
		})
	}
}

func TestSettlingAPinnedRowRecordsItsMoveFromThePinKey(t *testing.T) {
	// Arrange
	store := newFakeDurableRows()
	r, _ := daemonOver(t, store)
	r.UpsertDurablePinned(testWorkspace, rootFeed(), mergeHeadRow("queued"))
	pinned, _ := store.recorded(testWorkspace, mergeHeadRow("").GetId().GetValue())

	// Act
	r.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("landed"))

	// Assert
	settled, _ := store.recorded(testWorkspace, mergeHeadRow("").GetId().GetValue())
	published := feedRows(r, rootFeed())[0].GetOrder().GetKey()
	if settled.SettledFrom != pinned.OrderKey || settled.OrderKey != published {
		t.Fatalf("recorded %q from %q, want %q from the pin key %q", settled.OrderKey, settled.SettledFrom, published, pinned.OrderKey)
	}
}

func TestANewDaemonDrawsAPinnedRowAgainStillPinned(t *testing.T) {
	// Arrange
	store := newFakeDurableRows()
	first, _ := daemonOver(t, store)
	first.UpsertDurablePinned(testWorkspace, rootFeed(), mergeHeadRow("queued"))
	want := feedRows(first, rootFeed())[0].GetOrder()

	// Act
	second, _ := daemonOver(t, store)

	// Assert
	got := feedRows(second, rootFeed())[0].GetOrder()
	if got.GetKey() != want.GetKey() || got.GetPinned() == nil {
		t.Fatalf("order = %+v, want %+v still pinned", got, want)
	}
}

// A ROW'S ORDER KEY IS FIXED FOR ITS WHOLE LIFE, across daemons: a row
// another daemon recorded after this one was born is drawn here where the
// store records it, never at a key of this daemon's own (2026-11-16: a merge
// head drawn at a fresh key during a handover, its record refused 46 times).
func TestARowAnotherDaemonRecordedSinceThisOneWasBornIsDrawnAtItsRecordedKey(t *testing.T) {
	// Arrange: the successor is born, then the outgoing daemon draws the head.
	store := newFakeDurableRows()
	outgoing, _ := daemonOver(t, store)
	// The successor's clock reads a minute later, so a key of its own would
	// differ from the one the outgoing daemon recorded.
	successor, log := daemonOverWith(t, store, func(d *Deps) {
		d.Now = func() time.Time { return time.Now().Add(time.Minute) }
	})
	_ = feedRows(successor, rootFeed())
	outgoing.UpsertDurablePinned(testWorkspace, rootFeed(), mergeHeadRow("queued"))
	want := feedRows(outgoing, rootFeed())[0].GetOrder().GetKey()

	// Act: the successor draws the same head.
	successor.UpsertDurablePinned(testWorkspace, rootFeed(), mergeHeadRow("merging"))

	// Assert
	rows := feedRows(successor, rootFeed())
	if len(rows) != 1 || rows[0].GetOrder().GetKey() != want || rows[0].GetOrder().GetPinned() == nil {
		t.Fatalf("successor's rows = %+v, want the head pinned at %q", rows, want)
	}
	if rec, ok := store.recorded(testWorkspace, rows[0].GetId().GetValue()); !ok || rec.OrderKey != want {
		t.Fatalf("record = %+v, want it kept at %q", rec, want)
	}
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Operation: opDurable, Message: "a durable row this daemon never drew is drawn where the store records it"}); !ok {
		t.Fatalf("records = %+v, want the adopted key recorded", log.Records())
	}
}

func TestARowWhoseRecordCannotBeReadIsAnError(t *testing.T) {
	// Arrange
	store := newFakeDurableRows()
	r, log := daemonOver(t, store)
	_ = feedRows(r, rootFeed())
	store.mu.Lock()
	store.readErr = errors.New("disk gone")
	store.mu.Unlock()

	// Act
	r.UpsertDurablePinned(testWorkspace, rootFeed(), mergeHeadRow("queued"))

	// Assert
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: opDurable, Message: "could not read where a durable row is recorded; it is drawn at a key of its own"}); !ok {
		t.Fatalf("records = %+v, want the failed read at ERROR", log.Records())
	}
}

// childRow is CHILD's bubble on the root feed.
func childRow(child string) *frontendv1.FeedRow {
	return &frontendv1.FeedRow{
		Id:  testEncode(feedid.Ref{WS: testWorkspace, Feed: rootFeed(), Row: feedid.RowKey{Kind: feedid.KindChild, ID: child}}),
		Row: &frontendv1.FeedRow_Child{Child: &frontendv1.FeedChild{}},
	}
}

// A ROW KEYED AT A MOMENT OF ITS OWN, drawn for the first time and recorded
// nowhere, stands at that moment, never at the feed's bottom where a row
// drawn now would (2026-11-27: every old child's bubble clumped at a
// deploy's instant).
func TestARowNeverDrawnIsPlacedAtItsMomentNotTheBottom(t *testing.T) {
	// Arrange: a row drawn now, and a child created an hour before.
	store := newFakeDurableRows()
	now := time.UnixMilli(1_800_000_000_000)
	r, _ := daemonOverWith(t, store, func(d *Deps) { d.Now = func() time.Time { return now } })
	r.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("landed"))
	created := now.Add(-time.Hour)

	// Act
	r.UpsertDurableAt(testWorkspace, rootFeed(), childRow("ws-child"), created)

	// Assert
	rows := feedRows(r, rootFeed())
	want := feedorder.Follower(feedorder.EntryBase(feedorder.ClassOwn, created.UnixMilli(), 0), 1)
	if len(rows) != 2 || rows[0].GetId().GetValue() != childRow("ws-child").GetId().GetValue() || rows[0].GetOrder().GetKey() != want {
		t.Fatalf("rows = %+v, want the child's bubble first at %q", rows, want)
	}
	if rec, ok := store.recorded(testWorkspace, rows[0].GetId().GetValue()); !ok || rec.OrderKey != want {
		t.Fatalf("record = %+v, want it recorded at %q", rec, want)
	}
}

// A ROW THE STORE ALREADY RECORDS keeps its recorded key when it is keyed at
// a moment: the moment decides only a row recorded nowhere.
func TestARowKeyedAtAMomentKeepsItsStoredRank(t *testing.T) {
	// Arrange: another daemon recorded the bubble at a key of its own.
	store := newFakeDurableRows()
	r, _ := daemonOver(t, store)
	_ = feedRows(r, rootFeed())
	recorded := feedorder.Follower(feedorder.EntryBase(feedorder.ClassOwn, 5_000, 0), 3)
	if _, err := store.PutDurableFeedRow(context.Background(), displaystate.DurableFeedRow{
		Workspace: testWorkspace, RowID: childRow("ws-child").GetId().GetValue(), Plane: int(planeLive), OrderKey: recorded, Row: []byte{},
	}); err != nil {
		t.Fatalf("PutDurableFeedRow: %v", err)
	}

	// Act
	r.UpsertDurableAt(testWorkspace, rootFeed(), childRow("ws-child"), time.UnixMilli(9_000))

	// Assert
	rows := feedRows(r, rootFeed())
	if len(rows) != 1 || rows[0].GetOrder().GetKey() != recorded {
		t.Fatalf("rows = %+v, want the bubble at its recorded key %q", rows, recorded)
	}
}

// A ROW ALREADY DRAWN keeps its key when it is published at another moment.
func TestARowAlreadyDrawnKeepsItsKeyAtAnotherMoment(t *testing.T) {
	// Arrange
	r, _ := daemonOver(t, newFakeDurableRows())
	r.UpsertDurableAt(testWorkspace, rootFeed(), childRow("ws-child"), time.UnixMilli(5_000))
	first := feedRows(r, rootFeed())[0].GetOrder().GetKey()

	// Act
	r.UpsertDurableAt(testWorkspace, rootFeed(), childRow("ws-child"), time.UnixMilli(9_000))

	// Assert
	if got := feedRows(r, rootFeed())[0].GetOrder().GetKey(); got != first {
		t.Fatalf("key = %q, want the first key %q", got, first)
	}
}

func TestUpsertDurableAtRefusesTheZeroMoment(t *testing.T) {
	// Arrange
	r, _ := daemonOver(t, newFakeDurableRows())
	defer func() {
		if recover() == nil {
			t.Fatal("UpsertDurableAt took the zero moment, want a panic")
		}
	}()

	// Act
	r.UpsertDurableAt(testWorkspace, rootFeed(), childRow("ws-child"), time.Time{})
}

// readHookRows is a fakeDurableRows that runs READING inside every read of
// the workspace's rows, once the read's answer is taken.
type readHookRows struct {
	*fakeDurableRows
	reading func()
}

func (f *readHookRows) DurableFeedRows(ctx context.Context, id ids.WorkspaceID) ([]displaystate.DurableFeedRow, error) {
	rows, err := f.fakeDurableRows.DurableFeedRows(ctx, id)
	if f.reading != nil {
		f.reading()
	}
	return rows, err
}

// A SUCCESSOR READS A WORKSPACE'S DURABLE ROWS WHILE ITS ELDER STILL DRAWS
// THEM, so what the elder records after that read is taken at the claim
// (2026-12-25: a conflict repair's tab drawn 2s before the transfer was
// missing, and its rows were drawn loose beneath the merge's tabs).
func TestTakeDurableRowsDrawsWhatTheElderDrewSinceTheFirstRead(t *testing.T) {
	for _, tt := range []struct {
		name  string
		first func(elder *resolver)
		then  func(elder *resolver)
	}{
		{name: "a row added", then: func(elder *resolver) {
			elder.UpsertDurable(testWorkspace, rootFeed(), childRow("late"))
		}},
		{name: "a row changed in place", first: func(elder *resolver) {
			elder.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("queued"))
		}, then: func(elder *resolver) {
			elder.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("landed"))
		}},
		{name: "a pinned row settled above a later one", first: func(elder *resolver) {
			elder.UpsertDurablePinned(testWorkspace, rootFeed(), mergeHeadRow("queued"))
		}, then: func(elder *resolver) {
			elder.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("landed"))
			elder.UpsertDurable(testWorkspace, rootFeed(), childRow("late"))
		}},
		{name: "every row dropped by a reset", first: func(elder *resolver) {
			elder.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("queued"))
		}, then: func(elder *resolver) {
			elder.ResetWorkspace(testWorkspace, "a new conversation was bound")
		}},
		{name: "nothing", first: func(elder *resolver) {
			elder.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("queued"))
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			store := newFakeDurableRows()
			elder, _ := daemonOver(t, store)
			if tt.first != nil {
				tt.first(elder)
			}
			successor, _ := daemonOver(t, store)
			_ = feedRows(successor, rootFeed())
			if tt.then != nil {
				tt.then(elder)
			}

			// Act
			successor.TakeDurableRows(testWorkspace)

			// Assert
			got, want := feedRows(successor, rootFeed()), feedRows(elder, rootFeed())
			if len(got) != len(want) {
				t.Fatalf("successor draws %d rows, want the elder's %d", len(got), len(want))
			}
			for i := range want {
				if got[i].GetId().GetValue() != want[i].GetId().GetValue() || got[i].GetOrder().GetKey() != want[i].GetOrder().GetKey() ||
					(got[i].GetOrder().GetPinned() == nil) != (want[i].GetOrder().GetPinned() == nil) || !proto.Equal(got[i].GetActivity(), want[i].GetActivity()) {
					t.Fatalf("row %d = %+v, want the elder's %+v", i, got[i], want[i])
				}
			}
		})
	}
}

func TestTakeDurableRowsKeepsARowThisDaemonPublishedDuringTheRead(t *testing.T) {
	// Arrange: the elder changes the head, and this daemon publishes it anew
	// after the read took its answer.
	rows := newFakeDurableRows()
	elder, _ := daemonOver(t, rows)
	elder.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("queued"))
	store := &readHookRows{fakeDurableRows: rows}
	successor, _ := daemonOver(t, store)
	_ = feedRows(successor, rootFeed())
	elder.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("elder"))
	store.reading = func() {
		storeHold{r: successor}.settle(func() {
			successor.drawDurable(successor.state(testWorkspace), placement{feed: rootFeed()}, mergeHeadRow("own"))
		})
	}

	// Act
	successor.TakeDurableRows(testWorkspace)

	// Assert
	got := feedRows(successor, rootFeed())
	if label := got[0].GetActivity().GetMerge().GetHead().GetBranchLine().GetSource().GetText(); len(got) != 1 || label != "own" {
		t.Fatalf("rows = %+v, want the row this daemon published during the read", got)
	}
}

func TestTakeDurableRowsDrawsNothingInAFeedResetDuringTheRead(t *testing.T) {
	// Arrange
	rows := newFakeDurableRows()
	elder, _ := daemonOver(t, rows)
	store := &readHookRows{fakeDurableRows: rows}
	successor, _ := daemonOver(t, store)
	_ = feedRows(successor, rootFeed())
	elder.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("queued"))
	store.reading = func() {
		storeHold{r: successor}.settle(func() {
			successor.workspaces[testWorkspace] = newWSState(testWorkspace, time.Now())
		})
	}

	// Act
	successor.TakeDurableRows(testWorkspace)

	// Assert
	if got := feedRows(successor, rootFeed()); len(got) != 0 {
		t.Fatalf("rows = %+v, want the reset feed left empty", got)
	}
}

func TestTakeDurableRowsThatCannotBeReadIsAnErrorAndTheRowsStand(t *testing.T) {
	// Arrange
	store := newFakeDurableRows()
	elder, _ := daemonOver(t, store)
	elder.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("queued"))
	successor, log := daemonOver(t, store)
	_ = feedRows(successor, rootFeed())
	store.mu.Lock()
	store.readErr = errors.New("disk gone")
	store.mu.Unlock()

	// Act
	successor.TakeDurableRows(testWorkspace)

	// Assert
	if got := feedRows(successor, rootFeed()); len(got) != 1 {
		t.Fatalf("rows = %+v, want the row drawn before kept", got)
	}
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: opDurable, Message: "the durable rows another daemon recorded could not be read; the rows it drew since this daemon's first read are not drawn"}); !ok {
		t.Fatalf("records = %+v, want the failed read at ERROR", log.Records())
	}
}

// TestARowAnotherDaemonMayHaveWrittenIsWrittenAgain pins that a row this daemon
// recorded is skipped only while the record is known to hold it: what another
// daemon did to it is learned by TakeDurableRows, and a draw while that read
// runs is always written.
func TestARowAnotherDaemonMayHaveWrittenIsWrittenAgain(t *testing.T) {
	unchanged := func(r *resolver) bool {
		return r.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("running"))
	}
	tests := []struct {
		name  string
		other func(other *resolver)
		// during draws the row inside the read rather than after it.
		during bool
		want   bool
	}{
		{name: "nothing was written meanwhile", want: false},
		{name: "the other daemon changed it", want: true, other: func(other *resolver) {
			other.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("other"))
		}},
		{name: "the other daemon's reset dropped it", want: true, other: func(other *resolver) {
			other.ResetWorkspace(testWorkspace, "a new conversation was bound")
		}},
		{name: "it is drawn while the read runs", during: true, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			store := &readHookRows{fakeDurableRows: newFakeDurableRows()}
			r, _ := daemonOver(t, store)
			unchanged(r)
			if tt.other != nil {
				other, _ := daemonOver(t, store.fakeDurableRows)
				_ = feedRows(other, rootFeed())
				tt.other(other)
			}
			var written bool
			if tt.during {
				store.reading = func() {
					storeHold{r: r}.settle(func() {
						write, needed := r.drawDurable(r.state(testWorkspace), placement{feed: rootFeed()}, mergeHeadRow("running"))
						r.queueDurable(write)
						written = needed
					})
				}
			}

			// Act
			r.TakeDurableRows(testWorkspace)
			if !tt.during {
				written = unchanged(r)
			}

			// Assert
			if written != tt.want {
				t.Fatalf("written = %v, want %v", written, tt.want)
			}
			recorded, ok := store.recorded(testWorkspace, mergeHeadRow("").GetId().GetValue())
			decoded := &frontendv1.FeedRow{}
			if err := proto.Unmarshal(recorded.Row, decoded); err != nil || !ok || labelOf(decoded) != "running" {
				t.Fatalf("the record holds %q (found %v, %v), want the row as last drawn", labelOf(decoded), ok, err)
			}
		})
	}
}
