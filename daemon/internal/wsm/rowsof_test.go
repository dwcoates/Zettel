package wsm

import (
	"context"
	"reflect"
	"testing"

	"zettel/daemon/internal/dlog"
)

// batchedRead is one read of a kind of row for several workspaces, beside the
// read of the same row for one.
type batchedRead struct {
	name string
	op   string
	many func(ctx context.Context, s *store, ids []WorkspaceID) (any, error)
	one  func(ctx context.Context, s *store, id WorkspaceID) (row any, found bool, err error)
	// everyWorkspace marks a row every registered workspace answers, so none is
	// absent.
	everyWorkspace bool
}

// batchedReads is every read that goes through rowsOf and has a single read
// beside it.
func batchedReads() []batchedRead {
	return []batchedRead{
		{
			name: "RemoteControlsOf", op: "daemon.wsm.remote_controls_of", everyWorkspace: true,
			many: func(ctx context.Context, s *store, ids []WorkspaceID) (any, error) {
				return s.RemoteControlsOf(ctx, ids)
			},
			one: func(ctx context.Context, s *store, id WorkspaceID) (any, bool, error) {
				row, err := s.RemoteControl(ctx, id)
				return row, err == nil, err
			},
		},
		{
			name: "QueueBypassesOf", op: "daemon.wsm.queue_bypasses_of", everyWorkspace: true,
			many: func(ctx context.Context, s *store, ids []WorkspaceID) (any, error) {
				return s.QueueBypassesOf(ctx, ids)
			},
			one: func(ctx context.Context, s *store, id WorkspaceID) (any, bool, error) {
				row, err := s.QueueBypass(ctx, id)
				return row, err == nil, err
			},
		},
		{
			name: "WorkspaceSummariesOf", op: "daemon.wsm.workspace_summaries_of",
			many: func(ctx context.Context, s *store, ids []WorkspaceID) (any, error) {
				return s.WorkspaceSummariesOf(ctx, ids)
			},
			one: func(ctx context.Context, s *store, id WorkspaceID) (any, bool, error) {
				return anyRow(s.WorkspaceSummaryOf(ctx, id))
			},
		},
		{
			name: "WorkspaceActivitiesOf", op: "daemon.wsm.workspace_activities_of",
			many: func(ctx context.Context, s *store, ids []WorkspaceID) (any, error) {
				return s.WorkspaceActivitiesOf(ctx, ids)
			},
			one: func(ctx context.Context, s *store, id WorkspaceID) (any, bool, error) {
				return anyRow(s.WorkspaceActivityOf(ctx, id))
			},
		},
	}
}

// anyRow drops the type of a single read's answer.
func anyRow[T any](row T, found bool, err error) (any, bool, error) { return row, found, err }

// rowsByID is a batched read's answer with the type of its rows dropped.
func rowsByID(answer any) map[WorkspaceID]any {
	out := map[WorkspaceID]any{}
	for entry := reflect.ValueOf(answer).MapRange(); entry.Next(); {
		out[entry.Key().Interface().(WorkspaceID)] = entry.Value().Interface()
	}
	return out
}

