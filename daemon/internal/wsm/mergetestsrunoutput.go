package wsm

import (
	"bytes"
	"compress/flate"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"

	frontendv1 "zettel/proto/frontend/v1"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/dlog"
)

// A MERGE'S PAINTED TEST OUTPUT IS STORED APART FROM ITS RUN'S ROW. The
// row of a settled run says which suites have output
// (frontend.v1.FeedMergeTestSuite.output_stored), and the output itself is one
// compressed frontend.v1.FeedMergeTestsRunPaintedOutput in
// merge_tests_run_outputs, read when a page draws the run's tab. Inline it was
// 313 MB of the 321 MB of durable_feed_rows (2026-12-23), held in memory by
// every feed that loaded and sent to its page.
//
// NO ROW IS MARKED WHILE A BUILD FROM BEFORE LAYOUT 271 CAN READ THE FILE: that
// build has no descriptor for the mark and refuses the row. Until the file
// states that none can (alone.go), a run is stored as it was before, its output
// inline. Each write reads the statement in its own transaction
// (storesOutputApart), and the runs stored inline by then are moved in the
// background (MoveMergeTestsRunOutputs).
//
// OUTPUT IS STORED BEFORE ANY ROW SAYS SO: the merge stores it and then
// publishes the run (PutMergeTestsRunOutput), and a row carrying it inline is
// split in the row's own transaction (writeDurableFeedRow). It goes with its
// workspace and with nothing else, so no row outlives what it promises.

// runOutputsLayout is the layout that gave a run's output its own table.
const runOutputsLayout = 271

// mergeTestsRunOutputsDDL is the layout-271 addition: the painted output of
// every settled run of a merge's suites, compressed (packRunOutput), under the
// run's row; and what writing it safely across a handover needs, the statement
// of which builds can still read the file (alone.go) and the record of the
// finished move of the rows stored before it (rowmove.go).
//
// IT ONLY ADDS SHAPES. It moves no stored row, because the build before it still
// reads them when it runs.
const mergeTestsRunOutputsDDL = `
CREATE TABLE merge_tests_run_outputs (
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  row_id       TEXT NOT NULL,
  output       BLOB NOT NULL,
  PRIMARY KEY (workspace_id, row_id)
);
` + storedRowMovesDDL + aloneThroughDDL

// storesOutputApart reports, inside the transaction that writes a run, whether
// its output goes into its own table: once no build from before layout 271 can
// read the file.
func storesOutputApart(ctx context.Context, tx *sql.Tx) (bool, error) {
	return readsOnlyFrom(ctx, tx, runOutputsLayout)
}

// MoveMergeTestsRunOutputs moves every stored run that carries its output
// inline into the form writers use now: the output in merge_tests_run_outputs,
// and its suites marked. Every other row is left byte for byte. It is asked
// for once this handle's daemon is alone on the file (Alone), and does nothing
// when an earlier start finished it.
func (s *store) MoveMergeTestsRunOutputs(ctx context.Context) error {
	return s.moveDurableRows(ctx, "daemon.wsm.move_merge_tests_run_outputs", runOutputsLayout, moveRunRow)
}

// moveRunRow is what the move does to one stored row: splits a run that carries
// its output inline, and leaves every other row.
func moveRunRow(key durableRowKey, raw []byte) (rowMove, error) {
	split, err := splitRunRow(raw)
	if err != nil || split == nil {
		return rowMove{}, err
	}
	return rowMove{changed: true, row: split.row, size: len(split.row) + len(split.output), beside: func(ctx context.Context, tx *sql.Tx) error {
		return keepRunOutput(ctx, tx, WorkspaceID(key.workspace), key.row, split.output)
	}}, nil
}

// PaintedMergeTestsRunOutput answers the output RUN's suites carry inline, nil
// when none carries any. RUN is left as it is.
func PaintedMergeTestsRunOutput(run *frontendv1.FeedMergeTestsRunOutput) *frontendv1.FeedMergeTestsRunPaintedOutput {
	var painted *frontendv1.FeedMergeTestsRunPaintedOutput
	for _, suite := range run.GetSuites() {
		if len(suite.GetOutput()) == 0 {
			continue
		}
		if painted == nil {
			painted = &frontendv1.FeedMergeTestsRunPaintedOutput{}
		}
		painted.Suites = append(painted.Suites, &frontendv1.FeedMergeTestSuitePaintedOutput{SuiteName: suite.GetName(), Spans: suite.GetOutput()})
	}
	return painted
}

// StripMergeTestsRunOutput takes the inline output out of every suite of RUN
// that carries some, marking each as having output stored: with
// PaintedMergeTestsRunOutput it is the ONE split of a run from its output,
// which the merge's publication, a row's write and the move of the older rows
// all make.
func StripMergeTestsRunOutput(run *frontendv1.FeedMergeTestsRunOutput) {
	for _, suite := range run.GetSuites() {
		if len(suite.GetOutput()) == 0 {
			continue
		}
		suite.Output = nil
		suite.OutputStored = &frontendv1.FeedMergeTestSuiteOutputStored{}
	}
}

// splitRun is a stored run in two: its row with its suites marked, and the
// output it carried inline, packed.
type splitRun struct {
	row    []byte
	output []byte
}

// splitRunRow splits stored row RAW, answering nil for a row that carries no
// output inline.
func splitRunRow(raw []byte) (*splitRun, error) {
	split := &splitRun{}
	row, changed, err := editFeedRow(raw, func(row *frontendv1.FeedRow) (bool, error) {
		output := takeRowOutput(row)
		if output == nil {
			return false, nil
		}
		var err error
		split.output, err = packRunOutput(output)
		return true, err
	})
	if err != nil || !changed {
		return nil, err
	}
	split.row = row
	return split, nil
}

