package merge

import (
	"context"
	"errors"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/promptstate"
)

// steppedAside queues the harness's own merge and steps it aside for a
// prompt, and makes its branch exist so a requeue can put it back.
func steppedAside(t *testing.T, h *harness) mergestate.OffQueueMerge {
	t.Helper()
	enqueue(t, h)
	stepped, err := h.o.StepAsideForPrompt(context.Background(), theWorkspace)
	if err != nil || !stepped {
		t.Fatalf("StepAsideForPrompt = %v, %v; want a step aside", stepped, err)
	}
	rec, kept, err := h.db.OffQueueMergeOf(context.Background(), theWorkspace)
	if err != nil || !kept {
		t.Fatalf("OffQueueMergeOf = %+v, %v, %v; want the stepped-aside request", rec, kept, err)
	}
	branchExists(h, requestBranch(h.db.workspaces[theWorkspace], rec.Source))
	return rec
}

func TestStandsWaiting(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, h *harness)
		want    bool
	}{
		{name: "a workspace with no merge", arrange: func(t *testing.T, h *harness) {}, want: false},
		{name: "an own-branch merge waiting in line", arrange: func(t *testing.T, h *harness) { enqueue(t, h) }, want: true},
		{name: "a merge admitted to run", arrange: func(t *testing.T, h *harness) {
			enqueue(t, h)
			if err := h.db.AdmitMerge(context.Background(), h.repoKey(), theWorkspace); err != nil {
				t.Fatalf("admitting: %v", err)
			}
		}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			tt.arrange(t, h)

			// Act
			got, err := h.o.StandsWaiting(context.Background(), theWorkspace)

			// Assert
			if err != nil || got != tt.want {
				t.Fatalf("StandsWaiting = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

func TestMergeWorksIn(t *testing.T) {
	entry := func(state mergestate.MergeQueueState, slot mergestate.MergeSlot) []mergestate.MergeQueueEntry {
		return []mergestate.MergeQueueEntry{{Workspace: theWorkspace, State: state, Slot: slot}}
	}
	tests := []struct {
		name  string
		queue []mergestate.MergeQueueEntry
		want  bool
	}{
		{name: "a workspace with no merge"},
		{name: "a merge only requested", queue: entry(mergestate.MergeRequested, mergestate.MergeSlotNone)},
		{name: "a merge waiting in line", queue: entry(mergestate.MergeQueued, mergestate.MergeSlotWaiting)},
		{name: "a merge at the head and not admitted yet", queue: entry(mergestate.MergeQueued, mergestate.MergeSlotHead)},
		{name: "a merge admitted at the head", queue: entry(mergestate.MergeAdmitted, mergestate.MergeSlotHead), want: true},
		{name: "a merge fixing its tests out of line", queue: entry(mergestate.MergeRemediating, mergestate.MergeSlotFixingTests), want: true},
		{name: "a merge resolving its conflicts out of line", queue: entry(mergestate.MergeRemediating, mergestate.MergeSlotResolvingConflicts), want: true},
		{name: "a merge awaiting the slot to fix its tests", queue: entry(mergestate.MergeRemediating, mergestate.MergeSlotAwaitingFixingTests)},
		{name: "another workspace's merge", queue: []mergestate.MergeQueueEntry{{Workspace: "ws-other", State: mergestate.MergeAdmitted, Slot: mergestate.MergeSlotHead}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := resumeWorld(t, tt.queue)

			// Act
			got, err := h.o.MergeWorksIn(context.Background(), theWorkspace)

			// Assert
			if err != nil || got != tt.want {
				t.Fatalf("MergeWorksIn = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

func TestMergeWorksInSaysAFailedReadOnce(t *testing.T) {
	broken := errors.New("disk I/O error")
	tests := []struct {
		name    string
		fail    func(db *fakeDB, err error)
		err     error
		level   string
		message string
	}{
		{name: "the queues cannot be read", fail: func(db *fakeDB, err error) { db.allQueuesErr = err }, err: broken,
			level: dlog.LevelError, message: "could not tell where the workspace's merge stands in line"},
		{name: "the entry cannot be read", fail: func(db *fakeDB, err error) { db.queueReadErr = err }, err: broken,
			level: dlog.LevelError, message: "could not read the queue entry of the workspace's merge"},
		{name: "the caller went away before the queues were read", fail: func(db *fakeDB, err error) { db.allQueuesErr = err }, err: context.Canceled,
			level: dlog.LevelInfo, message: "the read of where the workspace's merge stands in line ended when its caller went away"},
		{name: "the caller went away before the entry was read", fail: func(db *fakeDB, err error) { db.queueReadErr = err }, err: context.Canceled,
			level: dlog.LevelInfo, message: "the read of the queue entry of the workspace's merge ended when its caller went away"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := resumeWorld(t, []mergestate.MergeQueueEntry{admittedEntry(theWorkspace)})
			h.db.mu.Lock()
			tt.fail(h.db, tt.err)
			h.db.mu.Unlock()

			// Act
			works, err := h.o.MergeWorksIn(context.Background(), theWorkspace)

			// Assert
			if works || !errors.Is(err, tt.err) {
				t.Fatalf("MergeWorksIn = %v, %v; want %v", works, err, tt.err)
			}
			if _, found := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: tt.level, Operation: "daemon.merge.works_in", Message: tt.message}); !found {
				t.Fatalf("records = %+v, want %q at %s", h.logs.Records(), tt.message, tt.level)
			}
		})
	}
}

func TestStepAsideForPromptTakesAWaitingMergeOffItsQueue(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	rec := steppedAside(t, h)

	// Assert: the request stands off the queue for the step aside, nothing
	// is in line, and the step aside was recorded.
	if rec.Cause != string(CausePromptStepAside) {
		t.Fatalf("cause = %q, want %q", rec.Cause, CausePromptStepAside)
	}
	if _, ok := h.entryOf(theWorkspace); ok {
		t.Fatal("the merge still stands in line")
	}
	if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: "daemon.merge.step_aside"}); !ok {
		t.Fatalf("the step aside was not recorded: %v", h.logs.Records())
	}
}

func TestStepAsideForPromptLeavesAMergeThatIsNotWaiting(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, h *harness)
	}{
		{name: "no merge", arrange: func(t *testing.T, h *harness) {}},
		{name: "an admitted merge", arrange: func(t *testing.T, h *harness) {
			enqueue(t, h)
			if err := h.db.AdmitMerge(context.Background(), h.repoKey(), theWorkspace); err != nil {
				t.Fatalf("admitting: %v", err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			tt.arrange(t, h)
			_, queuedBefore := h.entryOf(theWorkspace)

			// Act
			stepped, err := h.o.StepAsideForPrompt(context.Background(), theWorkspace)

			// Assert
			if err != nil || stepped {
				t.Fatalf("StepAsideForPrompt = %v, %v; want no step aside", stepped, err)
			}
			if _, queued := h.entryOf(theWorkspace); queued != queuedBefore {
				t.Fatal("the step aside changed the queue")
			}
			if _, kept, _ := h.db.OffQueueMergeOf(context.Background(), theWorkspace); kept {
				t.Fatal("a request was kept off the queue")
			}
		})
	}
}

func TestRequeueSteppedAsidePutsTheMergeBackInLine(t *testing.T) {
	// Arrange
	h := newHarness(t)
	rec := steppedAside(t, h)

	// Act
	requeued, err := h.o.RequeueSteppedAside(context.Background(), theWorkspace)

	// Assert: the same request is in line and the record is gone.
	if err != nil || !requeued {
		t.Fatalf("RequeueSteppedAside = %v, %v; want requeued", requeued, err)
	}
	entry, ok := h.entryOf(theWorkspace)
	if !ok || entry.State != mergestate.MergeQueued || entry.Source.Branch != rec.Source.Branch {
		t.Fatalf("queue entry = %+v (%v), want the same request queued", entry, ok)
	}
	if _, kept, _ := h.db.OffQueueMergeOf(context.Background(), theWorkspace); kept {
		t.Fatal("the requeue left the record standing")
	}
}

func TestRequeueSteppedAsideLeavesEveryOtherRequestOffItsQueue(t *testing.T) {
	// Arrange: an evicted request, which the user alone requeues.
	h := newHarness(t)
	evicted(t, h)

	// Act
	requeued, err := h.o.RequeueSteppedAside(context.Background(), theWorkspace)

	// Assert
	if err != nil || requeued {
		t.Fatalf("RequeueSteppedAside = %v, %v; want no requeue", requeued, err)
	}
	if _, kept, _ := h.db.OffQueueMergeOf(context.Background(), theWorkspace); !kept {
		t.Fatal("the evicted request was taken off its record")
	}
}

func TestRequeueSteppedAsideRecordsARequeueTheStoreRefuses(t *testing.T) {
	// Arrange: the request's branch is gone, so the requeue refuses.
	h := newHarness(t)
	enqueue(t, h)
	if stepped, err := h.o.StepAsideForPrompt(context.Background(), theWorkspace); err != nil || !stepped {
		t.Fatalf("StepAsideForPrompt = %v, %v", stepped, err)
	}

	// Act
	requeued, err := h.o.RequeueSteppedAside(context.Background(), theWorkspace)

	// Assert: the refusal reaches the caller and the request stays for the user.
	if arm := refusedArm(err); err == nil || requeued || arm != ArmBranchGone {
		t.Fatalf("RequeueSteppedAside = %v, %v (arm %q); want a branch_gone refusal", requeued, err, arm)
	}
	if _, kept, _ := h.db.OffQueueMergeOf(context.Background(), theWorkspace); !kept {
		t.Fatal("the request left its record")
	}
}

func TestStepAsideTurnEnded(t *testing.T) {
	tests := []struct {
		name         string
		arrange      func(t *testing.T, h *harness)
		wantInLine   bool
		wantOffQueue bool
	}{
		{name: "a stepped-aside merge and nothing held", arrange: func(t *testing.T, h *harness) { steppedAside(t, h) }, wantInLine: true},
		{name: "a stepped-aside merge with a prompt still held", arrange: func(t *testing.T, h *harness) {
			steppedAside(t, h)
			h.db.heldPrompts = map[ids.WorkspaceID][]promptstate.HeldPrompt{theWorkspace: {{Workspace: theWorkspace}}}
		}, wantOffQueue: true},
		{name: "an evicted merge", arrange: func(t *testing.T, h *harness) { evicted(t, h) }, wantOffQueue: true},
		{name: "a workspace with no merge", arrange: func(t *testing.T, h *harness) {}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			tt.arrange(t, h)

			// Act
			h.o.StepAsideTurnEnded(context.Background(), theWorkspace)

			// Assert
			_, inLine := h.entryOf(theWorkspace)
			_, offQueue, _ := h.db.OffQueueMergeOf(context.Background(), theWorkspace)
			if inLine != tt.wantInLine || offQueue != tt.wantOffQueue {
				t.Fatalf("in line = %v, off queue = %v; want %v, %v", inLine, offQueue, tt.wantInLine, tt.wantOffQueue)
			}
		})
	}
}

func TestStepAsideCauseIsDeclaredEverywhereACauseMustBe(t *testing.T) {
	// Arrange / Act
	arm := OffQueueCause(string(CausePromptStepAside))
	summary, declared := CausePromptStepAside.summary()

	// Assert
	if arm == nil || !declared || summary == "" {
		t.Fatalf("arm %v, summary %q (declared %v); want every declaration", arm, summary, declared)
	}
}
