package feed

import (
	"maps"
	"reflect"
	"slices"
	"testing"

	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// onePlacement answers the one placement record in RECORDS, failing when there
// is not exactly one.
func onePlacement(t *testing.T, records []dlog.Record) dlog.Record {
	t.Helper()
	placed := dlog.FilterRecords(records, dlog.RecordQuery{Level: "info", Operation: opRowPlaced})
	if len(placed) != 1 {
		t.Fatalf("placement records = %+v, want exactly 1", placed)
	}
	return placed[0]
}

// runRows answers a run record's rows by id, in placement order.
func runRows(t *testing.T, record dlog.Record) []string {
	t.Helper()
	rows, ok := record.Context["rows"].([]dlog.Context)
	if !ok {
		t.Fatalf("rows = %T, want a run's rows; context = %+v", record.Context["rows"], record.Context)
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, row["row"].(string))
	}
	return out
}

func TestAPagesRowsAreOneRecord(t *testing.T) {
	// Arrange.
	h := newHarness(t)

	// Act.
	h.replay(placedPage(&conversationv1.HistoryFloor{},
		pagedEntry{atMs: 300, entry: promptEntry("turn-3", "the third")},
		pagedEntry{atMs: 200, entry: promptEntry("turn-2", "the second")},
		pagedEntry{atMs: 100, entry: promptEntry("turn-1", "the first")},
	))

	// Assert: every row, oldest first as the page draws them, in one record.
	record := onePlacement(t, h.records())
	want := []string{h.promptRowID("turn-1"), h.promptRowID("turn-2"), h.promptRowID("turn-3")}
	if got := runRows(t, record); !slices.Equal(got, want) || record.Context["count"] != 3 {
		t.Fatalf("rows = %v, count = %v, want %v and 3", got, record.Context["count"], want)
	}
	if record.Context["plane"] != "history" || record.Context["how"] != "entry" {
		t.Fatalf("context = %+v, want the plane and how every row shares stated once", record.Context)
	}
}

func TestRestoredDurableRowsAreCountedAndNotListed(t *testing.T) {
	// Arrange: a predecessor recorded a head and its tab, on two feeds.
	store := newFakeDurableRows()
	first, _ := daemonOver(t, store)
	head := mergeHeadRow("landed")
	first.UpsertDurable(testWorkspace, rootFeed(), head)
	tabFeed, tab := mergeTabRow()
	first.UpsertDurable(testWorkspace, tabFeed, tab)

	// Act.
	second, log := daemonOver(t, store)
	feedRows(second, rootFeed())

	// Assert: both rows are counted, and the two ends of the run are the two.
	record := onePlacement(t, log.Records())
	if _, listed := record.Context["rows"]; listed || record.Context["count"] != 2 {
		t.Fatalf("context = %+v, want 2 rows counted and none listed", record.Context)
	}
	ends := []string{}
	for _, end := range []string{"first_row", "last_row"} {
		ends = append(ends, record.Context[end].(dlog.Context)["row"].(string))
	}
	want := []string{head.GetId().GetValue(), tab.GetId().GetValue()}
	slices.Sort(ends)
	slices.Sort(want)
	if !slices.Equal(ends, want) {
		t.Fatalf("ends = %v, want %v", ends, want)
	}
}

func TestAHoldsRowsDrawnAgainAreApartFromTheOthers(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.resolver.prime(testWorkspace)

	// Act: one hold restores two rows and one that superseded another, and
	// places two for the first time.
	h.resolver.mu.Lock()
	h.resolver.notePlaced(&placedRow{ws: testWorkspace, row: "old-1", recorded: true})
	h.resolver.notePlaced(&placedRow{ws: testWorkspace, row: "new-1"})
	h.resolver.notePlaced(&placedRow{ws: testWorkspace, row: "old-2", recorded: true})
	h.resolver.notePlaced(&placedRow{ws: testWorkspace, row: "old-3", recorded: true, supersedes: "think-1"})
	h.resolver.notePlaced(&placedRow{ws: testWorkspace, row: "new-2"})
	h.resolver.mu.Unlock()

	// Assert: only the rows that repeat what is on record go unlisted.
	records := h.recordsAt("info", opRowPlaced)
	if len(records) != 2 || records[0].Context["count"] != 2 || records[0].Context["rows"] != nil {
		t.Fatalf("records = %+v, want the two drawn again counted, then the others", records)
	}
	if got := runRows(t, records[1]); !slices.Equal(got, []string{"new-1", "old-3", "new-2"}) {
		t.Fatalf("rows = %v, want every row that states something new", got)
	}
}

func TestALonePlacementKeepsARecordOfItsOwnFields(t *testing.T) {
	// Arrange.
	h := newHarness(t)

	// Act.
	h.deliverPrompt("turn-1", "hello")

	// Assert.
	got := slices.Sorted(maps.Keys(onePlacement(t, h.records()).Context))
	want := []string{"feed", "how", "index", "key", "plane", "quiet", "row", "seq", "turn", "workspace_id"}
	if !slices.Equal(got, want) {
		t.Fatalf("fields = %v, want %v", got, want)
	}
}

