package wsm

import (
	"context"
	"strings"
	"testing"

	frontendv1 "zettel/proto/frontend/v1"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/feedorder"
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

// inlineRun is run row ID at KEY as the build before layout 267 stored it: one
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
				if err := s.PutMergeTestsRunOutput(context.Background(), ws.ID, "run-1", output); err != nil {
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
	err := s.PutMergeTestsRunOutput(context.Background(), ws.ID, "run-1", output)

	// Assert
	if err != nil {
		t.Fatalf("PutMergeTestsRunOutput: %v", err)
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
			err := s.PutMergeTestsRunOutput(context.Background(), ws.ID, "run-1", tt.output)

			// Assert
			if err == nil {
				t.Fatal("PutMergeTestsRunOutput = nil, want a refusal")
			}
			if n := scalar[int](t, s, `SELECT count(*) FROM merge_tests_run_outputs`); n != 0 {
				t.Fatalf("%d outputs stored after the refusal, want none", n)
			}
			record, ok := recordFor(log, "daemon.wsm.put_merge_tests_run_output", "error", "refused a merge's test output that could not be read back")
			if !ok || record.Context["row"] != "run-1" || record.Context["cause"] != err.Error() {
				t.Fatalf("records = %v, want the refusal at ERROR naming the row and the cause", log.Records())
			}
		})
	}
}

