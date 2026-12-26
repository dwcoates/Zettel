package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/wsm"
	"zettel/logging/logsite"
)

// recordedWrite is one call rosterWrite's write was given.
type recordedWrite struct {
	ws ids.WorkspaceID
	v  int
}

func TestRosterWriteRecordsAWriteForAForgottenWorkspaceAtInfo(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	sink := rosterWrite(log, "daemon.cmd.test_write", logsite.Msg("could not keep the test value durable"),
		func(context.Context, ids.WorkspaceID, int) error {
			return fmt.Errorf("wsm: workspace ws-1: %w", wsm.ErrNotFound)
		},
		func(v int) dlog.Context { return dlog.Context{"value": v} })

	// Act
	err := sink("ws-1", 7)

	// Assert: there is nothing left to write.
	if err != nil {
		t.Fatalf("the write = %v, want nil", err)
	}
	if _, found := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError}); found {
		t.Fatalf("records = %+v, want no ERROR for a forgotten workspace", log.Records())
	}
	record, found := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: "daemon.cmd.test_write"})
	if !found || record.Context[dlog.KeyWorkspaceID] != "ws-1" || record.Context["value"] != 7 || record.Context["cause"] == nil {
		t.Fatalf("records = %+v, want an INFO record naming the workspace, the cause and the change", log.Records())
	}
}

func TestRosterWriteLeavesAWorkspaceAnotherDaemonServesToItsRecord(t *testing.T) {
	// Arrange: the store refused the write, and recorded why.
	log := dlog.NewTestLogger()
	sink := rosterWrite(log, "daemon.cmd.test_write", logsite.Msg("could not keep the test value durable"),
		func(context.Context, ids.WorkspaceID, int) error {
			return errors.Join(&wsm.ServingError{Workspace: "ws-1", Holder: "daemon-other", Claimant: "daemon-this"})
		},
		func(v int) dlog.Context { return dlog.Context{"value": v} })

	// Act
	err := sink("ws-1", 7)

	// Assert: there is nothing left to write.
	if err != nil {
		t.Fatalf("the write = %v, want nil", err)
	}
	if records := log.Records(); len(records) != 0 {
		t.Fatalf("records = %+v, want none: the store recorded the refusal", records)
	}
}

func TestRosterWrite(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		wantError bool
	}{
		{name: "a written change records nothing", err: nil, wantError: false},
		{name: "a failed write is recorded at ERROR", err: errors.New("disk full"), wantError: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			log := dlog.NewTestLogger()
			var writes []recordedWrite
			sink := rosterWrite(log, "daemon.cmd.test_write", logsite.Msg("could not keep the test value durable"),
				func(_ context.Context, ws ids.WorkspaceID, v int) error {
					writes = append(writes, recordedWrite{ws: ws, v: v})
					return tt.err
				},
				func(v int) dlog.Context { return dlog.Context{"value": v} })

			// Act
			err := sink("ws-1", 7)

			// Assert
			if !errors.Is(err, tt.err) {
				t.Fatalf("the write = %v, want %v", err, tt.err)
			}
			if !reflect.DeepEqual(writes, []recordedWrite{{ws: "ws-1", v: 7}}) {
				t.Fatalf("writes = %v, want exactly the change", writes)
			}
			record, found := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: "daemon.cmd.test_write"})
			if found != tt.wantError {
				t.Fatalf("ERROR record found = %v, want %v (records %+v)", found, tt.wantError, log.Records())
			}
			if tt.wantError && (record.Message != "could not keep the test value durable" ||
				record.Context[dlog.KeyWorkspaceID] != "ws-1" || record.Context["cause"] != "disk full" || record.Context["value"] != 7) {
				t.Fatalf("record = %+v, want the message, the workspace, the cause and the change's fields", record)
			}
		})
	}
}
