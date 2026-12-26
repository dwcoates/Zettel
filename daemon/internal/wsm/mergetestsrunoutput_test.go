package wsm

import (
	"bytes"
	"context"
	"database/sql"
	"maps"
	"reflect"
	"strings"
	"testing"

	frontendv1 "zettel/proto/frontend/v1"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/feedorder"
	"zettel/daemon/internal/lastdaemon/lastdaemontest"
)

// runOutput is a run's painted output: SUITES, each with one span of its text.
func runOutput(suites ...[2]string) *frontendv1.FeedMergeTestsRunPaintedOutput {
	out := &frontendv1.FeedMergeTestsRunPaintedOutput{}
	for _, suite := range suites {
		out.Suites = append(out.Suites, &frontendv1.FeedMergeTestSuitePaintedOutput{SuiteName: suite[0],
			Spans: []*frontendv1.FeedMergeTestSpan{{Text: suite[1], PaintClass: "ansi-fg-red"}}})
	}
	return out
}

// inlineRun is run row ID at KEY as the build before layout 271 stored it: one
// suite with TEXT painted inline, and one that printed nothing.
func inlineRun(id, key, text string) *frontendv1.FeedRow {
	return &frontendv1.FeedRow{Id: &frontendv1.FeedId{Value: id}, Order: feedorder.RowOrder(key), Row: &frontendv1.FeedRow_MergeTab{
		MergeTab: &frontendv1.FeedMergeTab{Kind: &frontendv1.FeedMergeTab_TestsRun{TestsRun: &frontendv1.FeedMergeTabTestsRun{
			Output: &frontendv1.FeedMergeTestsRunOutput{Suites: []*frontendv1.FeedMergeTestSuite{
				{Name: "daemon", Output: runOutput([2]string{"daemon", text}).GetSuites()[0].GetSpans()}, {Name: "ert"},
			}},
		}}},
	}}
}

// inlineRunRow is inlineRun as a durable row of workspace WS.
func inlineRunRow(ws WorkspaceID, id, key, text string) DurableFeedRow {
	return DurableFeedRow{Workspace: ws, RowID: id, Plane: 2, OrderKey: key, Row: marshalledOrPanic(inlineRun(id, key, text))}
}

// requireSplit fails unless the one stored row of WS is a run marked as having
// stored output for daemon alone, with none inline, and TEXT is what is stored
// under it.
func requireSplit(t *testing.T, db DB, ws WorkspaceID, id, text string) {
	t.Helper()
	rows, err := db.DurableFeedRows(context.Background(), ws)
	if err != nil || len(rows) != 1 {
		t.Fatalf("DurableFeedRows = %d rows, %v; want the one run", len(rows), err)
	}
	row, _, err := DecodeDurableFeedRow(rows[0].Row)
	if err != nil {
		t.Fatalf("the stored run does not decode: %v", err)
	}
	suites := row.GetMergeTab().GetTestsRun().GetOutput().GetSuites()
	if len(suites) != 2 || suites[0].GetOutputStored() == nil || len(suites[0].GetOutput()) != 0 || suites[1].GetOutputStored() != nil {
		t.Fatalf("the stored run's suites are %v, want daemon alone marked and no output inline", suites)
	}
	output, found, err := db.MergeTestsRunOutput(context.Background(), ws, id)
	if want := runOutput([2]string{"daemon", text}); err != nil || !found || !proto.Equal(output, want) {
		t.Fatalf("the stored output = %v, %v, %v; want %v", output, found, err, want)
	}
}

func TestPutMergeTestsRunOutputRoundTrips(t *testing.T) {
	tests := []struct {
		name string
		puts []*frontendv1.FeedMergeTestsRunPaintedOutput
		want *frontendv1.FeedMergeTestsRunPaintedOutput
	}{
		{name: "one run's output", puts: []*frontendv1.FeedMergeTestsRunPaintedOutput{runOutput([2]string{"daemon", "FAIL a"}, [2]string{"ert", "ok"})},
			want: runOutput([2]string{"daemon", "FAIL a"}, [2]string{"ert", "ok"})},
		{name: "a second store replaces the first", puts: []*frontendv1.FeedMergeTestsRunPaintedOutput{runOutput([2]string{"daemon", "old"}), runOutput([2]string{"daemon", "new"})},
			want: runOutput([2]string{"daemon", "new"})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			ws := testWorkspace(t, s)

			// Act
			for _, output := range tt.puts {
				if _, err := s.PutMergeTestsRunOutput(context.Background(), ws.ID, "run-1", output); err != nil {
					t.Fatalf("PutMergeTestsRunOutput: %v", err)
				}
			}
			got, found, err := s.MergeTestsRunOutput(context.Background(), ws.ID, "run-1")

			// Assert
			if err != nil || !found || !proto.Equal(got, tt.want) {
				t.Fatalf("MergeTestsRunOutput = %v, %v, %v; want %v", got, found, err, tt.want)
			}
		})
	}
}