func TestARestatedRowIsNoPlacement(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.deliverPrompt("turn-1", "hello")

	// Act: the same prompt again.
	h.deliverPrompt("turn-1", "hello")

	// Assert: the first draw's record is the only one.
	onePlacement(t, h.records())
}

func TestTwoHoldsPlacementsAreTwoRecords(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.sendAt(settledResponse("unit-1", "one"), 100)

	// Act.
	h.sendAt(settledResponse("unit-2", "two"), 200)

	// Assert: the second hold names its own row alone.
	records := h.recordsAt("info", opRowPlaced)
	if len(records) != 2 || records[1].Context["row"] != h.responseRowID("unit-2") {
		t.Fatalf("records = %+v, want one for each hold", records)
	}
}

func TestAHoldAPanicEndsRecordsTheRowsItPlaced(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.resolver.prime(testWorkspace)

	// Act: the entry places a row and panics before it returns.
	func() {
		defer func() { _ = recover() }()
		h.resolver.mu.Lock()
		defer h.resolver.mu.Unlock()
		h.resolver.notePlaced(&placedRow{ws: testWorkspace, row: "row-1"})
		panic("the entry failed")
	}()

	// Assert.
	if got := onePlacement(t, h.records()).Context["row"]; got != "row-1" {
		t.Fatalf("row = %v, want row-1", got)
	}
}

func TestAHoldsRowsAreRecordedPerWorkspace(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	other := ids.WorkspaceID("ws-2")
	h.resolver.prime(testWorkspace)
	h.resolver.prime(other)

	// Act: one hold places rows of two workspaces, interleaved.
	h.resolver.mu.Lock()
	h.resolver.notePlaced(&placedRow{ws: other, row: "b-1"})
	h.resolver.notePlaced(&placedRow{ws: testWorkspace, row: "a-1"})
	h.resolver.notePlaced(&placedRow{ws: other, row: "b-2"})
	h.resolver.mu.Unlock()

	// Assert: the first workspace placed is recorded first, whole.
	records := h.recordsAt("info", opRowPlaced)
	if len(records) != 2 {
		t.Fatalf("records = %+v, want one per workspace", records)
	}
	if got := runRows(t, records[0]); !slices.Equal(got, []string{"b-1", "b-2"}) || records[1].Context["row"] != "a-1" {
		t.Fatalf("records = %+v, want ws-2's two rows, then the other's one", records)
	}
}

func TestARowPlacedOutsideAHoldPanics(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	defer func() {
		// Assert.
		if recover() == nil {
			t.Fatal("a row placed with the mutex free was accepted; its record would never be written")
		}
	}()

	// Act.
	h.resolver.notePlaced(&placedRow{ws: testWorkspace, row: "row-1"})
}

func TestRunContextStatesASharedFieldOnceAndADifferingOnePerRow(t *testing.T) {
	base := placedRow{feed: "root", plane: "live", how: "inherited", turn: "turn-1"}
	row := func(id string, change func(*placedRow)) *placedRow {
		p := base
		p.row, p.key = id, "key-"+id
		if change != nil {
			change(&p)
		}
		return &p
	}
	own := func(id string, extra dlog.Context) dlog.Context {
		return dlog.Merge(dlog.Context{"row": id, "key": "key-" + id, "index": 0, "seq": uint64(0)}, extra)
	}
	tests := []struct {
		name string
		run  []*placedRow
		want dlog.Context
	}{
		{
			name: "every field shared",
			run:  []*placedRow{row("a", nil), row("b", nil)},
			want: dlog.Context{
				"feed": "root", "plane": "live", "how": "inherited", "turn": "turn-1", "quiet": false,
				"rows": []dlog.Context{own("a", nil), own("b", nil)},
			},
		},
		{
			name: "the feed differs",
			run:  []*placedRow{row("a", nil), row("b", func(p *placedRow) { p.feed = "agent:x" })},
			want: dlog.Context{
				"plane": "live", "how": "inherited", "turn": "turn-1", "quiet": false,
				"rows": []dlog.Context{own("a", dlog.Context{"feed": "root"}), own("b", dlog.Context{"feed": "agent:x"})},
			},
		},
		{
			name: "a field differs on the middle row alone",
			run:  []*placedRow{row("a", nil), row("b", func(p *placedRow) { p.turn = "" }), row("c", nil)},
			want: dlog.Context{
				"feed": "root", "plane": "live", "how": "inherited", "quiet": false,
				"rows": []dlog.Context{
					own("a", dlog.Context{"turn": "turn-1"}), own("b", dlog.Context{"turn": ""}), own("c", dlog.Context{"turn": "turn-1"}),
				},
			},
		},
		{
			name: "what a placement changed is its own row's",
			run: []*placedRow{row("a", nil), row("b", func(p *placedRow) {
				p.supersedes, p.provesInterim = "think-1", "prose-1"
			})},
			want: dlog.Context{
				"feed": "root", "plane": "live", "how": "inherited", "turn": "turn-1", "quiet": false,
				"rows": []dlog.Context{
					own("a", nil), own("b", dlog.Context{"supersedes": "think-1", "proves_interim": "prose-1"}),
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got := runContext(tt.run)

			// Assert.
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("context = %+v\nwant %+v", got, tt.want)
			}
		})
	}
}
