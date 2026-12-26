package feed

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/state/displaystate"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/feedorder"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/pullrefs"
)

// lateDaemon is a daemon over stores of its own, on a clock the test sets.
type lateDaemon struct {
	*resolver
	log   *dlog.TestLogger
	rows  *fakeDurableRows
	pulls *fakePullReferences
	turns *fakeTurnSet
	now   time.Time
}

func newLateDaemon(t *testing.T, adjust func(*Deps)) *lateDaemon {
	t.Helper()
	d := &lateDaemon{rows: newFakeDurableRows(), pulls: newFakePullReferences(), turns: &fakeTurnSet{}, now: time.UnixMilli(1_000_000)}
	d.resolver, d.log = daemonOverWith(t, d.rows, func(deps *Deps) {
		deps.Now = func() time.Time { return d.now }
		deps.PullReferences = d.pulls
		deps.RolledBack = d.turns
		if adjust != nil {
			adjust(deps)
		}
	})
	return d
}

// release releases the test workspace, a while after what was drawn before.
func (d *lateDaemon) release() {
	d.now = d.now.Add(time.Minute)
	d.ReleaseWorkspace(testWorkspace)
}

// assertKeepsNothing fails when D holds anything for the released workspace.
func (d *lateDaemon) assertKeepsNothing(t *testing.T) {
	t.Helper()
	if left := tablesHolding(d.resolver, testWorkspace); len(left) != 0 {
		t.Fatalf("%v still hold the released workspace", left)
	}
	mark, _ := d.releasedMark(testWorkspace)
	if mark.draining != nil || mark.pulls != nil {
		t.Fatalf("mark = %+v, want no state and no lent pull requests", mark)
	}
}

// drawnRecord decodes row ID as D's store holds it.
func (d *lateDaemon) drawnRecord(t *testing.T, id string) (*frontendv1.FeedRow, displaystate.DurableFeedRow) {
	t.Helper()
	recorded, ok := d.rows.recorded(testWorkspace, id)
	if !ok {
		t.Fatalf("row %q is not recorded", id)
	}
	row := &frontendv1.FeedRow{}
	if err := proto.Unmarshal(recorded.Row, row); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return row, recorded
}

// namedHeadRow is another merge head of the root feed, named ID.
func namedHeadRow(id string) *frontendv1.FeedRow {
	row := mergeHeadRow(id)
	row.Id = testEncode(feedid.Ref{WS: testWorkspace, Feed: rootFeed(), Row: feedid.RowKey{Kind: feedid.KindMergeTab, ID: id, Sub: "head"}})
	return row
}

