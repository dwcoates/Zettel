package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/sessionstate"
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
			return fmt.Errorf("wsm: workspace ws-1: %w", state.ErrNotFound)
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
			return errors.Join(&sessionstate.ServingError{Workspace: "ws-1", Holder: "daemon-other", Claimant: "daemon-this"})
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

func TestRosterWriteTogether(t *testing.T) {
	full := errors.New("disk full")
	both := map[ids.WorkspaceID]int{"ws-1": 1, "ws-2": 2}
	tests := []struct {
		name    string
		changes map[ids.WorkspaceID]int
		err     error
		// oneErr is what a write of ws-2 by itself answers.
		oneErr       error
		wantTogether int
		wantAlone    map[ids.WorkspaceID]int
		wantFailed   map[ids.WorkspaceID]error
		wantErrors   int
	}{
		{name: "no change writes nothing"},
		{name: "a change alone is written by itself", changes: map[ids.WorkspaceID]int{"ws-1": 1}, wantAlone: map[ids.WorkspaceID]int{"ws-1": 1}},
		{name: "several are written together", changes: both, wantTogether: 1},
		{name: "one another daemon serves fails nothing", changes: both, err: errors.Join(&sessionstate.ServingError{Workspace: "ws-2"}), wantTogether: 1},
		{name: "a forgotten one has each written by itself", changes: both, err: state.ErrNotFound, wantTogether: 1, wantAlone: both},
		{name: "one that then fails by itself is answered", changes: both, err: state.ErrNotFound, oneErr: full, wantTogether: 1, wantAlone: both, wantFailed: map[ids.WorkspaceID]error{"ws-2": full}},
		{name: "a failed write is every workspace's, recorded once", changes: both, err: full, wantTogether: 1, wantFailed: map[ids.WorkspaceID]error{"ws-1": full, "ws-2": full}, wantErrors: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			log := dlog.NewTestLogger()
			together, alone := 0, map[ids.WorkspaceID]int{}
			sink := rosterWriteTogether(log, "daemon.cmd.test_write", logsite.Msg("could not keep the test values durable"),
				func(_ context.Context, changes map[ids.WorkspaceID]int) error {
					together++
					if !maps.Equal(changes, tt.changes) {
						t.Errorf("written together = %v, want %v", changes, tt.changes)
					}
					return tt.err
				},
				func(ws ids.WorkspaceID, v int) error {
					alone[ws] = v
					if ws == "ws-2" {
						return tt.oneErr
					}
					return nil
				})

			// Act
			failed := sink(tt.changes)

			// Assert
			if together != tt.wantTogether || !maps.Equal(alone, tt.wantAlone) {
				t.Fatalf("written together %d times and alone %v, want %d and %v", together, alone, tt.wantTogether, tt.wantAlone)
			}
			if !maps.Equal(failed, tt.wantFailed) {
				t.Fatalf("failed = %v, want %v", failed, tt.wantFailed)
			}
			records := log.Records()
			if len(records) != tt.wantErrors {
				t.Fatalf("records = %+v, want %d", records, tt.wantErrors)
			}
			for _, record := range records {
				if record.Level != dlog.LevelError || record.Operation != "daemon.cmd.test_write" || record.Message != "could not keep the test values durable" ||
					record.Context["cause"] != "disk full" || !reflect.DeepEqual(record.Context["workspaces"], []ids.WorkspaceID{"ws-1", "ws-2"}) {
					t.Fatalf("record = %+v, want the message, the workspaces and the cause at ERROR", record)
				}
			}
		})
	}
}
