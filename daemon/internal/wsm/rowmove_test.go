package wsm

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"zettel/daemon/internal/dlog"
)

// opTestMove is the operation these passes record under.
const opTestMove = "daemon.wsm.test_move"

// moveTo runs a pass of EDIT to layout 271 over S.
func moveTo(ctx context.Context, s *store, edit func(key durableRowKey, raw []byte) (rowMove, error)) error {
	return s.moveDurableRows(ctx, opTestMove, runOutputsLayout, edit)
}

// moveRun is the runs' own edit: MoveMergeTestsRunOutputs with its rows' keys
// handed to SEEN first.
func moveRun(seen func(key durableRowKey)) func(durableRowKey, []byte) (rowMove, error) {
	return func(key durableRowKey, raw []byte) (rowMove, error) {
		seen(key)
		return moveRunRow(key, raw)
	}
}

// movesFinished answers whether the file records the pass to layout 271 done.
func movesFinished(t *testing.T, s *store) bool {
	t.Helper()
	return scalar[int](t, s, `SELECT count(*) FROM stored_row_moves WHERE layout = ?`, runOutputsLayout) == 1
}

func TestMoveDurableRowsReadsARowRewrittenMeanwhileAgain(t *testing.T) {
	// Arrange: the row is rewritten between the pass's read and its write.
	s, log := fileStore(t)
	ws := testWorkspace(t, s)
	storedInline(t, s, ws.ID, "run-1", "2.a", "old")
	edits := 0

	// Act
	err := moveTo(context.Background(), s, moveRun(func(durableRowKey) {
		if edits++; edits == 1 {
			execRaw(t, s.path, `UPDATE durable_feed_rows SET row = ?`, marshalled(t, inlineRun("run-1", "2.a", "new")))
		}
	}))

	// Assert
	if err != nil || edits != 2 {
		t.Fatalf("the pass read the row %d times, %v; want it read again once", edits, err)
	}
	requireSplit(t, s, ws.ID, "run-1", "new")
	if _, ok := recordFor(log, opTestMove, "debug", "a stored feed row was rewritten while it was being moved; it is read again"); !ok {
		t.Fatalf("records = %v, want the second read recorded", log.Records())
	}
}

func TestMoveDurableRowsSkipsARowDeletedMeanwhile(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	ws := testWorkspace(t, s)
	storedInline(t, s, ws.ID, "run-1", "2.a", "FAIL a")

	// Act
	err := moveTo(context.Background(), s, moveRun(func(durableRowKey) { execRaw(t, s.path, `DELETE FROM durable_feed_rows`) }))

	// Assert
	if err != nil {
		t.Fatalf("moveDurableRows: %v", err)
	}
	if n := scalar[int](t, s, `SELECT (SELECT count(*) FROM durable_feed_rows) + (SELECT count(*) FROM merge_tests_run_outputs)`); n != 0 {
		t.Fatalf("%d rows and outputs stand after the row's deletion, want none", n)
	}
	if !movesFinished(t, s) {
		t.Fatal("the pass is not recorded finished, want it to be")
	}
}

func TestMoveDurableRowsCutShortGoesOnAtTheNextStart(t *testing.T) {
	// Arrange: the daemon ends as the pass reaches its second row.
	s, log := fileStore(t)
	ws := testWorkspace(t, s)
	storedInline(t, s, ws.ID, "run-1", "2.a", "FAIL a")
	storedInline(t, s, ws.ID, "run-2", "2.b", "FAIL b")
	ctx, cancel := context.WithCancel(context.Background())
	var first []durableRowKey
	cut := moveTo(ctx, s, moveRun(func(key durableRowKey) {
		if first = append(first, key); len(first) == 2 {
			cancel()
		}
	}))
	if !errors.Is(cut, context.Canceled) || movesFinished(t, s) {
		t.Fatalf("the cut pass = %v, finished %v; want it ended by its context and not finished", cut, movesFinished(t, s))
	}
	if record, ok := recordFor(log, opTestMove, "info", "the move of the stored feed rows ended early; the next start goes on with it"); !ok || record.Context["moved"] != 1 {
		t.Fatalf("records = %v, want the early end recorded with its 1 row", log.Records())
	}
	moved := 0

	// Act
	err := moveTo(context.Background(), s, func(key durableRowKey, raw []byte) (rowMove, error) {
		move, err := moveRunRow(key, raw)
		if move.changed {
			moved++
		}
		return move, err
	})

	// Assert
	if err != nil || moved != 1 || !movesFinished(t, s) {
		t.Fatalf("the next pass moved %d rows, %v, finished %v; want the 1 left and the pass finished", moved, err, movesFinished(t, s))
	}
}