func TestMergeTestsRunOutputOfARunWithNoneIsNotFound(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ws := testWorkspace(t, s)
	if err := s.PutMergeTestsRunOutput(context.Background(), ws.ID, "run-1", runOutput([2]string{"daemon", "text"})); err != nil {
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
	if err := s.PutMergeTestsRunOutput(context.Background(), ws.ID, "run-1", runOutput([2]string{"daemon", "text"})); err != nil {
		t.Fatalf("PutMergeTestsRunOutput: %v", err)
	}

	// Act
	corrupt(t, s, `DELETE FROM workspaces WHERE id = ?`, ws.ID)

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
	if err := s.PutDurableFeedRow(context.Background(), inlineRunRow(ws.ID, "run-1", "2.a", "FAIL a")); err != nil {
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
	err := s.PutDurableFeedRow(context.Background(), inlineRunRow(ws.ID, "run-1", "2.a", "FAIL a"))

	// Assert
	if err != nil {
		t.Fatalf("PutDurableFeedRow: %v", err)
	}
	requireSplit(t, s, ws.ID, "run-1", "FAIL a")
}

func TestPutDurableFeedRowThatIsRefusedStoresNoOutput(t *testing.T) {
	// Arrange: the row is recorded at one key, and the write restates another.
	s, _ := testStore(t)
	ws := testWorkspace(t, s)
	if err := s.PutDurableFeedRow(context.Background(), durableRow(ws.ID, "run-1", "2.a", "running")); err != nil {
		t.Fatalf("PutDurableFeedRow: %v", err)
	}

	// Act
	err := s.PutDurableFeedRow(context.Background(), inlineRunRow(ws.ID, "run-1", "2.b", "FAIL a"))

	// Assert
	if err == nil {
		t.Fatal("PutDurableFeedRow at another key = nil, want a refusal")
	}
	if n := scalar[int](t, s, `SELECT count(*) FROM merge_tests_run_outputs`); n != 0 {
		t.Fatalf("%d outputs stored beside a refused row, want none", n)
	}
}

func TestPutDurableFeedRowHeldKeepsItsOutputThroughARestatement(t *testing.T) {
	// Arrange: a joining successor restates a run the incumbent recorded with
	// its output inline, and then restates it marked.
	ro, ws, _ := readOnlyDurableStore(t)
	marked := inlineRun("run-1", "2.a", "FAIL a")
	takeRowOutput(marked)
	restated := DurableFeedRow{Workspace: ws, RowID: "run-1", Plane: 2, OrderKey: "2.a", Row: marshalled(t, marked)}
	for _, row := range []DurableFeedRow{inlineRunRow(ws, "run-1", "2.a", "FAIL a"), restated} {
		if err := ro.PutDurableFeedRow(context.Background(), row); err != nil {
			t.Fatalf("PutDurableFeedRow: %v", err)
		}
	}

	// Act
	if err := ro.Promote(context.Background()); err != nil {
		t.Fatalf("Promote: %v", err)
	}

	// Assert
	requireSplit(t, ro, ws, "run-1", "FAIL a")
}

func TestTheRunOutputStepIsAdditive(t *testing.T) {
	// Arrange / Act
	step := migrationTo(t, 267)

	// Assert
	if step.Name != "merge_tests_run_outputs" || step.Kind != MigrationAdditive || step.Rewrite == nil {
		t.Fatalf("migration 267 = %s (%v), want merge_tests_run_outputs, additive, with a row rewrite", step.Name, step.Kind)
	}
}

func TestTheRunOutputStepMovesEachRunsOutputOutOfItsRow(t *testing.T) {
	// Arrange: one run as the build before the step stored it, and a row that
	// is no run.
	path := fixtureAt(t, 266)
	plain := marshalled(t, &frontendv1.FeedRow{Id: &frontendv1.FeedId{Value: "plain"}, Order: feedorder.RowOrder("2.b")})
	for _, r := range [][3]any{{"run-1", "2.a", marshalled(t, inlineRun("run-1", "2.a", "FAIL a"))}, {"plain", "2.b", plain}} {
		execRaw(t, path, `INSERT INTO durable_feed_rows (workspace_id, row_id, plane, order_key, row) VALUES (?, ?, 2, ?, ?)`, fixtureWorkspaceID, r[0], r[1], r[2])
	}
	log := dlog.NewTestLogger()

	// Act
	handle, err := Open(context.Background(), path, WithUnsyncedWrites(), WithLogger(log))
	if err != nil {
		t.Fatalf("Open on a layout-266 database: %v", err)
	}
	t.Cleanup(func() { handle.Close() })

	// Assert
	rows, err := handle.DurableFeedRows(context.Background(), fixtureWorkspaceID)
	if err != nil || len(rows) != 2 {
		t.Fatalf("DurableFeedRows = %d rows, %v; want both", len(rows), err)
	}
	for _, row := range rows {
		if row.RowID == "plain" && string(row.Row) != string(plain) {
			t.Fatal("the row that is no run was rewritten, want it left byte for byte")
		}
	}
	corrupt(t, handle.(*store), `DELETE FROM durable_feed_rows WHERE row_id = 'plain'`)
	requireSplit(t, handle, fixtureWorkspaceID, "run-1", "FAIL a")
	if record, ok := recordFor(log, "daemon.wsm.open", "info", "moved the stored merges' test output out of their feed rows"); !ok || record.Context["rows"] != 1 {
		t.Fatalf("records = %v, want the move recorded with its 1 row", log.Records())
	}
}

func TestTheRunOutputStepRefusesARowThatDoesNotDecode(t *testing.T) {
	// Arrange
	path := fixtureAt(t, 266)
	execRaw(t, path, `INSERT INTO durable_feed_rows (workspace_id, row_id, plane, order_key, row) VALUES (?, 'run-1', 2, '2.a', ?)`, fixtureWorkspaceID, marshalled(t, inlineRun("run-1", "2.a", "FAIL a")))
	execRaw(t, path, `INSERT INTO durable_feed_rows (workspace_id, row_id, plane, order_key, row) VALUES (?, 'torn', 2, '2.b', x'ff')`, fixtureWorkspaceID)

	// Act
	handle, err := Open(context.Background(), path, WithUnsyncedWrites())

	// Assert
	if err == nil {
		handle.Close()
		t.Fatal("Open = nil error, want the step refused")
	}
	if !strings.Contains(err.Error(), "durable feed row "+string(fixtureWorkspaceID)+"/torn") {
		t.Fatalf("Open = %v, want the row that does not decode named", err)
	}
	if n := rawScalar[int](t, path, `SELECT count(*) FROM sqlite_master WHERE name = 'merge_tests_run_outputs'`); n != 0 {
		t.Fatal("the refused step left its table behind, want the whole step rolled back")
	}
}