func TestPutMergeTestsRunOutputStoresItCompressed(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ws := testWorkspace(t, s)
	output := runOutput([2]string{"daemon", strings.Repeat("--- PASS: TestAThing (0.00s)\n", 1000)})

	// Act
	stored, err := s.PutMergeTestsRunOutput(context.Background(), ws.ID, "run-1", output)

	// Assert
	if err != nil || !stored {
		t.Fatalf("PutMergeTestsRunOutput = %v, %v; want it stored", stored, err)
	}
	if stored := scalar[int](t, s, `SELECT length(output) FROM merge_tests_run_outputs`); stored*10 > proto.Size(output) {
		t.Fatalf("stored %d bytes of a %d byte output, want it compressed", stored, proto.Size(output))
	}
}

func TestPutMergeTestsRunOutputRefusesOutputNoRowMarks(t *testing.T) {
	tests := []struct {
		name   string
		output *frontendv1.FeedMergeTestsRunPaintedOutput
	}{
		{name: "no suite", output: runOutput()},
		{name: "a suite with no name", output: runOutput([2]string{"", "text"})},
		{name: "a suite with no spans", output: &frontendv1.FeedMergeTestsRunPaintedOutput{Suites: []*frontendv1.FeedMergeTestSuitePaintedOutput{{SuiteName: "daemon"}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := testStore(t)
			ws := testWorkspace(t, s)

			// Act
			stored, err := s.PutMergeTestsRunOutput(context.Background(), ws.ID, "run-1", tt.output)

			// Assert
			if err == nil || stored {
				t.Fatalf("PutMergeTestsRunOutput = %v, %v; want a refusal", stored, err)
			}
			if n := scalar[int](t, s, `SELECT count(*) FROM merge_tests_run_outputs`); n != 0 {
				t.Fatalf("%d outputs stored after the refusal, want none", n)
			}
			record, ok := recordFor(log, "daemon.wsm.put_merge_tests_run_output", "error", "refused a merge's test output that could not be read back")
			if !ok || record.Context["row"] != "run-1" || record.Context["error"] != err.Error() {
				t.Fatalf("records = %v, want the refusal at ERROR naming the row and the cause", log.Records())
			}
		})
	}
}

func TestMergeTestsRunOutputOfARunWithNoneIsNotFound(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ws := testWorkspace(t, s)
	if _, err := s.PutMergeTestsRunOutput(context.Background(), ws.ID, "run-1", runOutput([2]string{"daemon", "text"})); err != nil {
		t.Fatalf("PutMergeTestsRunOutput: %v", err)
	}

	// Act
	got, found, err := s.MergeTestsRunOutput(context.Background(), ws.ID, "run-2")

	// Assert
	if err != nil || found || got != nil {
		t.Fatalf("MergeTestsRunOutput = %v, %v, %v; want nothing found", got, found, err)
	}
}

func TestMergeTestsRunOutputThatDoesNotReadBackIsAnError(t *testing.T) {
	// Arrange
	s, log := testStore(t)
	ws := testWorkspace(t, s)
	corrupt(t, s, `INSERT INTO merge_tests_run_outputs (workspace_id, row_id, output) VALUES (?, 'run-1', x'ff')`, ws.ID)

	// Act
	got, found, err := s.MergeTestsRunOutput(context.Background(), ws.ID, "run-1")

	// Assert
	if err == nil || found || got != nil {
		t.Fatalf("MergeTestsRunOutput = %v, %v, %v; want an error", got, found, err)
	}
	if record, ok := recordFor(log, "daemon.wsm.merge_tests_run_output", "error", "a merge's stored test output does not read back"); !ok || record.Context["row"] != "run-1" {
		t.Fatalf("records = %v, want the damage at ERROR naming the row", log.Records())
	}
}

func TestMergeTestsRunOutputGoesWithItsWorkspace(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ws := testWorkspace(t, s)
	if _, err := s.PutMergeTestsRunOutput(context.Background(), ws.ID, "run-1", runOutput([2]string{"daemon", "text"})); err != nil {
		t.Fatalf("PutMergeTestsRunOutput: %v", err)
	}

	// Act
	if _, err := s.Forget(context.Background(), ws.ID); err != nil {
		t.Fatalf("Forget: %v", err)
	}

	// Assert
	if n := scalar[int](t, s, `SELECT count(*) FROM merge_tests_run_outputs`); n != 0 {
		t.Fatalf("%d outputs outlived their workspace, want none", n)
	}
}

func TestClearDurableFeedRowsKeepsTheRunsOutput(t *testing.T) {
	// Arrange: a merge still running redraws its settled runs into the feed a
	// conversation reset cleared, marked as before.
	s, _ := testStore(t)
	ws := testWorkspace(t, s)
	if _, err := s.PutDurableFeedRow(context.Background(), inlineRunRow(ws.ID, "run-1", "2.a", "FAIL a")); err != nil {
		t.Fatalf("PutDurableFeedRow: %v", err)
	}

	// Act
	if err := s.ClearDurableFeedRows(context.Background(), ws.ID); err != nil {
		t.Fatalf("ClearDurableFeedRows: %v", err)
	}

	// Assert
	if _, found, err := s.MergeTestsRunOutput(context.Background(), ws.ID, "run-1"); err != nil || !found {
		t.Fatalf("MergeTestsRunOutput = %v, %v; want the output kept", found, err)
	}
}

func TestPutDurableFeedRowSplitsARunThatCarriesItsOutputInline(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ws := testWorkspace(t, s)

	// Act
	_, err := s.PutDurableFeedRow(context.Background(), inlineRunRow(ws.ID, "run-1", "2.a", "FAIL a"))

	// Assert
	if err != nil {
		t.Fatalf("PutDurableFeedRow: %v", err)
	}
	requireSplit(t, s, ws.ID, "run-1", "FAIL a")
}

// TestPrepareRow covers what a row is before it is stored: the caller's row as
// it was given, with a split beside it only when it carries output inline.
func TestPrepareRow(t *testing.T) {
	tests := []struct {
		name      string
		row       DurableFeedRow
		wantSplit bool
		wantErr   bool
	}{
		{name: "a run with its output inline is split", row: inlineRunRow("ws-1", "run-1", "2.a", "FAIL a"), wantSplit: true},
		{name: "a row with no output is not", row: durableRow("ws-1", "row-1", "2.a", "x")},
		{name: "a row that could not be drawn again is refused", row: durableRow("ws-1", "row-1", "", "x"), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := prepareRow(tt.row)

			// Assert
			if (err != nil) != tt.wantErr {
				t.Fatalf("prepareRow error = %v, want one: %v", err, tt.wantErr)
			}
			if (got.split != nil) != tt.wantSplit {
				t.Fatalf("split = %v, want one: %v", got.split, tt.wantSplit)
			}
			if !tt.wantErr && !reflect.DeepEqual(got.DurableFeedRow, tt.row) {
				t.Fatalf("the prepared row is %+v, want the row as given, %+v", got.DurableFeedRow, tt.row)
			}
		})
	}
}

