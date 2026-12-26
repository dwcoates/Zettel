package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/wsm"
)

// fakeStatusChangeWriter records SetStatusChangedAt calls and answers err.
type fakeStatusChangeWriter struct {
	daemon wsm.InstanceID
	calls  []time.Time
	err    error
}

func (f *fakeStatusChangeWriter) SetStatusChangedAt(_ context.Context, _ wsm.WorkspaceID, daemon wsm.InstanceID, at time.Time) error {
	f.daemon = daemon
	f.calls = append(f.calls, at)
	return f.err
}

var statusChangeInstant = time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)

func TestRosterStatusChangesWritesEachReportedChange(t *testing.T) {
	// Arrange.
	db := &fakeStatusChangeWriter{}
	log := dlog.NewTestLogger()

	// Act.
	err := rosterStatusChanges(db, "daemon-this", log)("ws-1", statusChangeInstant)

	// Assert.
	if err != nil {
		t.Fatalf("the write = %v, want nil", err)
	}
	if db.daemon != "daemon-this" {
		t.Fatalf("written as daemon %q, want this one", db.daemon)
	}
	if len(db.calls) != 1 || !db.calls[0].Equal(statusChangeInstant) {
		t.Fatalf("SetStatusChangedAt calls = %v, want exactly the reported instant", db.calls)
	}
	for _, r := range log.Records() {
		if r.Level == dlog.LevelError {
			t.Fatalf("records = %+v, want no error for a written change", log.Records())
		}
	}
}

func TestRosterStatusChangesRecordsAFailedWriteAtError(t *testing.T) {
	// Arrange.
	db := &fakeStatusChangeWriter{err: errors.New("disk full")}
	log := dlog.NewTestLogger()

	// Act.
	err := rosterStatusChanges(db, "daemon-this", log)("ws-1", statusChangeInstant)

	// Assert.
	if !errors.Is(err, db.err) {
		t.Fatalf("the write = %v, want its failure answered", err)
	}
	record, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: "daemon.cmd.roster_status_changes"})
	if !ok {
		t.Fatalf("records = %+v, want the failed write at ERROR", log.Records())
	}
	if record.Context[dlog.KeyWorkspaceID] != "ws-1" || record.Context["cause"] != "disk full" || record.Context["status_changed_at"] != statusChangeInstant {
		t.Fatalf("record context = %v, want the workspace, the instant and the cause", record.Context)
	}
}
