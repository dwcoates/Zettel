package main

import (
	"context"
	"errors"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/promptstate"
)

// fakeResultWriter records SetResult calls and answers err.
type fakeResultWriter struct {
	daemon ids.InstanceID
	calls  []*promptstate.TurnResult
	err    error
}

func (f *fakeResultWriter) SetResult(_ context.Context, _ ids.WorkspaceID, daemon ids.InstanceID, result *promptstate.TurnResult) error {
	f.daemon = daemon
	f.calls = append(f.calls, result)
	return f.err
}

func TestRosterResultsWritesEachReportedResult(t *testing.T) {
	tests := []struct {
		name   string
		result *promptstate.TurnResult
	}{
		{name: "a result", result: &promptstate.TurnResult{End: promptstate.TurnResultDone}},
		{name: "a cleared result", result: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			db := &fakeResultWriter{}
			log := dlog.NewTestLogger()

			// Act.
			err := rosterResults(db, "daemon-this", log)("ws-1", tt.result)

			// Assert.
			if err != nil {
				t.Fatalf("the write = %v, want nil", err)
			}
			if db.daemon != "daemon-this" {
				t.Fatalf("written as daemon %q, want this one", db.daemon)
			}
			if len(db.calls) != 1 || db.calls[0] != tt.result {
				t.Fatalf("SetResult calls = %v, want exactly the reported result", db.calls)
			}
			for _, r := range log.Records() {
				if r.Level == dlog.LevelError {
					t.Fatalf("records = %+v, want no error for a written result", log.Records())
				}
			}
		})
	}
}

func TestRosterResultsRecordsAFailedWriteAtError(t *testing.T) {
	// Arrange.
	db := &fakeResultWriter{err: errors.New("disk full")}
	log := dlog.NewTestLogger()

	// Act.
	err := rosterResults(db, "daemon-this", log)("ws-1", &promptstate.TurnResult{End: promptstate.TurnResultInterrupted})

	// Assert.
	if !errors.Is(err, db.err) {
		t.Fatalf("the write = %v, want its failure answered", err)
	}
	for _, r := range log.Records() {
		if r.Level == dlog.LevelError && r.Operation == "daemon.cmd.roster_results" {
			if r.Context[dlog.KeyWorkspaceID] != "ws-1" || r.Context["cause"] != "disk full" || r.Context["end"] != "interrupted" {
				t.Fatalf("record context = %v, want the workspace, the cause and the result", r.Context)
			}
			return
		}
	}
	t.Fatalf("records = %+v, want the failed write at ERROR", log.Records())
}