func TestPutDurableFeedRowThatIsRefusedStoresNoOutput(t *testing.T) {
	// Arrange: the row is recorded at one key, and the write restates another.
	s, _ := testStore(t)
	ws := testWorkspace(t, s)
	if _, err := s.PutDurableFeedRow(context.Background(), durableRow(ws.ID, "run-1", "2.a", "running")); err != nil {
		t.Fatalf("PutDurableFeedRow: %v", err)
	}

	// Act
	_, err := s.PutDurableFeedRow(context.Background(), inlineRunRow(ws.ID, "run-1", "2.b", "FAIL a"))

	// Assert
	if err == nil {
		t.Fatal("PutDurableFeedRow at another key = nil, want a refusal")
	}
	if n := scalar[int](t, s, `SELECT count(*) FROM merge_tests_run_outputs`); n != 0 {
		t.Fatalf("%d outputs stored beside a refused row, want none", n)
	}
}

// olderBuildsRead has the file at PATH state that an older build can still read
// it, as it stands from the join until the last older daemon ends.
func olderBuildsRead(t *testing.T, path string) {
	t.Helper()
	execRaw(t, path, `UPDATE layout SET alone_through = NULL`)
}

// requireInline fails unless the one stored row of WS is a run with TEXT inline
// and no suite marked, and nothing is stored beside it.
func requireInline(t *testing.T, db DB, ws WorkspaceID, id, text string) {
	t.Helper()
	rows, err := db.DurableFeedRows(context.Background(), ws)
	if err != nil || len(rows) != 1 {
		t.Fatalf("DurableFeedRows = %d rows, %v; want the one run", len(rows), err)
	}
	row, _, err := DecodeDurableFeedRow(rows[0].Row)
	if want := inlineRun(id, rows[0].OrderKey, text); err != nil || !proto.Equal(row, want) {
		t.Fatalf("the stored run = %v, %v; want it as it was given, %v", row, err, want)
	}
	if _, found, err := db.MergeTestsRunOutput(context.Background(), ws, id); err != nil || found {
		t.Fatalf("MergeTestsRunOutput = %v, %v; want nothing stored beside the row", found, err)
	}
}

