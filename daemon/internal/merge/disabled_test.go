package merge

import (
	"context"
	"errors"
	"slices"
	"testing"

	"zettel/daemon/internal/sessionapi"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/sessionstate"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// setDisabled records WS disabled or enabled in the harness's queue, as the
// store reads it off the workspace, telling the queue nothing.
func setDisabled(t *testing.T, h *harness, ws ids.WorkspaceID, disabled bool) {
	t.Helper()
	h.db.mu.Lock()
	defer h.db.mu.Unlock()
	entries := h.db.queues[h.repoKey()]
	for i := range entries {
		if entries[i].Workspace == ws {
			entries[i].Disabled = disabled
			return
		}
	}
	t.Fatalf("%s has no queue entry", ws)
}

// wantNoError fails the test on any ERROR record.
func wantNoError(t *testing.T, h *harness) {
	t.Helper()
	if rec, found := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: dlog.LevelError}); found {
		t.Fatalf("recorded %+v, want no error for a disabled workspace", rec)
	}
}

func TestTheQueueAdmitsTheMergeBehindADisabledOne(t *testing.T) {
	// Arrange
	h := twoInLine(t)
	setDisabled(t, h, theWorkspace, true)
	h.o.DisabledChanged(theWorkspace, true)
	waiting := queueOrderOf(t, h)

	// Act
	front, _, admitted, err := h.o.admitFront(context.Background(), h.repoKey())

	// Assert
	if err != nil || !admitted || front != "ws-2" {
		t.Fatalf("admitFront = %s, %v, %v; want ws-2 admitted past the disabled merge", front, admitted, err)
	}
	if !slices.Equal(waiting, []ids.WorkspaceID{theWorkspace, "ws-2"}) {
		t.Fatalf("queue = %v, want the disabled merge kept at its place", waiting)
	}
	if got := queueOrderOf(t, h); !slices.Contains(got, theWorkspace) {
		t.Fatalf("queue = %v, want the disabled merge still in it", got)
	}
	wantNoError(t, h)
}

func TestAnEnabledMergeIsAdmittedAgain(t *testing.T) {
	// Arrange
	h := twoInLine(t)
	setDisabled(t, h, theWorkspace, true)
	h.o.DisabledChanged(theWorkspace, true)

	// Act
	setDisabled(t, h, theWorkspace, false)
	h.o.DisabledChanged(theWorkspace, false)
	front, _, admitted, err := h.o.admitFront(context.Background(), h.repoKey())

	// Assert
	if err != nil || !admitted || front != theWorkspace {
		t.Fatalf("admitFront = %s, %v, %v; want the enabled merge", front, admitted, err)
	}
}

func TestARunningMergeWhoseWorkspaceIsDisabledGoesBackToItsPlace(t *testing.T) {
	// Arrange
	c := newChain(t)
	inGate, _ := c.runner.hold(c.dirs[theWorkspace])
	enqueue(t, c.h)
	done := admitAsync(c.h, context.Background())
	<-inGate
	setDisabled(t, c.h, theWorkspace, true)

	// Act
	c.h.o.DisabledChanged(theWorkspace, true)
	<-done

	// Assert
	entry := entryIn(t, c.h, theWorkspace)
	if entry.State != mergestate.MergeQueued || !entry.Disabled {
		t.Fatalf("entry = %s, disabled %v; want it waiting", entry.State, entry.Disabled)
	}
	if _, held, _ := c.h.db.Lease(context.Background(), theWorkspace); held {
		t.Fatal("the merge put back in line still holds its merge lease")
	}
	if got, want := c.h.feed.lastAbandonedSummary(), runningSummaries[CauseDisabled]; got != want {
		t.Fatalf("the old bubble ended %q, want %q", got, want)
	}
	if entry.ColdGated {
		t.Fatal("the disabled merge is marked at a cold gate, though none stands")
	}
}

func TestDisablingAWorkspaceWhoseMergeJustSteppedAsideLeavesItOutOfLine(t *testing.T) {
	// Arrange: the merge stepped aside to fix its tests, and the run that did
	// still lets go.
	c := stepAsideScenario(t)
	r := liveRun(t, c.h, theWorkspace)
	close(r.finished)
	setDisabled(t, c.h, theWorkspace, true)

	// Act
	c.h.o.DisabledChanged(theWorkspace, true)

	// Assert
	if cause := r.abandonedFor(); cause != "" {
		t.Fatalf("the run was abandoned by %q, want it left to let go", cause)
	}
	if entry := entryIn(t, c.h, theWorkspace); entry.State != mergestate.MergeRemediating {
		t.Fatalf("entry = %s, want it left out of line on its repair", entry.State)
	}
	wantNoError(t, c.h)
}

