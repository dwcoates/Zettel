package main

import (
	"context"
	"errors"
	"slices"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/wsm"
)

// fakeViewedWriter records SetViewedStatus calls and answers err.
type fakeViewedWriter struct {
	daemon wsm.InstanceID
	calls  []string
	err    error
}

func (f *fakeViewedWriter) SetViewedStatus(_ context.Context, _ wsm.WorkspaceID, daemon wsm.InstanceID, arm string) error {
	f.daemon = daemon
	f.calls = append(f.calls, arm)
	return f.err
}

func TestRosterViewedWritesEachReportedFact(t *testing.T) {
	tests := []struct {
		name string
		arm  string
	}{
		{name: "a viewed arm", arm: "thinking"},
		{name: "a cleared fact", arm: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			db := &fakeViewedWriter{}
			log := dlog.NewTestLogger()

			// Act.
			err := rosterViewed(db, "daemon-this", log)("ws-1", tt.arm)

			// Assert.
			if err != nil {
				t.Fatalf("the write = %v, want nil", err)
			}
			if db.daemon != "daemon-this" {
				t.Fatalf("written as daemon %q, want this one", db.daemon)
			}
			if !slices.Equal(db.calls, []string{tt.arm}) {
				t.Fatalf("SetViewedStatus calls = %q, want exactly the reported fact", db.calls)
			}
			for _, r := range log.Records() {
				if r.Level == dlog.LevelError {
					t.Fatalf("records = %+v, want no error for a written fact", log.Records())
				}
			}
		})
	}
}

func TestRosterViewedRecordsAFailedWriteAtError(t *testing.T) {
	// Arrange.
	db := &fakeViewedWriter{err: errors.New("disk full")}
	log := dlog.NewTestLogger()

	// Act.
	err := rosterViewed(db, "daemon-this", log)("ws-1", "done")

	// Assert.
	if !errors.Is(err, db.err) {
		t.Fatalf("the write = %v, want its failure answered", err)
	}
	for _, r := range log.Records() {
		if r.Level == dlog.LevelError && r.Operation == "daemon.cmd.roster_viewed" {
			if r.Context[dlog.KeyWorkspaceID] != "ws-1" || r.Context["cause"] != "disk full" || r.Context["viewed_status"] != "done" {
				t.Fatalf("record context = %v, want the workspace, the cause and the fact", r.Context)
			}
			return
		}
	}
	t.Fatalf("records = %+v, want the failed write at ERROR", log.Records())
}