// TestABatchedReadAnswersWhatTheSingleReadAnswers pins each batched read to the
// read of one workspace, over workspaces that differ in every row they read: a
// lead with a hold, a parked conversation, a summary and an activity; a linked
// worktree of the same repository; and one with nothing recorded.
func TestABatchedReadAnswersWhatTheSingleReadAnswers(t *testing.T) {
	for _, read := range batchedReads() {
		t.Run(read.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			ctx := context.Background()
			linked := testLinkedWorktree(t, s)
			plain := testWorkspaceNamed(t, s, "plain")
			unlisted := testWorkspaceNamed(t, s, "unlisted")
			if _, err := s.SetRemoteControlMode(ctx, plain.ID, RemoteControlOff); err != nil {
				t.Fatalf("SetRemoteControlMode: %v", err)
			}
			if err := s.TakeQueueBypass(ctx, linked.ID, instant); err != nil {
				t.Fatalf("TakeQueueBypass: %v", err)
			}
			if err := s.SwapParkedConversation(ctx, linked.ID, "vendor-queue", instant, true); err != nil {
				t.Fatalf("SwapParkedConversation: %v", err)
			}
			for _, id := range []WorkspaceID{linked.ID, unlisted.ID} {
				if err := s.PutWorkspaceSummary(ctx, id, WorkspaceSummary{Long: "The long of " + string(id) + ".", Short: "The short of it"}); err != nil {
					t.Fatalf("PutWorkspaceSummary: %v", err)
				}
				mustPutActivity(t, s, id, "Fixed the footer.")
			}
			all, err := s.ListWorkspaces(ctx)
			if err != nil || len(all) != 4 {
				t.Fatalf("ListWorkspaces = %d workspaces, %v; want the four", len(all), err)
			}
			want := map[WorkspaceID]any{}
			var asked []WorkspaceID
			for _, ws := range all {
				if ws.ID == unlisted.ID {
					continue
				}
				asked = append(asked, ws.ID)
				row, found, err := read.one(ctx, s, ws.ID)
				if err != nil {
					t.Fatalf("the single read of %s: %v", ws.ID, err)
				}
				if found {
					want[ws.ID] = row
				}
			}
			if len(want) == 0 || read.everyWorkspace != (len(want) == len(asked)) {
				t.Fatalf("the single reads answered %d of %d workspaces; the arrangement shows nothing", len(want), len(asked))
			}

			// Act
			got, err := read.many(ctx, s, append(asked, "ws-gone"))

			// Assert
			if err != nil || !reflect.DeepEqual(rowsByID(got), want) {
				t.Fatalf("%s = %+v, %v; want %+v", read.name, got, err, want)
			}
		})
	}
}

func TestABatchedReadsFailures(t *testing.T) {
	tests := []struct {
		name    string
		ids     []WorkspaceID
		wantErr bool
	}{
		{name: "no workspaces reads nothing"},
		{name: "a broken read is an error", ids: []WorkspaceID{"one"}, wantErr: true},
	}
	for _, read := range batchedReads() {
		for _, tt := range tests {
			t.Run(read.name+"/"+tt.name, func(t *testing.T) {
				// Arrange
				s, log := testStore(t)
				if err := s.Close(); err != nil {
					t.Fatalf("Close: %v", err)
				}

				// Act
				got, err := read.many(context.Background(), s, tt.ids)

				// Assert
				if (err != nil) != tt.wantErr || len(rowsByID(got)) != 0 {
					t.Fatalf("%s = %+v, %v; want an error: %v", read.name, got, err, tt.wantErr)
				}
				if loggedOperation(log, read.op, "error") != tt.wantErr {
					t.Fatalf("records = %v, want an ERROR: %v", log.Records(), tt.wantErr)
				}
			})
		}
	}
}

// TestABatchedReadIsAllOrNothing pins that one row that will not decode fails
// the read, as it fails the single one, and is recorded once.
func TestABatchedReadIsAllOrNothing(t *testing.T) {
	// Arrange
	s, log := testStore(t)
	ctx := context.Background()
	good, bad := testWorkspaceNamed(t, s, "good"), testWorkspaceNamed(t, s, "bad")
	if err := s.SwapParkedConversation(ctx, bad.ID, "vendor-queue", instant, true); err != nil {
		t.Fatalf("SwapParkedConversation: %v", err)
	}
	corruptParkedClock(t, s, bad)

	// Act
	got, err := s.QueueBypassesOf(ctx, []WorkspaceID{good.ID, bad.ID})

	// Assert
	if err == nil || got != nil {
		t.Fatalf("QueueBypassesOf = %+v, %v; want the bad row's failure and nothing", got, err)
	}
	if n := len(dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.wsm.queue_bypasses_of"})); n != 1 {
		t.Fatalf("%d ERROR records, want one: %+v", n, log.Records())
	}
}