// takeRowOutput takes the inline output out of the run ROW draws, marking its
// suites, and answers it; a row that is no run of a merge's suites carries none.
// A FIX GATE'S CARD HAS NONE EITHER: it draws the live tracker's view
// (merge/fixgate.go), which never holds any.
func takeRowOutput(row *frontendv1.FeedRow) *frontendv1.FeedMergeTestsRunPaintedOutput {
	run := row.GetMergeTab().GetTestsRun().GetOutput()
	painted := PaintedMergeTestsRunOutput(run)
	StripMergeTestsRunOutput(run)
	return painted
}

// PutMergeTestsRunOutput stores OUTPUT as the output of the run drawn at row
// ROWID of workspace ID, replacing what the row's run stored before, and
// answers whether it did. While a build from before layout 271 can still read
// the file it stores nothing (storesOutputApart), and the run is published with
// its output inline: that is an ordinary answer, not a failure.
func (s *store) PutMergeTestsRunOutput(ctx context.Context, id WorkspaceID, rowID string, output *frontendv1.FeedMergeTestsRunPaintedOutput) (stored bool, err error) {
	const op = "daemon.wsm.put_merge_tests_run_output"
	fields := dlog.Context{dlog.KeyWorkspaceID: string(id), "row": rowID, "suites": len(output.GetSuites())}
	packed, err := packRunOutput(output)
	if err != nil {
		s.log.Error(op, "refused a merge's test output that could not be read back", withError(fields, err))
		return false, err
	}
	fields["bytes"] = len(packed)
	err = s.write(ctx, op, fields, func(ctx context.Context, tx *sql.Tx) error {
		apart, err := storesOutputApart(ctx, tx)
		fields["stored"] = apart
		if err != nil || !apart {
			return err
		}
		stored = true
		return writeRunOutput(ctx, tx, id, rowID, packed)
	})
	return stored && err == nil, err
}

// MergeTestsRunOutput answers the stored output of the run drawn at row ROWID
// of workspace ID, found false when none is stored.
func (s *store) MergeTestsRunOutput(ctx context.Context, id WorkspaceID, rowID string) (*frontendv1.FeedMergeTestsRunPaintedOutput, bool, error) {
	const op = "daemon.wsm.merge_tests_run_output"
	var packed []byte
	found := false
	err := s.read(ctx, op, dlog.Context{dlog.KeyWorkspaceID: string(id), "row": rowID}, func(ctx context.Context) error {
		err := s.q(ctx).QueryRowContext(ctx, `SELECT output FROM merge_tests_run_outputs WHERE workspace_id = ? AND row_id = ?`, id, rowID).Scan(&packed)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		found = err == nil
		return err
	})
	if err != nil || !found {
		return nil, false, err
	}
	output, err := unpackRunOutput(packed)
	if err != nil {
		err = fmt.Errorf("wsm: the stored test output of row %s: %w", rowID, err)
		s.log.Error(op, "a merge's stored test output does not read back", withError(dlog.Context{dlog.KeyWorkspaceID: string(id), "row": rowID, "bytes": len(packed)}, err))
		return nil, false, err
	}
	return output, true, nil
}

// keepRunOutput is writeRunOutput for a run moved from an older row: output
// already stored under the row STANDS. The merge stores a run's output before it
// publishes the row that marks it, so output beside a row still inline is of
// that run's newer settling, whose row is about to be written.
func keepRunOutput(ctx context.Context, tx *sql.Tx, id WorkspaceID, rowID string, packed []byte) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO merge_tests_run_outputs (workspace_id, row_id, output) VALUES (?, ?, ?)
		 ON CONFLICT (workspace_id, row_id) DO NOTHING`, id, rowID, packed)
	return err
}

// writeRunOutput writes the output of a run as it settles, over what the row's
// run stored before.
func writeRunOutput(ctx context.Context, tx *sql.Tx, id WorkspaceID, rowID string, packed []byte) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO merge_tests_run_outputs (workspace_id, row_id, output) VALUES (?, ?, ?)
		 ON CONFLICT (workspace_id, row_id) DO UPDATE SET output = excluded.output`, id, rowID, packed)
	return err
}

// packRunOutput encodes OUTPUT and compresses it at deflate's fastest level,
// which took the forty largest rows of 2026-12-23 from 209 MB to 23.6 MB in
// half a second. An output of no suite, or with a suite of no spans, is
// refused: no row marks one.
func packRunOutput(output *frontendv1.FeedMergeTestsRunPaintedOutput) ([]byte, error) {
	if len(output.GetSuites()) == 0 {
		return nil, errors.New("wsm: a merge's test output names no suite")
	}
	for _, suite := range output.GetSuites() {
		if suite.GetSuiteName() == "" || len(suite.GetSpans()) == 0 {
			return nil, fmt.Errorf("wsm: a merge's test output holds suite %q with %d spans", suite.GetSuiteName(), len(suite.GetSpans()))
		}
	}
	raw, err := proto.Marshal(output)
	if err != nil {
		return nil, err
	}
	var packed bytes.Buffer
	w, err := flate.NewWriter(&packed, flate.BestSpeed)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(raw); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return packed.Bytes(), nil
}

// unpackRunOutput reads PACKED back (packRunOutput).
func unpackRunOutput(packed []byte) (*frontendv1.FeedMergeTestsRunPaintedOutput, error) {
	raw, err := io.ReadAll(flate.NewReader(bytes.NewReader(packed)))
	if err != nil {
		return nil, err
	}
	output := &frontendv1.FeedMergeTestsRunPaintedOutput{}
	if err := proto.Unmarshal(raw, output); err != nil {
		return nil, err
	}
	return output, nil
}