func TestARowWriteKeepsTheOutputInlineWhileAnOlderBuildCanReadTheFile(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	ws := testWorkspace(t, s)
	olderBuildsRead(t, s.path)

	// Act
	_, err := s.PutDurableFeedRow(context.Background(), inlineRunRow(ws.ID, "run-1", "2.a", "FAIL a"))

	// Assert
	if err != nil {
		t.Fatalf("PutDurableFeedRow: %v", err)
	}
	requireInline(t, s, ws.ID, "run-1", "FAIL a")
}

func TestPutMergeTestsRunOutputStoresNothingWhileAnOlderBuildCanReadTheFile(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	ws := testWorkspace(t, s)
	olderBuildsRead(t, s.path)

	// Act
	stored, err := s.PutMergeTestsRunOutput(context.Background(), ws.ID, "run-1", runOutput([2]string{"daemon", "FAIL a"}))

	// Assert
	if err != nil || stored {
		t.Fatalf("PutMergeTestsRunOutput = %v, %v; want it not stored, and no error", stored, err)
	}
	if n := scalar[int](t, s, `SELECT count(*) FROM merge_tests_run_outputs`); n != 0 {
		t.Fatalf("%d outputs stored, want none", n)
	}
}

func TestPutMergeTestsRunOutputThatFailsSaysItStoredNothing(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ws := testWorkspace(t, s)
	corrupt(t, s, `DROP TABLE merge_tests_run_outputs`)

	// Act
	stored, err := s.PutMergeTestsRunOutput(context.Background(), ws.ID, "run-1", runOutput([2]string{"daemon", "FAIL a"}))

	// Assert
	if err == nil || stored {
		t.Fatalf("PutMergeTestsRunOutput = %v, %v; want an error and nothing stored", stored, err)
	}
}

// A HELD ROW'S FORM IS THE PROMOTION'S TO CHOOSE, by what the file states when
// the row is written.
func TestAHeldRowTakesTheFormTheFileAllowsWhenItIsWritten(t *testing.T) {
	tests := []struct {
		name          string
		held, written func(t *testing.T, path string)
		want          func(t *testing.T, db DB, ws WorkspaceID, id, text string)
	}{
		{name: "an older build still reads at the promotion", held: olderBuildsRead, written: func(*testing.T, string) {}, want: requireInline},
		{name: "the last older build ended since it was held", held: olderBuildsRead, written: func(t *testing.T, path string) {
			execRaw(t, path, `UPDATE layout SET alone_through = ?`, LayoutVersion)
		}, want: requireSplit},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			ro, ws, _ := readOnlyDurableStore(t)
			path := ro.(*store).path
			tt.held(t, path)
			if _, err := ro.PutDurableFeedRow(context.Background(), inlineRunRow(ws, "run-1", "2.a", "FAIL a")); err != nil {
				t.Fatalf("PutDurableFeedRow: %v", err)
			}
			tt.written(t, path)

			// Act
			if err := ro.Promote(context.Background()); err != nil {
				t.Fatalf("Promote: %v", err)
			}

			// Assert
			tt.want(t, ro, ws, "run-1", "FAIL a")
		})
	}
}