func TestMoveDurableRowsDoesNothingOnceFinished(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	ws := testWorkspace(t, s)
	if err := moveTo(context.Background(), s, moveRunRow); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	storedInline(t, s, ws.ID, "run-1", "2.a", "FAIL a")
	read := 0

	// Act
	err := moveTo(context.Background(), s, moveRun(func(durableRowKey) { read++ }))

	// Assert
	if err != nil || read != 0 {
		t.Fatalf("the second pass read %d rows, %v; want none", read, err)
	}
}

func TestMoveDurableRowsLeavesARowThatDoesNotDecodeAndMovesTheRest(t *testing.T) {
	// Arrange: the damaged row is reached first.
	s, log := fileStore(t)
	ws := testWorkspace(t, s)
	execRaw(t, s.path, `INSERT INTO durable_feed_rows (workspace_id, row_id, plane, order_key, row) VALUES (?, 'a-torn', 2, '2.b', x'ff')`, ws.ID)
	storedInline(t, s, ws.ID, "run-1", "2.a", "FAIL a")

	// Act
	err := s.MoveMergeTestsRunOutputs(context.Background())

	// Assert
	if err != nil {
		t.Fatalf("MoveMergeTestsRunOutputs = %v, want the pass to end without an error", err)
	}
	if n := scalar[int](t, s, `SELECT count(*) FROM durable_feed_rows WHERE row_id = 'a-torn' AND row = x'ff'`); n != 1 {
		t.Fatal("the damaged row was changed, want it left as it is")
	}
	if n := scalar[int](t, s, `SELECT count(*) FROM merge_tests_run_outputs WHERE row_id = 'run-1'`); n != 1 {
		t.Fatal("the run beside the damaged row was not moved")
	}
	record, ok := recordFor(log, "daemon.wsm.move_merge_tests_run_outputs", "error", "a stored feed row could not be moved and is left as it is")
	if !ok || record.Context[dlog.KeyWorkspaceID] != string(ws.ID) || record.Context["row"] != "a-torn" || record.Context["error"] == "" {
		t.Fatalf("records = %v, want the damaged row at ERROR with its workspace, row and cause", log.Records())
	}
	if movesFinished(t, s) {
		t.Fatal("the pass is recorded finished with a row refused, want the next start to try it again")
	}
}

