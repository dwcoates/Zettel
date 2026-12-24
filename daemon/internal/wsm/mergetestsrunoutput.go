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
// OUTPUT IS STORED BEFORE ANY ROW SAYS SO: the merge stores it and then
// publishes the run (PutMergeTestsRunOutput), and a row carrying it inline is
// split in the row's own transaction (DurableFeedRow.prepare). It goes with its
// workspace and with nothing else, so no row outlives what it promises.

// mergeTestsRunOutputsDDL is the layout-267 addition: the painted output of
// every settled run of a merge's suites, compressed (packRunOutput), under the
// run's row.
const mergeTestsRunOutputsDDL = `
CREATE TABLE merge_tests_run_outputs (
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  row_id       TEXT NOT NULL,
  output       BLOB NOT NULL,
  PRIMARY KEY (workspace_id, row_id)
);
`

// moveMergeTestsRunOutputs is layout 267's row rewrite: every stored run that
// carries its output inline has it moved into merge_tests_run_outputs, and its
// suites marked, in the step's one transaction. A row that carries none is
// left byte for byte.
//
// IT IS ADDITIVE, as every row rewrite is (retiredmergelabels.go). The build
// before it that first draws a moved run in a handover's span refuses that row
// as carrying a field it cannot describe; a feed it already loaded is
// untouched. A row that build records with its output inline once the step has
// run is read and drawn as it stands, in most cases for its workspace's life: a
// settled run is seldom written again, and only a write splits it
// (DurableFeedRow.prepare).
//
// THE INCUMBENT'S WRITES WAIT WHILE IT RUNS, for up to their busy timeout of
// 5 s (writingPragmas). It took 1.7 to 1.9 s over a copy of the file of
// 2026-12-23 (209 runs, 328 MB of rows) on a loaded host.
func moveMergeTestsRunOutputs(ctx context.Context, tx *sql.Tx, log dlog.Logger) error {
	stored := 0
	moved, _, err := editDurableRows(ctx, tx, func(key durableRowKey, raw []byte) (rowEdit, error) {
		out, changed, err := editFeedRow(raw, func(row *frontendv1.FeedRow) (bool, error) {
			output := takeRowOutput(row)
			if output == nil {
				return false, nil
			}
			packed, err := packRunOutput(output)
			if err != nil {
				return false, err
			}
			stored += len(packed)
			return true, writeRunOutput(ctx, tx, WorkspaceID(key.workspace), key.row, packed)
		})
		return rowEdit{rewrite: changed, row: out}, err
	})
	if err != nil {
		return err
	}
	log.Info("daemon.wsm.open", "moved the stored merges' test output out of their feed rows", dlog.Context{"rows": moved, "stored_bytes": stored})
	return nil
}

// TakeMergeTestsRunOutput takes the inline output out of every suite of RUN,
// marking each suite it took some from, and answers what it took, nil when no
// suite carried any. It is the ONE split of a run from its output: what the
// merge publishes, what a row write stores and what the layout step carries
// over all go through it.
func TakeMergeTestsRunOutput(run *frontendv1.FeedMergeTestsRunOutput) *frontendv1.FeedMergeTestsRunPaintedOutput {
	var taken *frontendv1.FeedMergeTestsRunPaintedOutput
	for _, suite := range run.GetSuites() {
		if len(suite.GetOutput()) == 0 {
			continue
		}
		if taken == nil {
			taken = &frontendv1.FeedMergeTestsRunPaintedOutput{}
		}
		taken.Suites = append(taken.Suites, &frontendv1.FeedMergeTestSuitePaintedOutput{SuiteName: suite.GetName(), Spans: suite.GetOutput()})
		suite.Output = nil
		suite.OutputStored = &frontendv1.FeedMergeTestSuiteOutputStored{}
	}
	return taken
}

// takeRowOutput is TakeMergeTestsRunOutput for the run ROW draws; a row that is
// no run of a merge's suites carries none. A FIX GATE'S CARD HAS NONE EITHER:
// it draws the live tracker's view (merge/fixgate.go), which never holds any.
func takeRowOutput(row *frontendv1.FeedRow) *frontendv1.FeedMergeTestsRunPaintedOutput {
	return TakeMergeTestsRunOutput(row.GetMergeTab().GetTestsRun().GetOutput())
}

// PutMergeTestsRunOutput stores OUTPUT as the output of the run drawn at row
// ROWID of workspace ID, replacing what the row's run stored before.
func (s *store) PutMergeTestsRunOutput(ctx context.Context, id WorkspaceID, rowID string, output *frontendv1.FeedMergeTestsRunPaintedOutput) error {
	const op = "daemon.wsm.put_merge_tests_run_output"
	fields := dlog.Context{"workspace": string(id), "row": rowID, "suites": len(output.GetSuites())}
	packed, err := packRunOutput(output)
	if err != nil {
		s.log.Error(op, "refused a merge's test output that could not be read back", withError(fields, err))
		return err
	}
	fields["bytes"] = len(packed)
	return s.write(ctx, op, fields, func(ctx context.Context, tx *sql.Tx) error {
		return writeRunOutput(ctx, tx, id, rowID, packed)
	})
}

// MergeTestsRunOutput answers the stored output of the run drawn at row ROWID
// of workspace ID, found false when none is stored.
func (s *store) MergeTestsRunOutput(ctx context.Context, id WorkspaceID, rowID string) (*frontendv1.FeedMergeTestsRunPaintedOutput, bool, error) {
	const op = "daemon.wsm.merge_tests_run_output"
	var packed []byte
	found := false
	err := s.read(ctx, op, dlog.Context{"workspace": string(id), "row": rowID}, func(ctx context.Context) error {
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
		s.log.Error(op, "a merge's stored test output does not read back", withError(dlog.Context{"workspace": string(id), "row": rowID, "bytes": len(packed)}, err))
		return nil, false, err
	}
	return output, true, nil
}

// writeRunOutput is the output's one write.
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