// TestALateDurableRowIsRecordedAsTheServedWorkspacesIs makes the same calls on
// a daemon that serves the workspace and on one that released it, and asserts
// that their stores hold the same.
func TestALateDurableRowIsRecordedAsTheServedWorkspacesIs(t *testing.T) {
	child := time.UnixMilli(900_000)
	tests := []struct {
		name    string
		arrange func(r *resolver)
		late    func(r *resolver)
	}{
		{"a row recorded before keeps its rank and the moment it was first drawn",
			func(r *resolver) {
				push(r, stateRunning)
				r.UpsertDurable(testWorkspace, rootFeed(), namedHeadRow("after"))
			},
			func(r *resolver) { push(r, stateAbandoned) }},
		{"a pinned head settles after the newest recorded row",
			func(r *resolver) {
				r.UpsertDurable(testWorkspace, rootFeed(), namedHeadRow("before"))
				r.UpsertDurablePinned(testWorkspace, rootFeed(), stateHead(stateRunning))
			},
			func(r *resolver) { push(r, stateAbandoned) }},
		{"a row never recorded",
			func(r *resolver) { push(r, stateRunning) },
			func(r *resolver) { r.UpsertDurable(testWorkspace, rootFeed(), namedHeadRow("new")) }},
		{"the first row of a feed that holds none",
			func(*resolver) {},
			func(r *resolver) { push(r, stateRunning) }},
		{"a new row published twice",
			func(*resolver) {},
			func(r *resolver) { push(r, stateRunning); push(r, stateSuccess) }},
		{"two rows keyed at one moment",
			func(r *resolver) { r.UpsertDurableAt(testWorkspace, rootFeed(), namedHeadRow("first"), child) },
			func(r *resolver) { r.UpsertDurableAt(testWorkspace, rootFeed(), namedHeadRow("second"), child) }},
		{"a row first drawn pinned, then settled",
			func(r *resolver) { r.UpsertDurable(testWorkspace, rootFeed(), namedHeadRow("before")) },
			func(r *resolver) {
				r.UpsertDurablePinned(testWorkspace, rootFeed(), stateHead(stateRunning))
				push(r, stateSuccess)
			}},
		{"a tab of a merge's own feed",
			func(r *resolver) {
				push(r, stateRunning)
				feed, tab := mergeTabRow()
				r.UpsertDurable(testWorkspace, feed, tab)
			},
			func(r *resolver) {
				feed, tab := mergeTabRow()
				tab.Id = testEncode(feedid.Ref{WS: testWorkspace, Feed: feed, Row: feedid.RowKey{Kind: feedid.KindMergeTab, ID: "lease-7", Sub: "tests:2"}})
				r.UpsertDurable(testWorkspace, feed, tab)
			}},
		{"the reader's fold stands over a later publication",
			func(r *resolver) { push(r, stateRunning); readerFolds(r, true) },
			func(r *resolver) { push(r, stateAbandoned) }},
		{"a merge bubble folded late",
			func(r *resolver) { push(r, stateAbandoned) },
			func(r *resolver) { readerFolds(r, true) }},
		{"a sent prompt, linked as the workspace's text is",
			func(r *resolver) {
				r.SetPullTarget(testWorkspace, &pullrefs.Target{Owner: "acme", Repo: "webapp"})
				r.SentPrompt(testWorkspace, "k-1", SaidText("see "+gns613URL), sentToOne(SentFate{}))
			},
			func(r *resolver) {
				r.SentPrompt(testWorkspace, "k-2", SaidText("#613 and #7, after https://github.com/acme/api/pull/9"), sentToOne(SentFate{Queued: true}))
			}},
		{"a sent prompt after the pull request target moved",
			func(*resolver) {},
			func(r *resolver) {
				r.SetPullTarget(testWorkspace, &pullrefs.Target{Owner: "acme", Repo: "moved"})
				r.SentPrompt(testWorkspace, "k-1", SaidText("#7"), sentToOne(SentFate{}))
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			served, released := newLateDaemon(t, nil), newLateDaemon(t, nil)
			tt.arrange(served.resolver)
			tt.arrange(released.resolver)
			served.now = served.now.Add(time.Minute)
			released.release()

			// Act.
			tt.late(served.resolver)
			tt.late(released.resolver)

			// Assert.
			want, got := served.rows.rows[testWorkspace], released.rows.rows[testWorkspace]
			if wantIDs, gotIDs := slices.Sorted(maps.Keys(want)), slices.Sorted(maps.Keys(got)); len(want) == 0 || !slices.Equal(gotIDs, wantIDs) {
				t.Fatalf("recorded rows = %v, want %v", gotIDs, wantIDs)
			}
			for id := range want {
				wantRow, wantRecord := served.drawnRecord(t, id)
				gotRow, gotRecord := released.drawnRecord(t, id)
				if !proto.Equal(gotRow, wantRow) {
					t.Errorf("row %s = %v\nwant %v", id, gotRow, wantRow)
				}
				if gotRecord.Plane != wantRecord.Plane || gotRecord.OrderKey != wantRecord.OrderKey || gotRecord.SettledFrom != wantRecord.SettledFrom {
					t.Errorf("row %s stands at %d %q from %q, want %d %q from %q", id, gotRecord.Plane, gotRecord.OrderKey, gotRecord.SettledFrom,
						wantRecord.Plane, wantRecord.OrderKey, wantRecord.SettledFrom)
				}
			}
			if !reflect.DeepEqual(released.pulls.refs, served.pulls.refs) {
				t.Errorf("recorded pull requests = %+v, want %+v", released.pulls.refs, served.pulls.refs)
			}
			for _, record := range released.log.Records() {
				if record.Level == "error" {
					t.Errorf("recorded an error: %+v", record)
				}
				if strings.Contains(record.Message, "drew this workspace's durable rows again") {
					t.Errorf("a late write was recorded as a restore: %+v", record)
				}
			}
			if !hasRecordIn(released.log, "debug", opRelease) {
				t.Error("no record says the row was recorded for the serving daemon")
			}
			released.assertKeepsNothing(t)
		})
	}
}

