package main

import (
	"context"
	"errors"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/workspacestate"
)

// fakeQueueLabelWriter records SetQueueLabel calls and answers err.
type fakeQueueLabelWriter struct {
	calls []*workspacestate.QueueLabel
	err   error
}

func (f *fakeQueueLabelWriter) SetQueueLabel(_ context.Context, _ ids.WorkspaceID, label *workspacestate.QueueLabel) error {
	f.calls = append(f.calls, label)
	return f.err
}

func TestRosterQueueLabelsWritesEachReportedLabel(t *testing.T) {
	tests := []struct {
		name  string
		label *workspacestate.QueueLabel
		err   error
		// wantLabel is the label a failed write's record names.
		wantLabel string
	}{
		{name: "a label", label: &workspacestate.QueueLabel{Word: "testing", Since: statusChangeInstant}},
		{name: "a cleared label"},
		{name: "a label that failed to be written", label: &workspacestate.QueueLabel{Word: "testing", Since: statusChangeInstant}, err: errors.New("disk full"), wantLabel: "testing"},
		{name: "a clearing that failed to be written", err: errors.New("disk full")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db := &fakeQueueLabelWriter{err: tt.err}
			log := dlog.NewTestLogger()

			// Act
			err := rosterQueueLabels(db, log)("ws-1", tt.label)

			// Assert: the failure is answered, for a later write to make it again.
			if !errors.Is(err, tt.err) {
				t.Fatalf("rosterQueueLabels = %v, want %v", err, tt.err)
			}
			if len(db.calls) != 1 || db.calls[0] != tt.label {
				t.Fatalf("labels written = %v, want exactly the reported one", db.calls)
			}
			record, failed := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: "daemon.cmd.roster_queue_labels"})
			if failed != (tt.err != nil) {
				t.Fatalf("records = %+v, want an error only for a failed write", log.Records())
			}
			if failed && (record.Context[dlog.KeyWorkspaceID] != "ws-1" || record.Context["queue_label"] != tt.wantLabel) {
				t.Fatalf("record context = %v, want the workspace and the label", record.Context)
			}
		})
	}
}
