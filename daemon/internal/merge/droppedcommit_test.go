package merge

import (
	"context"
	"errors"
	"testing"

	"zettel/daemon/internal/state/mergestate"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
)

// droppedOf answers the commits the harness's workspace's queue entry
// declares dropped, "" when it declares none.
func droppedOf(t *testing.T, h *harness, repo mergestate.RepoKey) mergestate.DroppedCommits {
	t.Helper()
	h.db.mu.Lock()
	defer h.db.mu.Unlock()
	for _, entry := range h.db.queues[repo] {
		if entry.Workspace == theWorkspace && entry.Resolved != nil {
			return entry.Resolved.Dropped
		}
	}
	return ""
}

func TestDroppedCommitRecordsTheConflictResolutionsDeclaration(t *testing.T) {
	// Arrange
	h := newHarness(t)
	enqueue(t, h)
	repo := resolvedEntry(t, h)
	openTurn(h, "turn-resolve", conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_CONFLICT_REPAIR)

	// Act
	err := h.o.DroppedCommit(context.Background(), theWorkspace, "774e33bd4b", "reverted since")

	// Assert
	if err != nil {
		t.Fatalf("DroppedCommit: %v", err)
	}
	if got := droppedOf(t, h, repo); got != "774e33bd4b reverted since" {
		t.Fatalf("dropped = %q, want the commit and its reason", got)
	}
	record, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: "daemon.merge.dropped_commit"})
	if !ok || record.Context[dlog.KeyWorkspaceID] != string(theWorkspace) || record.Context["commit"] != "774e33bd4b" || record.Context["reason"] != "reverted since" {
		t.Fatalf("records = %v, want the declaration at INFO with the workspace, the commit and its reason", h.logs.Records())
	}
}

func TestDroppedCommitRefusesAWorkspaceRunningNoConflictResolution(t *testing.T) {
	// Arrange
	h := newHarness(t)
	enqueue(t, h)
	repo := resolvedEntry(t, h)
	openTurn(h, "turn-other", conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_TEST_REPAIR)

	// Act
	err := h.o.DroppedCommit(context.Background(), theWorkspace, "774e33bd4b", "reverted")

	// Assert
	var refusal *RefusalError
	if !errors.As(err, &refusal) || refusal.Arm != ArmNoRepairTurn {
		t.Fatalf("DroppedCommit = %v, want it refused %s", err, ArmNoRepairTurn)
	}
	if got := droppedOf(t, h, repo); got != "" {
		t.Fatalf("dropped = %q, want none recorded", got)
	}
	if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: "daemon.merge.dropped_commit",
		Message: "refused a dropped commit's declaration from a workspace running no conflict resolution of its merge"}); !ok {
		t.Fatalf("records = %v, want the refusal at INFO", h.logs.Records())
	}
}

func TestDroppedCommitThatCannotReadOrRecordFailsLoudly(t *testing.T) {
	tests := []struct {
		name       string
		arrange    func(h *harness)
		want       string
		wantRecord string
	}{
		{name: "the open turns cannot be read", arrange: func(h *harness) { h.db.openTurnsErr = errors.New("turns unreadable") },
			want: "turns unreadable", wantRecord: "could not read whether the workspace runs a conflict resolution; the declaration of a dropped commit is not recorded"},
		{name: "the declaration cannot be recorded", arrange: func(h *harness) { h.db.declareDroppedErr = errors.New("queue unwritable") },
			want: "queue unwritable", wantRecord: "could not record the conflict resolution's declaration of a dropped commit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			enqueue(t, h)
			resolvedEntry(t, h)
			openTurn(h, "turn-resolve", conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_CONFLICT_REPAIR)
			h.db.mu.Lock()
			tt.arrange(h)
			h.db.mu.Unlock()

			// Act
			err := h.o.DroppedCommit(context.Background(), theWorkspace, "774e33bd4b", "reverted")

			// Assert
			if err == nil || err.Error() != tt.want {
				t.Fatalf("DroppedCommit = %v, want %s", err, tt.want)
			}
			if record, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: "daemon.merge.dropped_commit", Message: tt.wantRecord}); !ok || record.Context["error"] != tt.want {
				t.Fatalf("records = %v, want %q at ERROR with its cause", h.logs.Records(), tt.wantRecord)
			}
		})
	}
}