func TestALateRowNewToABookIsKeyedAtTheMomentItIsMade(t *testing.T) {
	// Arrange: the store holds an older row of the conversation's own book.
	d := newLateDaemon(t, func(deps *Deps) { deps.History = &fakeHistory{pageSize: 1} })
	d.UpsertDurable(testWorkspace, rootFeed(), namedHeadRow("before"))
	d.release()

	// Act.
	push(d.resolver, stateAbandoned)

	// Assert.
	_, recorded := d.drawnRecord(t, stateHead(stateAbandoned).GetId().GetValue())
	if at, ok, err := feedorder.AtMs(recorded.OrderKey); err != nil || !ok || at != d.now.UnixMilli() {
		t.Fatalf("the row is keyed at %d (%t, %v), want the moment %d", at, ok, err, d.now.UnixMilli())
	}
}

func TestALateRowIsPublishedToNoTail(t *testing.T) {
	// Arrange.
	h := drawnWorkspace(t)
	store := newFakeDurableRows()
	h.resolver.deps.DurableRows = store
	rows, end := h.openTail("reader-1")
	h.resolver.ReleaseWorkspace(testWorkspace)

	// Act.
	push(h.resolver, stateAbandoned)

	// Assert.
	if _, ok := store.recorded(testWorkspace, stateHead(stateAbandoned).GetId().GetValue()); !ok {
		t.Fatal("the row was not recorded")
	}
	if sent := endTail(rows, end); len(sent) != 0 {
		t.Fatalf("the tail was sent %+v, want nothing", sent)
	}
	h.assertNothingHeld(testWorkspace)
}

func TestALateRowTheStoreRefusesIsAnError(t *testing.T) {
	// Arrange.
	d := newLateDaemon(t, nil)
	d.release()
	d.rows.putErr = errors.New("disk full")

	// Act.
	push(d.resolver, stateAbandoned)

	// Assert.
	if len(d.rows.rows[testWorkspace]) != 0 || !hasRecordIn(d.log, "error", opDurable) {
		t.Fatalf("records = %+v, want the failed write recorded", d.log.Records())
	}
	d.assertKeepsNothing(t)
}

func TestALateRowWhoseRecordCannotBeReadIsStillWrittenAndIsAnError(t *testing.T) {
	// Arrange.
	d := newLateDaemon(t, nil)
	d.release()
	d.rows.readErr = errors.New("busy")

	// Act.
	push(d.resolver, stateAbandoned)

	// Assert.
	d.drawnRecord(t, stateHead(stateAbandoned).GetId().GetValue())
	if !hasRecordIn(d.log, "error", opDurable) {
		t.Fatalf("records = %+v, want the failed read recorded", d.log.Records())
	}
	d.assertKeepsNothing(t)
}

func TestALateRowIsRankedWithoutAPlaceThatCannotBeRead(t *testing.T) {
	tests := []struct {
		name   string
		stored displaystate.DurableFeedRow
	}{
		{"its key is no order key", displaystate.DurableFeedRow{RowID: namedHeadRow("bad").GetId().GetValue(), OrderKey: "x"}},
		{"its id names no feed", displaystate.DurableFeedRow{RowID: "", OrderKey: "x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			d := newLateDaemon(t, nil)
			d.release()
			d.rows.rows[testWorkspace] = map[string]displaystate.DurableFeedRow{tt.stored.RowID: tt.stored}

			// Act.
			push(d.resolver, stateAbandoned)

			// Assert.
			d.drawnRecord(t, stateHead(stateAbandoned).GetId().GetValue())
			if !hasRecordIn(d.log, "error", opRelease) {
				t.Fatalf("records = %+v, want the unreadable place recorded", d.log.Records())
			}
		})
	}
}

func TestALateRowWithNoStoreIsRecordedAsRefused(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.resolver.deps.DurableRows = nil
	h.resolver.ReleaseWorkspace(testWorkspace)

	// Act.
	push(h.resolver, stateAbandoned)

	// Assert.
	if !h.hasRecordWith("debug", opRelease, "call", "UpsertDurable") {
		t.Fatalf("records = %+v, want the refused call recorded", h.records())
	}
	h.assertNothingHeld(testWorkspace)
}

// releasingRows releases the workspace while a durable row's rank is read.
type releasingRows struct {
	*fakeDurableRows
	release func()
}