func TestTheRunOutputStepOnlyAddsShapes(t *testing.T) {
	// Arrange / Act
	step := migrationTo(t, runOutputsLayout)

	// Assert
	if step.Name != "merge_tests_run_outputs" || step.Kind != MigrationAdditive || step.Rewrite != nil {
		t.Fatalf("migration %d = %s (%v, rewrites rows %v), want merge_tests_run_outputs, additive, rewriting no row", runOutputsLayout, step.Name, step.Kind, step.Rewrite != nil)
	}
}

// THE WHOLE RULE: from the join of a build that marks rows until the last
// daemon of a build that refuses them ends, no stored row is marked, whichever
// writer wrote it; and then every one is.
func TestNoStoredRowIsMarkedUntilTheLastOlderDaemonEnds(t *testing.T) {
	// Arrange: a run the build before layout 271 stored.
	ctx := context.Background()
	path := fixtureAt(t, runOutputsLayout-1)
	execRaw(t, path, `INSERT INTO durable_feed_rows (workspace_id, row_id, plane, order_key, row) VALUES (?, 'before', 2, '2.a', ?)`,
		fixtureWorkspaceID, marshalled(t, inlineRun("before", "2.a", "FAIL a")))
	marked := func() map[string]bool {
		t.Helper()
		got := map[string]bool{}
		withRawDB(t, path, func(db *sql.DB) {
			rows, err := db.Query(`SELECT row_id, row FROM durable_feed_rows`)
			if err != nil {
				t.Fatalf("read the stored rows: %v", err)
			}
			defer rows.Close()
			for rows.Next() {
				var id string
				var raw []byte
				if err := rows.Scan(&id, &raw); err != nil {
					t.Fatalf("read a stored row: %v", err)
				}
				row := &frontendv1.FeedRow{}
				if err := proto.Unmarshal(raw, row); err != nil {
					t.Fatalf("decode a stored row: %v", err)
				}
				got[id] = row.GetMergeTab().GetTestsRun().GetOutput().GetSuites()[0].GetOutputStored() != nil
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("read the stored rows: %v", err)
			}
		})
		return got
	}
	requireMarked := func(when string, want map[string]bool) {
		t.Helper()
		if got := marked(); !maps.Equal(got, want) {
			t.Fatalf("%s: the stored runs marked are %v, want %v", when, got, want)
		}
	}

	// Act / Assert: the join.
	db, err := OpenJoining(ctx, path, WithUnsyncedWrites())
	if err != nil {
		t.Fatalf("OpenJoining: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	requireMarked("joined", map[string]bool{"before": false})

	// A row held through the join, and the promotion that writes it.
	if _, err := db.PutDurableFeedRow(ctx, inlineRunRow(fixtureWorkspaceID, "held", "2.b", "FAIL b")); err != nil {
		t.Fatalf("PutDurableFeedRow while joining: %v", err)
	}
	if err := db.Promote(ctx); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	requireMarked("promoted", map[string]bool{"before": false, "held": false})

	// Each writer, with the older daemon still serving.
	if stored, err := db.PutMergeTestsRunOutput(ctx, fixtureWorkspaceID, "beside", runOutput([2]string{"daemon", "FAIL c"})); err != nil || stored {
		t.Fatalf("PutMergeTestsRunOutput beside an older daemon = %v, %v; want it not stored", stored, err)
	}
	if _, err := db.PutDurableFeedRow(ctx, inlineRunRow(fixtureWorkspaceID, "beside", "2.c", "FAIL c")); err != nil {
		t.Fatalf("PutDurableFeedRow beside an older daemon: %v", err)
	}
	requireMarked("beside the older daemon", map[string]bool{"before": false, "held": false, "beside": false})

	// The last older daemon ends.
	if err := db.RecordAlone(ctx, lastdaemontest.Last(t, "self")); err != nil {
		t.Fatalf("RecordAlone: %v", err)
	}
	if err := db.MoveMergeTestsRunOutputs(ctx); err != nil {
		t.Fatalf("MoveMergeTestsRunOutputs: %v", err)
	}
	requireMarked("alone", map[string]bool{"before": true, "held": true, "beside": true})
}

// storedInline writes run row ID at KEY into PATH as the build before layout 271
// stored it.
func storedInline(t *testing.T, s *store, ws WorkspaceID, id, key, text string) {
	t.Helper()
	execRaw(t, s.path, `INSERT INTO durable_feed_rows (workspace_id, row_id, plane, order_key, row) VALUES (?, ?, 2, ?, ?)`, ws, id, key, marshalled(t, inlineRun(id, key, text)))
}

func TestMoveMergeTestsRunOutputsMovesEveryRunAndLeavesTheRest(t *testing.T) {
	// Arrange: a long run and a short one, and a row that is no run.
	s, log := fileStore(t)
	ws := testWorkspace(t, s)
	long := strings.Repeat("--- PASS: TestAThing (0.00s)\n", 5000)
	storedInline(t, s, ws.ID, "long", "2.a", long)
	storedInline(t, s, ws.ID, "short", "2.b", "ok")
	plain := marshalled(t, &frontendv1.FeedRow{Id: &frontendv1.FeedId{Value: "plain"}, Order: feedorder.RowOrder("2.c")})
	execRaw(t, s.path, `INSERT INTO durable_feed_rows (workspace_id, row_id, plane, order_key, row) VALUES (?, 'plain', 2, '2.c', ?)`, ws.ID, plain)

	// Act
	err := s.MoveMergeTestsRunOutputs(context.Background())

	// Assert
	if err != nil {
		t.Fatalf("MoveMergeTestsRunOutputs: %v", err)
	}
	if got := rawScalar[[]byte](t, s.path, `SELECT row FROM durable_feed_rows WHERE row_id = 'plain'`); !bytes.Equal(got, plain) {
		t.Fatal("the row that is no run was rewritten, want it left byte for byte")
	}
	for id, text := range map[string]string{"long": long, "short": "ok"} {
		output, found, err := s.MergeTestsRunOutput(context.Background(), ws.ID, id)
		if want := runOutput([2]string{"daemon", text}); err != nil || !found || !proto.Equal(output, want) {
			t.Fatalf("%s's stored output found %v, %v; want its text", id, found, err)
		}
		row, _, err := DecodeDurableFeedRow(rawScalar[[]byte](t, s.path, `SELECT row FROM durable_feed_rows WHERE row_id = '`+id+`'`))
		if err != nil {
			t.Fatalf("decode %s: %v", id, err)
		}
		if suites := row.GetMergeTab().GetTestsRun().GetOutput().GetSuites(); suites[0].GetOutputStored() == nil || len(suites[0].GetOutput()) != 0 || suites[1].GetOutputStored() != nil {
			t.Fatalf("%s's suites are %v, want daemon alone marked and none inline", id, suites)
		}
	}
	if record, ok := recordFor(log, "daemon.wsm.move_merge_tests_run_outputs", "info", "moved every stored feed row to its newer form"); !ok || record.Context["moved"] != 2 || record.Context["rows"] != 3 {
		t.Fatalf("records = %v, want the finished move recorded with 2 of 3 rows", log.Records())
	}
}

func TestMoveMergeTestsRunOutputsKeepsOutputANewerSettlingStored(t *testing.T) {
	// Arrange: the merge stored the run's new output and has yet to publish the
	// row that marks it.
	s, _ := fileStore(t)
	ws := testWorkspace(t, s)
	storedInline(t, s, ws.ID, "run-1", "2.a", "old")
	if stored, err := s.PutMergeTestsRunOutput(context.Background(), ws.ID, "run-1", runOutput([2]string{"daemon", "new"})); err != nil || !stored {
		t.Fatalf("PutMergeTestsRunOutput = %v, %v; want it stored", stored, err)
	}

	// Act
	err := s.MoveMergeTestsRunOutputs(context.Background())

	// Assert
	if err != nil {
		t.Fatalf("MoveMergeTestsRunOutputs: %v", err)
	}
	requireSplit(t, s, ws.ID, "run-1", "new")
}
