//go:build integration

package integration

import (
	"database/sql"
	"testing"

	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/integration/harness"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/feedorder"
	"zettel/daemon/internal/ids"

	"google.golang.org/protobuf/proto"
)

// TestAnOrdinaryBootMovesARunStoredWithItsOutputInline pins the whole path of
// an ordinary boot over a file an older build left: the daemon says it is alone
// on it, and moves a merge's run stored with its test output inline.
func TestAnOrdinaryBootMovesARunStoredWithItsOutputInline(t *testing.T) {
	t.Parallel()
	// Arrange: a run as a build from before layout 271 stored it, on a file no
	// daemon has been alone on.
	f := newRegistered(t, harness.Opts{DurableState: true})
	f.d.Stop()
	lease := ids.LeaseID("lease-1")
	rowID := feedid.Encode(feedid.Ref{WS: ids.WorkspaceID(f.ws.GetId()), Feed: feedid.Feed{Merge: &lease},
		Row: feedid.RowKey{Kind: feedid.KindMergeTab, ID: "tests_run", Sub: "1"}}).GetValue()
	raw, err := proto.Marshal(&frontendv1.FeedRow{Id: &frontendv1.FeedId{Value: rowID}, Order: feedorder.RowOrder("2.a"), Row: &frontendv1.FeedRow_MergeTab{
		MergeTab: &frontendv1.FeedMergeTab{Kind: &frontendv1.FeedMergeTab_TestsRun{TestsRun: &frontendv1.FeedMergeTabTestsRun{
			Output: &frontendv1.FeedMergeTestsRunOutput{Suites: []*frontendv1.FeedMergeTestSuite{{Name: "daemon", Output: []*frontendv1.FeedMergeTestSpan{{Text: "FAIL a"}}}}},
		}}},
	}})
	if err != nil {
		t.Fatalf("marshal the inline run: %v", err)
	}
	f.d.WithDB(func(db *sql.DB) {
		if _, err := db.Exec(`INSERT INTO durable_feed_rows (workspace_id, row_id, plane, order_key, row) VALUES (?, ?, 2, '2.a', ?)`, f.ws.GetId(), rowID, raw); err != nil {
			t.Fatalf("store the inline run: %v", err)
		}
		if _, err := db.Exec(`UPDATE layout SET alone_through = NULL; DELETE FROM stored_row_moves`); err != nil {
			t.Fatalf("take the statement back: %v", err)
		}
	})

	// Act
	nd := harness.StartDaemon(t, harness.Opts{StateDir: f.d.StateDir})
	nd.AwaitOwnRunLogRecord("the finished move of the stored rows", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.wsm.move_merge_tests_run_outputs" && r.Message == "moved every stored feed row to its newer form"
	})
	nd.Stop()

	// Assert
	nd.WithDB(func(db *sql.DB) {
		var stored []byte
		var outputs int
		if err := db.QueryRow(`SELECT row, (SELECT count(*) FROM merge_tests_run_outputs WHERE row_id = ?) FROM durable_feed_rows WHERE row_id = ?`, rowID, rowID).Scan(&stored, &outputs); err != nil {
			t.Fatalf("read the moved run: %v", err)
		}
		row := &frontendv1.FeedRow{}
		if err := proto.Unmarshal(stored, row); err != nil {
			t.Fatalf("decode the moved run: %v", err)
		}
		suite := row.GetMergeTab().GetTestsRun().GetOutput().GetSuites()[0]
		if suite.GetOutputStored() == nil || len(suite.GetOutput()) != 0 || outputs != 1 {
			t.Fatalf("the run stands as %v with %d outputs stored, want it marked with its one output beside it", suite, outputs)
		}
	})
}