func (f releasingRows) DurableFeedRowRank(ctx context.Context, ws ids.WorkspaceID, id string) (int, string, bool, error) {
	f.release()
	return f.fakeDurableRows.DurableFeedRowRank(ctx, ws, id)
}

func TestARowWhoseWorkspaceIsReleasedBeforeItIsDrawnIsStillRecorded(t *testing.T) {
	// Arrange.
	var r *resolver
	store := releasingRows{fakeDurableRows: newFakeDurableRows()}
	store.release = func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.release(testWorkspace)
	}
	r, _ = daemonOver(t, store)

	// Act.
	push(r, stateRunning)

	// Assert.
	if _, ok := store.recorded(testWorkspace, stateHead(stateRunning).GetId().GetValue()); !ok {
		t.Fatal("the row was not recorded")
	}
	if left := tablesHolding(r, testWorkspace); len(left) != 0 {
		t.Fatalf("%v still hold the released workspace", left)
	}
}

func TestALateFoldAnswersWhetherTheStoreHoldsTheMergeHead(t *testing.T) {
	head := stateHead(stateAbandoned).GetId()
	tests := []struct {
		name    string
		arrange func(d *lateDaemon)
		want    MergeFoldOutcome
		// failure is the operation of the one ERROR recorded, empty for none.
		failure string
	}{
		{"a recorded head", func(d *lateDaemon) { push(d.resolver, stateAbandoned) }, MergeFoldKept, ""},
		{"no head", func(*lateDaemon) {}, MergeFoldNoHead, ""},
		{"a store that cannot be read", func(d *lateDaemon) {
			push(d.resolver, stateAbandoned)
			d.rows.readErr = errors.New("busy")
		}, MergeFoldStoreFailed, opRelease},
		{"a store that refuses the write", func(d *lateDaemon) {
			push(d.resolver, stateAbandoned)
			d.rows.putErr = errors.New("disk full")
		}, MergeFoldStoreFailed, opDurable},
		{"a recorded head that cannot be read back", func(d *lateDaemon) {
			push(d.resolver, stateAbandoned)
			d.rows.rows[testWorkspace][head.GetValue()] = displaystate.DurableFeedRow{
				Workspace: testWorkspace, RowID: head.GetValue(), OrderKey: "a", Row: []byte{0xff},
			}
		}, MergeFoldStoreFailed, opDurable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			d := newLateDaemon(t, nil)
			tt.arrange(d)
			d.release()

			// Act.
			got := d.SetMergeFold(testWorkspace, head, true)

			// Assert.
			if got != tt.want {
				t.Fatalf("SetMergeFold = %d, want %d", got, tt.want)
			}
			var failures []string
			for _, record := range dlog.FilterRecords(d.log.Records(), dlog.RecordQuery{Level: "error"}) {
				failures = append(failures, record.Operation)
			}
			if strings.Join(failures, " ") != tt.failure {
				t.Fatalf("errors recorded under %q, want %q", failures, tt.failure)
			}
			if kept := hasRecordIn(d.log, "debug", opRelease); tt.want == MergeFoldKept && !kept {
				t.Fatalf("records = %+v, want the late write at debug", d.log.Records())
			}
			d.assertKeepsNothing(t)
		})
	}
}

func TestALateRollbackIsRecordedForTheServingDaemon(t *testing.T) {
	failed := errors.New("disk full")
	tests := []struct {
		name  string
		store func(d *lateDaemon)
		err   error
		turns []ids.TurnID
		level string
	}{
		{"recorded", func(*lateDaemon) {}, nil, []ids.TurnID{"turn-1"}, "debug"},
		{"a store that fails", func(d *lateDaemon) { d.turns.putErr = failed }, failed, nil, "error"},
		{"no store", func(d *lateDaemon) { d.deps.RolledBack = nil }, nil, nil, "debug"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			d := newLateDaemon(t, nil)
			d.release()
			tt.store(d)

			// Act.
			err := d.RollBackTurns(testWorkspace, []ids.TurnID{"turn-1"})

			// Assert.
			if !errors.Is(err, tt.err) || !slices.Equal(d.turns.turns, tt.turns) {
				t.Fatalf("err = %v, recorded = %v; want %v and %v", err, d.turns.turns, tt.err, tt.turns)
			}
			if !hasRecordIn(d.log, tt.level, opRelease) {
				t.Fatalf("records = %+v, want one at %s", d.log.Records(), tt.level)
			}
			d.assertKeepsNothing(t)
		})
	}
}