func TestMoveStoredRowsSaysHowItsMovesEnded(t *testing.T) {
	const torn = `INSERT INTO durable_feed_rows (workspace_id, row_id, plane, order_key, row) VALUES (?, 'a-torn', 2, '2.b', x'ff')`
	// refuseWrite fails one move: the first at what it writes beside a row, the
	// second at the note that it finished.
	refuseWrite := func(on, when string) func(*testing.T, *store, WorkspaceID) {
		return func(t *testing.T, s *store, _ WorkspaceID) {
			corrupt(t, s, `CREATE TRIGGER refuse_move BEFORE INSERT ON `+on+` `+when+` BEGIN SELECT RAISE(ABORT, 'no room'); END`)
		}
	}
	tests := []struct {
		name    string
		arrange func(t *testing.T, s *store, ws WorkspaceID)
		runs    int
		want    StoredRowMoves
		// finished is how many of the two moves are recorded finished.
		finished int
	}{
		{name: "it has not run", want: StoredRowsMoving},
		{name: "it moved every row", runs: 1, want: StoredRowsMoved, finished: 2},
		{name: "an earlier run had finished it", runs: 2, want: StoredRowsMoved, finished: 2},
		{name: "it refused a row", runs: 1, want: StoredRowsMoved, arrange: func(t *testing.T, s *store, ws WorkspaceID) {
			execRaw(t, s.path, torn, ws)
		}},
		{name: "the first failed, which holds up no other", runs: 1, want: StoredRowMoveFailed, finished: 1,
			arrange: refuseWrite("merge_tests_run_outputs", "")},
		{name: "the last failed", runs: 1, want: StoredRowMoveFailed, finished: 1,
			arrange: refuseWrite("stored_row_moves", fmt.Sprintf("WHEN NEW.layout = %d", landingLayout))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := fileStore(t)
			ws := testWorkspace(t, s)
			storedInline(t, s, ws.ID, "run-1", "2.a", "FAIL a")
			if tt.arrange != nil {
				tt.arrange(t, s, ws.ID)
			}

			// Act
			for range tt.runs {
				_ = s.MoveStoredRows(context.Background())
			}

			// Assert
			if got := s.StoredRowMoves(); got != tt.want {
				t.Fatalf("StoredRowMoves = %v, want %v", got, tt.want)
			}
			if got := scalar[int](t, s, `SELECT COUNT(*) FROM stored_row_moves`); got != tt.finished {
				t.Fatalf("%d moves are recorded finished, want %d", got, tt.finished)
			}
		})
	}
}

func TestMoveDurableRowsOnAReadOnlyHandleIsRefused(t *testing.T) {
	// Arrange
	ro, _, log := readOnlyDurableStore(t)

	// Act
	err := ro.MoveStoredRows(context.Background())

	// Assert
	if !errors.Is(err, ErrReadOnly) {
		t.Fatalf("MoveStoredRows = %v, want ErrReadOnly", err)
	}
	if _, ok := recordFor(log, "daemon.wsm.move_merge_tests_run_outputs", "error", "a read-only handle was asked to move stored feed rows; none is moved"); !ok {
		t.Fatalf("records = %v, want the refusal at ERROR", log.Records())
	}
}

func TestMoveDurableRowsWhileAnOlderBuildCanReadTheFileIsRefused(t *testing.T) {
	// Arrange
	s, log := fileStore(t)
	ws := testWorkspace(t, s)
	storedInline(t, s, ws.ID, "run-1", "2.a", "FAIL a")
	olderBuildsRead(t, s.path)

	// Act
	err := moveTo(context.Background(), s, moveRunRow)

	// Assert
	if err == nil {
		t.Fatal("moveDurableRows = nil, want a refusal")
	}
	requireInline(t, s, ws.ID, "run-1", "FAIL a")
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opTestMove}); !ok {
		t.Fatalf("records = %v, want the refusal at ERROR", log.Records())
	}
}

func TestMoveDurableRowsWhoseWriteFailsLeavesTheRowAndIsNotFinished(t *testing.T) {
	// Arrange: what the move writes beside the row is refused.
	s, log := fileStore(t)
	ws := testWorkspace(t, s)
	storedInline(t, s, ws.ID, "run-1", "2.a", "FAIL a")
	corrupt(t, s, `CREATE TRIGGER refuse_output BEFORE INSERT ON merge_tests_run_outputs BEGIN SELECT RAISE(ABORT, 'no room'); END`)

	// Act
	err := moveTo(context.Background(), s, moveRunRow)

	// Assert
	if err == nil || movesFinished(t, s) {
		t.Fatalf("moveDurableRows = %v, finished %v; want its write's error and no finish", err, movesFinished(t, s))
	}
	requireInline(t, s, ws.ID, "run-1", "FAIL a")
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opTestMove}); !ok {
		t.Fatalf("records = %v, want the failed write at ERROR", log.Records())
	}
}
