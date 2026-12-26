package main

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/visibilitystate"
)

// fakeVisibilityWriter records SetVisibilities calls and answers err. It
// refuses a call naming a workspace in forgotten, as the store does.
type fakeVisibilityWriter struct {
	daemon ids.InstanceID
	calls  []map[ids.WorkspaceID]visibilitystate.Visibility
	err    error
	// forgotten are the workspaces the record no longer holds.
	forgotten []ids.WorkspaceID
}

func (f *fakeVisibilityWriter) SetVisibilities(_ context.Context, daemon ids.InstanceID, changes map[ids.WorkspaceID]visibilitystate.Visibility) error {
	f.daemon = daemon
	f.calls = append(f.calls, changes)
	for _, ws := range f.forgotten {
		if _, named := changes[ws]; named {
			return state.ErrNotFound
		}
	}
	return f.err
}

func TestRosterVisibilityWritesEachReportedChange(t *testing.T) {
	// Arrange.
	db := &fakeVisibilityWriter{}
	log := dlog.NewTestLogger()

	// Act.
	err := rosterVisibility(db, "daemon-this", log)("ws-1", visibilitystate.NotVisible)

	// Assert.
	if err != nil {
		t.Fatalf("the write = %v, want nil", err)
	}
	if db.daemon != "daemon-this" {
		t.Fatalf("written as daemon %q, want this one", db.daemon)
	}
	want := []map[ids.WorkspaceID]visibilitystate.Visibility{{"ws-1": visibilitystate.NotVisible}}
	if !reflect.DeepEqual(db.calls, want) {
		t.Fatalf("SetVisibilities calls = %v, want exactly the reported visibility", db.calls)
	}
	for _, r := range log.Records() {
		if r.Level == dlog.LevelError {
			t.Fatalf("records = %+v, want no error for a written change", log.Records())
		}
	}
}

func TestRosterVisibilityRecordsAFailedWriteAtError(t *testing.T) {
	// Arrange.
	db := &fakeVisibilityWriter{err: errors.New("disk full")}
	log := dlog.NewTestLogger()

	// Act.
	err := rosterVisibility(db, "daemon-this", log)("ws-1", visibilitystate.Selected)

	// Assert.
	if !errors.Is(err, db.err) {
		t.Fatalf("the write = %v, want its failure answered", err)
	}
	record, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: "daemon.cmd.roster_visibilities"})
	if !ok {
		t.Fatalf("records = %+v, want the failed write at ERROR", log.Records())
	}
	if record.Context[dlog.KeyWorkspaceID] != "ws-1" || record.Context["cause"] != "disk full" || record.Context["visibility"] != visibilitystate.Selected.String() {
		t.Fatalf("record context = %v, want the workspace, the visibility and the cause", record.Context)
	}
}

func TestRosterVisibilitiesWritesEveryChangeInOneCall(t *testing.T) {
	refused := &sessionstate.ServingError{Workspace: "ws-2", Holder: "daemon-other", Claimant: "daemon-this"}
	tests := []struct {
		name string
		err  error
	}{
		{name: "written"},
		{name: "one served by another daemon keeps that daemon's fact", err: errors.Join(refused)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			db := &fakeVisibilityWriter{err: tt.err}
			log := dlog.NewTestLogger()
			changes := map[ids.WorkspaceID]visibilitystate.Visibility{"ws-1": visibilitystate.NotVisible, "ws-2": visibilitystate.Selected}

			// Act.
			failed := rosterVisibilities(db, "daemon-this", log)(changes)

			// Assert.
			if len(failed) != 0 || db.daemon != "daemon-this" {
				t.Fatalf("failed = %v written as %q, want none as this daemon", failed, db.daemon)
			}
			if !reflect.DeepEqual(db.calls, []map[ids.WorkspaceID]visibilitystate.Visibility{changes}) {
				t.Fatalf("SetVisibilities calls = %v, want one of every change", db.calls)
			}
			if len(log.Records()) != 0 {
				t.Fatalf("records = %+v, want none", log.Records())
			}
		})
	}
}

func TestRosterVisibilitiesWritesTheOthersOfAForgottenWorkspace(t *testing.T) {
	// Arrange: the store undoes a whole write that names ws-gone.
	db := &fakeVisibilityWriter{forgotten: []ids.WorkspaceID{"ws-gone"}}
	log := dlog.NewTestLogger()

	// Act.
	failed := rosterVisibilities(db, "daemon-this", log)(map[ids.WorkspaceID]visibilitystate.Visibility{"ws-1": visibilitystate.Selected, "ws-gone": visibilitystate.NotVisible})

	// Assert.
	if len(failed) != 0 {
		t.Fatalf("failed = %v, want none: nothing is lost with a forgotten workspace", failed)
	}
	if !slices.ContainsFunc(db.calls, func(call map[ids.WorkspaceID]visibilitystate.Visibility) bool {
		return reflect.DeepEqual(call, map[ids.WorkspaceID]visibilitystate.Visibility{"ws-1": visibilitystate.Selected})
	}) {
		t.Fatalf("SetVisibilities calls = %v, want ws-1 written by itself", db.calls)
	}
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: "daemon.cmd.roster_visibilities"}); !ok {
		t.Fatalf("records = %+v, want the forgotten workspace at INFO", log.Records())
	}
}

func TestRosterVisibilitiesRecordsAFailedWriteOnce(t *testing.T) {
	// Arrange.
	db := &fakeVisibilityWriter{err: errors.New("disk full")}
	log := dlog.NewTestLogger()

	// Act.
	failed := rosterVisibilities(db, "daemon-this", log)(map[ids.WorkspaceID]visibilitystate.Visibility{"ws-1": visibilitystate.Selected, "ws-2": visibilitystate.NotVisible})

	// Assert: every workspace's write failed, and is still to be made.
	if len(failed) != 2 || !errors.Is(failed["ws-1"], db.err) || !errors.Is(failed["ws-2"], db.err) {
		t.Fatalf("failed = %v, want both workspaces' failure answered", failed)
	}
	records := log.Records()
	if len(records) != 1 || records[0].Level != dlog.LevelError || records[0].Operation != "daemon.cmd.roster_visibilities" {
		t.Fatalf("records = %+v, want the one failed write at ERROR", records)
	}
	if got := records[0].Context; !reflect.DeepEqual(got["workspaces"], []ids.WorkspaceID{"ws-1", "ws-2"}) || got["cause"] != "disk full" {
		t.Fatalf("record context = %v, want the workspaces and the cause", got)
	}
}