func TestAResolvingMergeRefusedItsDisabledSessionReturnsToTheLine(t *testing.T) {
	// Arrange: C stepped aside to resolve, then its workspace was disabled, so
	// its conflict prompt is refused.
	w := newWaitingWorld(t, "ws-c")
	w.git.conflict("w1", "a1", "x.go")
	w.land(t)
	w.strand(t, "ws-c")
	setDisabled(t, w.h, "ws-c", true)
	w.h.queue.mu.Lock()
	w.h.queue.err = sessionapi.ErrWorkspaceDisabled
	w.h.queue.mu.Unlock()

	// Act
	w.h.o.resolveWaiting(context.Background(), w.h.repoKey(), "ws-c")

	// Assert
	if entry := w.entryOf(t, "ws-c"); entry.State != mergestate.MergeQueued || entry.Aside != mergestate.MergeAsideNone {
		t.Fatalf("C's entry = %+v, want it back in line rather than dropped", entry)
	}
	standing, _ := w.git.RebaseInProgress(context.Background(), w.dirs["ws-c"])
	if resolved := w.entryOf(t, "ws-c").Resolved != nil; standing != resolved {
		t.Fatalf("a rebase stands %v and the entry records its repair %v; want a rebase kept only to be continued", standing, resolved)
	}
	if got := w.prompts("ws-c", conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_CONFLICT_REPAIR); got > 1 {
		t.Fatalf("C's session was handed %d conflict prompts, want at most the refused one", got)
	}
}

func TestADisabledMergesColdGateIsAnsweredOnlyOnceEnabled(t *testing.T) {
	// Arrange
	h := twoInLine(t)
	standAtColdGate(h, theWorkspace)
	h.db.mu.Lock()
	if h.db.coldGates == nil {
		h.db.coldGates = map[ids.WorkspaceID]sessionstate.ColdGateRecord{}
	}
	h.db.coldGates[theWorkspace] = sessionstate.ColdGateRecord{}
	h.db.mu.Unlock()
	setDisabled(t, h, theWorkspace, true)

	// Act
	h.o.ColdGateRaised(theWorkspace)
	whileDisabled := compacted(h)
	setDisabled(t, h, theWorkspace, false)
	h.o.DisabledChanged(theWorkspace, false)

	// Assert
	if len(whileDisabled) != 0 {
		t.Fatalf("compacted %v while disabled, want nothing spent", whileDisabled)
	}
	if got := compacted(h); !slices.Equal(got, []ids.WorkspaceID{theWorkspace}) {
		t.Fatalf("compacted %v once enabled, want the one gate answered", got)
	}
	if got := queueOrderOf(t, h); !slices.Equal(got, []ids.WorkspaceID{theWorkspace, "ws-2"}) {
		t.Fatalf("queue = %v, want the merge kept at its place", got)
	}
}

func TestARunFailingForItsDisabledSessionGoesBackInLine(t *testing.T) {
	// Arrange: the run stands at the head, and the disable's edge has not
	// reached the queue when its step fails.
	h := twoInLine(t)
	if _, _, admitted, err := h.o.admitFront(context.Background(), h.repoKey()); err != nil || !admitted {
		t.Fatalf("admitFront = %v, %v; want the front admitted", admitted, err)
	}
	r := liveRun(t, h, theWorkspace)
	setDisabled(t, h, theWorkspace, true)

	// Act
	r.end(context.Background(), sessionapi.ErrWorkspaceDisabled)

	// Assert
	if entry := entryIn(t, h, theWorkspace); entry.State != mergestate.MergeQueued {
		t.Fatalf("entry = %s, want it waiting at its place", entry.State)
	}
	wantNoError(t, h)
}

func TestMergeDisabledTreatsAnUnreadableQueueAsEnabledAndSaysSo(t *testing.T) {
	// Arrange
	h := twoInLine(t)
	setDisabled(t, h, theWorkspace, true)
	h.db.mu.Lock()
	h.db.queueReadErr = errors.New("the store refused")
	h.db.mu.Unlock()

	// Act
	got := h.o.mergeDisabled(context.Background(), theWorkspace)

	// Assert
	if got {
		t.Fatal("mergeDisabled = true on a failed read")
	}
	if rec, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: opDisabled}); !ok || rec.Context["error"] == nil {
		t.Fatalf("record = %+v (found %v), want the failed read at ERROR", rec, ok)
	}
}
