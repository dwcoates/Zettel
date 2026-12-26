package merge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	statepkg "zettel/daemon/internal/state"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/sessionstate"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/wsm"
)

// TestRecoverReEnqueuesWaitingMergesInOrder covers the durable queue's whole
// point: a bounce brings back exactly what was waiting, in the order it waited.
func TestRecoverReEnqueuesWaitingMergesInOrder(t *testing.T) {
	// Arrange: three merges queued before the restart.
	h := newHarness(t)
	order := []ids.WorkspaceID{"ws-1", "ws-2", "ws-3"}
	h.register("ws-2", "ws-two")
	h.register("ws-3", "ws-three")
	for _, ws := range order {
		enqueueWorkspace(t, h, ws)
	}

	// Act.
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover failed: %v", err)
	}

	// Assert.
	entries, _ := h.db.MergeQueue(context.Background(), h.repoKey())
	for i, entry := range entries {
		if entry.Workspace != order[i] {
			t.Fatalf("after recovery the queue is %+v, want %v", entries, order)
		}
	}
}

// TestRecoverRefusesNoProofThatThisDaemonIsTheLast pins that a boot with an
// older daemon beside it can recover nothing: that daemon still runs the merges
// the store holds.
func TestRecoverRefusesNoProofThatThisDaemonIsTheLast(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	enqueue(t, h)
	leaveLease(h, staleRebaseLease)

	// Act.
	err := h.o.Recover(context.Background(), lastdaemon.Last{})

	// Assert.
	if !errors.Is(err, lastdaemon.ErrUnproven) {
		t.Fatalf("Recover = %v, want ErrUnproven", err)
	}
	if _, held, leaseErr := h.db.Lease(context.Background(), theWorkspace); leaseErr != nil || !held {
		t.Fatalf("the merge's lease stands = %v (%v), want it untouched", held, leaseErr)
	}
	if _, recorded := h.recordFor("error", "daemon.merge.recover"); !recorded {
		t.Fatal("the refusal was not recorded at ERROR")
	}
}

// TestRecoverResumesAnInFlightMergeOverACleanTarget covers the resumable case:
// nothing of the interrupted merge is half applied, so it can run again.
func TestRecoverResumesAnInFlightMergeOverACleanTarget(t *testing.T) {
	// Arrange: a merge that was admitted and whose lease survived the restart.
	h := newHarness(t)
	enqueue(t, h)
	interruptMerge(t, h)
	h.git.clean = true

	// Act.
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover failed: %v", err)
	}

	// Assert.
	entries, _ := h.db.MergeQueue(context.Background(), h.repoKey())
	if len(entries) != 1 || entries[0].State != mergestate.MergeQueued {
		t.Fatalf("the recovered entry is %+v, want it waiting again", entries)
	}
	if facts, _ := h.o.Facts(theWorkspace); facts.State != StateQueued {
		t.Fatalf("the merge is %q, want it queued for another run", facts.State)
	}
}

// TestRecoverReleasesTheStuckLease covers the invariant a stuck lease would
// break: a lease nobody holds and nobody releases refuses that workspace's every
// prompt forever.
func TestRecoverReleasesTheStuckLease(t *testing.T) {
	// Arrange: a merge whose lease survived the restart.
	h := newHarness(t)
	enqueue(t, h)
	interruptMerge(t, h)

	// Act.
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover failed: %v", err)
	}

	// Assert.
	if _, held, _ := h.db.Lease(context.Background(), theWorkspace); held {
		t.Fatal("a merge lease survived recovery")
	}
}

// TestRecoverRequeuesARecordlessMergeWhateverItsTargetHolds covers the
// owner's ruling: a merge's fate is never decided from what its target's
// working tree holds. An admitted merge with no progress record never took a
// step, so content in the target -- an untracked file, the owner's own edits
// -- is no evidence about it.
func TestRecoverRequeuesARecordlessMergeWhateverItsTargetHolds(t *testing.T) {
	// Arrange: an interrupted merge with no record, over a target whose
	// status would read unclean.
	h := newHarness(t)
	enqueue(t, h)
	interruptMerge(t, h)
	h.git.clean = false

	// Act.
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover failed: %v", err)
	}

	// Assert.
	if facts, _ := h.o.Facts(theWorkspace); facts.State != StateQueued {
		t.Fatalf("the merge is %q, want it queued for another run", facts.State)
	}
}

// TestRecoverNeverReadsTheTargetsStatus pins the same ruling at its source: the
// recovery asks git nothing about the target's working tree.
func TestRecoverNeverReadsTheTargetsStatus(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	enqueue(t, h)
	interruptMerge(t, h)

	// Act.
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover failed: %v", err)
	}

	// Assert.
	if slices.Contains(h.git.calls, "is_clean") {
		t.Fatalf("the recovery read the target's status: %v", h.git.calls)
	}
}

// TestRecoverLoudlyFailsWhenTheGeometryIsGone covers a workspace whose creation
// job no longer resolves: there is nothing left to resume into.
func TestRecoverLoudlyFailsWhenTheGeometryIsGone(t *testing.T) {
	// Arrange: an interrupted merge whose geometry was forgotten.
	h := newHarness(t)
	enqueue(t, h)
	interruptMerge(t, h)
	h.db.mu.Lock()
	delete(h.db.jobs, theWorkspace)
	h.db.mu.Unlock()

	// Act.
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover failed: %v", err)
	}

	// Assert.
	if facts, _ := h.o.Facts(theWorkspace); facts.State != StateFailed {
		t.Fatalf("the merge is %q, want it failed loudly", facts.State)
	}
}

// TestRecoverNeverLeavesAMergeInFlight covers the whole file's invariant: after
// recovery nothing is admitted-but-unowned.
func TestRecoverNeverLeavesAMergeInFlight(t *testing.T) {
	// Arrange: one resumable and one unresumable merge, in two repositories.
	h := newHarness(t)
	h.register("ws-2", "ws-two")
	enqueue(t, h)
	enqueueWorkspace(t, h, "ws-2")
	interruptMerge(t, h)
	h.git.clean = false

	// Act.
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover failed: %v", err)
	}

	// Assert.
	queues, _ := h.db.AllMergeQueues(context.Background())
	for repo, entries := range queues {
		for _, entry := range entries {
			if entry.State == mergestate.MergeAdmitted {
				t.Fatalf("%s in %s is still admitted after recovery", entry.Workspace, repo)
			}
		}
	}
}

// enqueueWorkspace queues one named workspace's merge.
func enqueueWorkspace(t *testing.T, h *harness, ws ids.WorkspaceID) {
	t.Helper()
	if err := h.o.Enqueue(context.Background(), Request{Workspace: ws, By: RequestedByUser}); err != nil {
		t.Fatalf("enqueueing %s: %v", ws, err)
	}
}

// interruptMerge leaves the store looking the way a daemon that died mid-merge
// leaves it: the entry admitted and the lease still held.
func interruptMerge(t *testing.T, h *harness) {
	t.Helper()
	if err := h.db.AdmitMerge(context.Background(), h.repoKey(), theWorkspace); err != nil {
		t.Fatalf("admitting: %v", err)
	}
	if _, err := h.db.AcquireLease(context.Background(), theWorkspace, sessionstate.HolderMerge, sessionstate.PolicyRefuse); err != nil {
		t.Fatalf("taking the lease: %v", err)
	}
}

// TestRecoverRefusesACorruptCreationJobRatherThanFailingTheMerge covers the
// corrupt-refuses-load ruling: a creation_jobs row that will not decode is
// state corruption, so the recovery FAILS THE BOOT instead of downgrading it
// into the ordinary "the geometry is gone" outcome and serving on.
func TestRecoverRefusesACorruptCreationJobRatherThanFailingTheMerge(t *testing.T) {
	// Arrange: an interrupted merge whose creation_jobs row will not decode.
	h := newHarness(t)
	enqueue(t, h)
	interruptMerge(t, h)
	h.db.mu.Lock()
	h.db.jobDecodeErrs[theWorkspace] = &statepkg.DecodeError{
		Table: "creation_jobs", Row: string(theWorkspace), Field: "actions_before",
		Err: errors.New("not valid json"),
	}
	h.db.mu.Unlock()

	// Act.
	err := h.o.Recover(context.Background(), provenLast(t))

	// Assert.
	if err == nil {
		t.Fatal("Recover over a corrupt creation_jobs row = nil, want a loud refusal")
	}
	var decodeErr *statepkg.DecodeError
	if !errors.As(err, &decodeErr) {
		t.Fatalf("Recover error = %v, want it to carry the *wsm.DecodeError", err)
	}
	refusals := dlog.FilterRecords(h.logs.Global().(*dlog.TestLogger).Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: "daemon.merge.recover"})
	inRunLog := slices.ContainsFunc(refusals, func(r dlog.Record) bool {
		_, workspaces := r.Context[dlog.KeyWorkspaceDir]
		return !workspaces
	})
	if len(refusals) != 2 || !inRunLog {
		t.Fatalf("the refusal's ERROR records = %+v, want one in the workspace's log and one in the run log", refusals)
	}
}

// forgetJob removes a workspace's recorded merge geometry, which is what a nuke
// between the shutdown and the restart leaves behind: a durable queue entry for
// a workspace whose merge can no longer be described.
func forgetJob(h *harness, ws ids.WorkspaceID) {
	h.db.mu.Lock()
	defer h.db.mu.Unlock()
	delete(h.db.jobs, ws)
}

// TestRecoverAbandonsAWaitingMergeItCannotRequeueWithTheShutdownAsTheCause is
// the daemon-shutdown producer: the durable queue survives the shutdown, so the
// restart is where a merge that cannot go back gives up, and the cause names
// the shutdown rather than leaving the queue entry to fail at the front.
func TestRecoverAbandonsAWaitingMergeItCannotRequeueWithTheShutdownAsTheCause(t *testing.T) {
	// Arrange: a merge queued before the shutdown, whose geometry is gone.
	h := newHarness(t)
	enqueue(t, h)
	forgetJob(h, theWorkspace)
	fresh, err := newOrchestrator(h.deps())
	if err != nil {
		t.Fatalf("building the successor: %v", err)
	}

	// Act.
	if err := fresh.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover failed: %v", err)
	}

	// Assert.
	want := "the daemon shut down while this merge was waiting in the queue, and the restart could not put it back"
	if got := h.feed.lastAbandonedSummary(); got != want {
		t.Fatalf("the unrecoverable merge's summary = %q, want the shutdown's own cause", got)
	}
}

// TestRecoverTakesAnUnrequeueableMergeOffItsQueue covers the durable half: the
// entry is removed, so the queue behind it is not held by a merge that can
// never be admitted.
func TestRecoverTakesAnUnrequeueableMergeOffItsQueue(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	enqueue(t, h)
	forgetJob(h, theWorkspace)
	fresh, err := newOrchestrator(h.deps())
	if err != nil {
		t.Fatalf("building the successor: %v", err)
	}

	// Act.
	if err := fresh.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover failed: %v", err)
	}

	// Assert.
	entries, _ := h.db.MergeQueue(context.Background(), h.repoKey())
	if len(entries) != 0 {
		t.Fatalf("the queue after the recovery is %+v, want the unrequeueable merge gone", entries)
	}
}

// TestRecoverRefusesTheBootWhenAWaitingMergesJobRowWillNotDecode keeps the
// corruption arm distinct from the abandon: a half-written row is evidence,
// not a merge that legitimately lost its geometry.
func TestRecoverRefusesTheBootWhenAWaitingMergesJobRowWillNotDecode(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	enqueue(t, h)
	h.db.mu.Lock()
	h.db.jobDecodeErrs[theWorkspace] = &statepkg.DecodeError{Table: "creation_jobs", Row: string(theWorkspace), Field: "layout", Err: errors.New("bad json")}
	h.db.mu.Unlock()
	fresh, err := newOrchestrator(h.deps())
	if err != nil {
		t.Fatalf("building the successor: %v", err)
	}

	// Act.
	recoverErr := fresh.Recover(context.Background(), provenLast(t))

	// Assert.
	var decodeErr *statepkg.DecodeError
	if !errors.As(recoverErr, &decodeErr) {
		t.Fatalf("Recover = %v, want the boot refused with the decode error", recoverErr)
	}
	if got := h.feed.lastMergeErrorArm(); got != "" {
		t.Fatalf("the corrupt row drew the %q terminal, want the boot refused instead", got)
	}
}

// TestRecoverResubmitsATurnAMergeDisplacedAndNeverPutBack covers the boot
// recovery's whole purpose: a merge that died holding the user's turn does not
// keep it.
func TestRecoverResubmitsATurnAMergeDisplacedAndNeverPutBack(t *testing.T) {
	// Arrange: a turn left marked displaced by a merge that never released.
	h := newHarness(t)
	h.displaceTurn("carry on with the refactor")

	// Act.
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover failed: %v", err)
	}

	// Assert.
	if n := h.queue.countOrigin(conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_DISPLACED_TURN_RESUME); n != 1 {
		t.Fatalf("the boot resubmitted the displaced turn %d times, want exactly once", n)
	}
}

// TestRecoverResubmitsTheDisplacedTurnsOwnText covers what comes back: the
// words the user typed, not an empty prompt.
func TestRecoverResubmitsTheDisplacedTurnsOwnText(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	const text = "carry on with the refactor"
	h.displaceTurn(text)

	// Act.
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover failed: %v", err)
	}

	// Assert.
	h.queue.mu.Lock()
	defer h.queue.mu.Unlock()
	if len(h.queue.submissions) != 1 {
		t.Fatalf("the boot made %d submissions, want exactly the one resubmission", len(h.queue.submissions))
	}
	got := h.queue.submissions[0].Said.GetContent().GetBlocks()[0].GetText().GetText()
	if got != text {
		t.Fatalf("the resubmitted text = %q, want %q", got, text)
	}
}

// TestASecondBootDoesNotResubmitADisplacedTurnAgain covers the exactly-once
// edge the durable claim exists for: two boots, one resubmission.
func TestASecondBootDoesNotResubmitADisplacedTurnAgain(t *testing.T) {
	// Arrange: one displaced turn, already recovered by a first boot.
	h := newHarness(t)
	h.displaceTurn("carry on with the refactor")
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("the first Recover failed: %v", err)
	}

	// Act: a second boot over the same store.
	second, err := newOrchestrator(h.deps())
	if err != nil {
		t.Fatalf("building the successor: %v", err)
	}
	if err := second.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("the second Recover failed: %v", err)
	}

	// Assert.
	if n := h.queue.countOrigin(conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_DISPLACED_TURN_RESUME); n != 1 {
		t.Fatalf("two boots resubmitted the displaced turn %d times, want exactly once", n)
	}
}

// TestRecoverClaimsADisplacedTurnEvenWhenTheResubmissionFails covers the claim
// ordering: a submission that fails must not leave the mark standing for the
// next boot to fire again.
func TestRecoverClaimsADisplacedTurnEvenWhenTheResubmissionFails(t *testing.T) {
	// Arrange: a displaced turn and a queue that refuses.
	h := newHarness(t)
	h.displaceTurn("carry on with the refactor")
	h.queue.err = errors.New("the session is gone")

	// Act.
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover failed: %v", err)
	}

	// Assert.
	h.db.mu.Lock()
	defer h.db.mu.Unlock()
	if len(h.db.retired) != 1 {
		t.Fatalf("the displaced turns claimed = %v, want the one record claimed", h.db.retired)
	}
}

// deadMergeOf leaves theWorkspace the record of a dead merge that displaced
// TURN, shaped by MUTATE, under a lease that stands when HELD.
func deadMergeOf(t *testing.T, h *harness, turn ids.TurnID, held bool, mutate func(*progressDoc)) {
	t.Helper()
	if held {
		if _, err := h.db.AcquireLeaseAs(context.Background(), theWorkspace, deadLease, sessionstate.HolderMerge, sessionstate.PolicyHold); err != nil {
			t.Fatalf("taking the lease: %v", err)
		}
	}
	doc := progressDoc{Version: progressVersion, Repo: string(h.repoKey()), Step: TabFixes, Displaced: &displacedDoc{Turn: string(turn), Text: "hi"},
		Subject: subjectDoc{TargetDir: h.repoRoot}, Active: roundDoc{Kind: TabFixes, N: 1}}
	if mutate != nil {
		mutate(&doc)
	}
	putDeadProgress(t, h, doc)
}

// deadMergeInLine puts theWorkspace in line, as the merge a dead daemon left.
func deadMergeInLine(h *harness) {
	h.db.mu.Lock()
	defer h.db.mu.Unlock()
	h.db.queues[h.repoKey()] = append(h.db.queues[h.repoKey()], mergestate.MergeQueueEntry{Workspace: theWorkspace, State: mergestate.MergeQueued, Ledger: deadLease})
}

// A DAEMON THAT BECAME THE LAST ONE WHILE IT SERVED puts back only the turns no
// merge will: the one that displaced a turn, running here or resuming from its
// record, owns it.
func TestADisplacedTurnIsPutBackOnlyWhenNoMergeWill(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, h *harness, turn ids.TurnID)
		want    int
	}{
		{name: "no merge has a record", arrange: func(*testing.T, *harness, ids.TurnID) {}, want: 1},
		{name: "a merge running here displaced it", arrange: func(t *testing.T, h *harness, turn ids.TurnID) {
			liveRun(t, h, theWorkspace).displaced = &Displaced{Turn: turn}
		}},
		{name: "a merge running here displaced none", arrange: func(t *testing.T, h *harness, _ ids.TurnID) {
			liveRun(t, h, theWorkspace)
		}, want: 1},
		{name: "a merge running here displaced another turn", arrange: func(t *testing.T, h *harness, _ ids.TurnID) {
			liveRun(t, h, theWorkspace).displaced = &Displaced{Turn: "another-turn"}
		}, want: 1},
		{name: "a dead merge that still holds its lease resumes", arrange: func(t *testing.T, h *harness, turn ids.TurnID) {
			deadMergeOf(t, h, turn, true, nil)
		}},
		{name: "a dead merge back in line holds no lease and resumes", arrange: func(t *testing.T, h *harness, turn ids.TurnID) {
			deadMergeInLine(h)
			deadMergeOf(t, h, turn, false, func(d *progressDoc) { d.BackInLine = true })
		}},
		{name: "a dead merge back in line was taken off its queue", arrange: func(t *testing.T, h *harness, turn ids.TurnID) {
			deadMergeOf(t, h, turn, false, func(d *progressDoc) { d.BackInLine = true })
		}, want: 1},
		{name: "a dead merge in line, but not back from a repair, holds no lease", arrange: func(t *testing.T, h *harness, turn ids.TurnID) {
			deadMergeInLine(h)
			deadMergeOf(t, h, turn, false, nil)
		}, want: 1},
		{name: "the record of a merge gone from its queue and lease will not decode", arrange: func(t *testing.T, h *harness, turn ids.TurnID) {
			deadMergeOf(t, h, turn, false, func(d *progressDoc) { d.Version = progressVersion + 1 })
		}, want: 1},
		{name: "a dead merge whose lease is gone never resumes", arrange: func(t *testing.T, h *harness, turn ids.TurnID) {
			deadMergeOf(t, h, turn, false, nil)
		}, want: 1},
		{name: "the dead merge displaced another turn", arrange: func(t *testing.T, h *harness, _ ids.TurnID) {
			deadMergeOf(t, h, "another-turn", true, nil)
		}, want: 1},
		{name: "the dead merge displaced none", arrange: func(t *testing.T, h *harness, turn ids.TurnID) {
			deadMergeOf(t, h, turn, true, func(d *progressDoc) { d.Displaced = nil })
		}, want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			h.displaceTurn("carry on with the refactor")
			tt.arrange(t, h, h.displaced.Turn)
			_, recorded, _ := h.db.MergeProgressOf(context.Background(), theWorkspace)

			// Act.
			h.o.RecoverDisplaced(context.Background(), provenLast(t))

			// Assert.
			if n := h.queue.countOrigin(conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_DISPLACED_TURN_RESUME); n != tt.want {
				t.Fatalf("the displaced turn was resubmitted %d times, want %d", n, tt.want)
			}
			if _, still, _ := h.db.MergeProgressOf(context.Background(), theWorkspace); still != recorded {
				t.Fatalf("the merge's record stands = %v, want it left as it was, %v", still, recorded)
			}
		})
	}
}

func TestDisplacedTurnsArePutBackOnlyOnAProof(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.displaceTurn("carry on with the refactor")

	// Act.
	h.o.RecoverDisplaced(context.Background(), lastdaemon.Last{})

	// Assert.
	if n := h.queue.countOrigin(conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_DISPLACED_TURN_RESUME); n != 0 {
		t.Fatalf("the displaced turn was resubmitted %d times, want none", n)
	}
	if rec, found := recordWith(h, "error", "daemon.merge.recover_displaced"); !found || !strings.Contains(rec.Message, "no proof") || rec.Context["error"] != lastdaemon.ErrUnproven.Error() {
		t.Fatalf("record = %+v (%v), want the refusal at ERROR", rec, found)
	}
}

// A MERGE THAT CANNOT BE READ MAY OWN THE TURN, so the turn is not put back.
func TestADisplacedTurnWhoseMergeCannotBeReadIsLeftAndRecorded(t *testing.T) {
	unreadable := errors.New("disk I/O error")
	tests := []struct {
		name    string
		arrange func(t *testing.T, h *harness, turn ids.TurnID)
		message string
	}{
		{name: "the lease", arrange: func(_ *testing.T, h *harness, _ ids.TurnID) { h.db.leaseReadErr = unreadable },
			message: "could not read whether a merge holds the workspace of a displaced turn"},
		{name: "the progress record", arrange: func(_ *testing.T, h *harness, _ ids.TurnID) { h.db.progressReadErr = unreadable },
			message: "could not read the progress of the merge that may put a displaced turn back"},
		{name: "a record that will not decode", arrange: func(t *testing.T, h *harness, turn ids.TurnID) {
			deadMergeOf(t, h, turn, true, func(d *progressDoc) { d.Version = progressVersion + 1 })
		}, message: "the progress record of the merge that may put a displaced turn back will not decode"},
		{name: "a waiting merge's record that will not decode", arrange: func(t *testing.T, h *harness, turn ids.TurnID) {
			deadMergeInLine(h)
			deadMergeOf(t, h, turn, false, func(d *progressDoc) { d.Version = progressVersion + 1 })
		}, message: "the progress record of the merge that may put a displaced turn back will not decode"},
		{name: "the queues", arrange: func(t *testing.T, h *harness, turn ids.TurnID) {
			deadMergeOf(t, h, turn, false, func(d *progressDoc) { d.BackInLine = true })
			h.db.allQueuesErr = unreadable
		}, message: "could not read whether the merge that may put a displaced turn back is still queued"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			h.displaceTurn("carry on with the refactor")
			tt.arrange(t, h, h.displaced.Turn)

			// Act.
			h.o.RecoverDisplaced(context.Background(), provenLast(t))

			// Assert.
			if rec, found := recordWith(h, "error", "daemon.merge.recover_displaced"); !found || rec.Message != tt.message || rec.Context[dlog.KeyWorkspaceID] != string(theWorkspace) {
				t.Fatalf("record = %+v (%v), want %q at ERROR", rec, found, tt.message)
			}
			if len(h.db.retired) != 0 || len(h.queue.submissions) != 0 {
				t.Fatalf("claimed %v and submitted %+v, want the turn left marked", h.db.retired, h.queue.submissions)
			}
		})
	}
}

// ONE WORKSPACE'S FAILURE KEEPS NO OTHER'S TURN FROM COMING BACK.
func TestADisplacedTurnThatCannotBeJudgedHoldsUpNoOther(t *testing.T) {
	// Arrange: the first workspace's merge has a record that will not decode.
	h := newHarness(t)
	h.displaceTurn("carry on with the refactor")
	deadMergeOf(t, h, h.displaced.Turn, true, func(d *progressDoc) { d.Version = progressVersion + 1 })
	h.o.deps.DB = orderedTurnsDB{DB: h.o.deps.DB, turns: []promptstate.Turn{
		{ID: h.displaced.Turn, Workspace: theWorkspace, Text: "carry on with the refactor", Displaced: true},
		{ID: "other-turn", Workspace: "other-workspace", Text: "and the tests", Displaced: true},
	}}
	h.db.mu.Lock()
	h.db.turns["other-workspace"] = []promptstate.Turn{{ID: "other-turn", Workspace: "other-workspace", Text: "and the tests", Displaced: true}}
	h.db.mu.Unlock()

	// Act.
	err := h.o.recoverDisplaced(context.Background())

	// Assert.
	if err == nil {
		t.Fatal("recoverDisplaced = nil, want the unreadable merge's failure")
	}
	if n := h.queue.countOrigin(conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_DISPLACED_TURN_RESUME); n != 1 {
		t.Fatalf("%d displaced turns were resubmitted, want the other workspace's alone", n)
	}
}

// orderedTurnsDB answers the displaced turns in the order given.
type orderedTurnsDB struct {
	wsm.DB
	turns []promptstate.Turn
}

func (d orderedTurnsDB) AllDisplacedTurns(context.Context) ([]promptstate.Turn, error) {
	return d.turns, nil
}

// judgedDB is a state database that says when the recovery reads whose lease
// holds a displaced turn's workspace.
type judgedDB struct {
	wsm.DB
	judging func()
}

func (d judgedDB) Lease(ctx context.Context, ws ids.WorkspaceID) (sessionstate.Lease, bool, error) {
	d.judging()
	return d.DB.Lease(ctx, ws)
}

// A RUN'S CAPTURE OF A TURN AND THE RECOVERY'S JUDGMENT OF IT NEVER OVERLAP: the
// turn's mark is durable before the run can hold the turn, so a judgment between
// the two would put back a turn the run also puts back.
func TestACaptureAndTheJudgmentOfWhoseATurnIsTakeTurns(t *testing.T) {
	tests := []struct {
		name string
		act  func(t *testing.T, h *harness, during func())
	}{
		{name: "the capture", act: func(t *testing.T, h *harness, during func()) {
			r := liveRun(t, h, theWorkspace)
			capture := h.o.deps.CaptureDisplaced
			h.o.deps.CaptureDisplaced = func(ctx context.Context, ws ids.WorkspaceID) (Displaced, bool, error) {
				during()
				return capture(ctx, ws)
			}
			if err := r.captureDisplaced(context.Background()); err != nil {
				t.Fatalf("captureDisplaced: %v", err)
			}
			if !r.hasDisplaced(h.displaced.Turn) {
				t.Fatal("the run does not hold the turn it captured")
			}
		}},
		{name: "the judgment", act: func(t *testing.T, h *harness, during func()) {
			h.o.deps.DB = judgedDB{DB: h.o.deps.DB, judging: during}
			h.o.RecoverDisplaced(context.Background(), provenLast(t))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			h.displaceTurn("carry on with the refactor")
			ran, free := false, false
			lock := h.o.displacements.For(theWorkspace)

			// Act.
			tt.act(t, h, func() {
				ran = true
				if lock.TryLock() {
					free = true
					lock.Unlock()
				}
			})

			// Assert.
			if !ran || free {
				t.Fatalf("ran %v with the workspace's displacements free %v, want them held", ran, free)
			}
		})
	}
}

func TestACaptureThatFailsLeavesTheRunNoTurn(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	failed := errors.New("the turn would not end")
	r := liveRun(t, h, theWorkspace)
	h.o.deps.CaptureDisplaced = func(context.Context, ids.WorkspaceID) (Displaced, bool, error) {
		return Displaced{Turn: "half"}, true, failed
	}

	// Act.
	err := r.captureDisplaced(context.Background())

	// Assert.
	if !errors.Is(err, failed) || r.hasDisplaced("half") {
		t.Fatalf("captureDisplaced = %v, held %v; want the failure and no turn", err, r.hasDisplaced("half"))
	}
}

// TestRecoverWithNoDisplacedTurnsResubmitsNothing covers the ordinary boot,
// where no merge ever took a turn.
func TestRecoverWithNoDisplacedTurnsResubmitsNothing(t *testing.T) {
	// Arrange.
	h := newHarness(t)

	// Act.
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover failed: %v", err)
	}

	// Assert.
	if n := h.queue.countOrigin(conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_DISPLACED_TURN_RESUME); n != 0 {
		t.Fatalf("a boot with nothing displaced resubmitted %d turns, want none", n)
	}
}

// TestRecoverSweepsTheQueueTreesADeadRunLeft covers the scratch trees an older
// daemon's merge left: they are the queue's own, and the recovery removes them.
func TestRecoverSweepsTheQueueTreesADeadRunLeft(t *testing.T) {
	// Arrange: an interrupted merge whose run left two trees behind.
	h := newHarness(t)
	enqueue(t, h)
	interruptMerge(t, h)
	lease := h.leaseID(t)
	var want []string
	for attempt := 1; attempt <= 2; attempt++ {
		dir := filepath.Join(h.stateDir, mergeTreesDir, fmt.Sprintf("%s-%d", lease, attempt))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("making a leftover tree: %v", err)
		}
		want = append(want, dir)
	}

	// Act.
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover failed: %v", err)
	}

	// Assert.
	h.git.mu.Lock()
	defer h.git.mu.Unlock()
	if !equal(h.git.removedWorktrees, want) {
		t.Fatalf("removed %v, want the dead run's trees %v", h.git.removedWorktrees, want)
	}
}

// TestRecoverSweepsTheHandoverWorkADeadRunLeft covers a daemon killed in a
// merge's handover check, which removed no work directory.
func TestRecoverSweepsTheHandoverWorkADeadRunLeft(t *testing.T) {
	// Arrange
	h := newHarness(t)
	enqueue(t, h)
	interruptMerge(t, h)
	dead := aDeadChecksWork(t, h, string(h.leaseID(t)))

	// Act
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover failed: %v", err)
	}

	// Assert
	if _, err := os.Stat(dead); !os.IsNotExist(err) {
		t.Fatalf("the dead run's handover work still stands: %v", err)
	}
	if got := len(h.recordsFor("info", opHandoverCheck, "removed the work directory of a handover check that no longer runs")); got != 1 {
		t.Errorf("%d records of the removal, want one", got)
	}
}

func TestRecoverReArmsARequestStillWaitingForItsTurn(t *testing.T) {
	// Arrange: a request recorded before the restart.
	h := newHarness(t)
	if err := h.db.RequestMerge(context.Background(), h.repoKey(), theWorkspace, ownBranch, h.clock()); err != nil {
		t.Fatalf("RequestMerge: %v", err)
	}

	// Act.
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	// Assert: re-armed, not yet in line, reported nowhere.
	if state, _ := h.entryState(); state != mergestate.MergeRequested {
		t.Fatalf("entry state = %v, want still requested", state)
	}
	if _, standing := h.o.Facts(theWorkspace); standing {
		t.Fatal("a re-armed request was reported")
	}
	h.runWait(t)
	if state, _ := h.entryState(); state != mergestate.MergeQueued {
		t.Fatalf("entry state after the wait = %v, want queued", state)
	}
}

func TestRecoverKeepsAResumedMergesSource(t *testing.T) {
	// Arrange: an admitted merge of the own branch kept open, which is not
	// the default source, interrupted.
	h := newHarness(t)
	if err := h.request(t, mergestate.MergeSource{Kind: mergestate.MergeSourceOwnBranch, KeepOpen: true}, RequestedByUser); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	before, _ := h.db.MergeQueue(context.Background(), h.repoKey())
	if len(before) != 1 {
		t.Fatalf("queue = %+v, want the one request", before)
	}
	recorded := before[0].Source
	interruptMerge(t, h)

	// Act.
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	// Assert.
	entries, _ := h.db.MergeQueue(context.Background(), h.repoKey())
	if len(entries) != 1 || !reflect.DeepEqual(entries[0].Source, recorded) || entries[0].State != mergestate.MergeQueued {
		t.Fatalf("queue = %+v, want the merge back in line with its source", entries)
	}
}

// recordedAt reports whether h logged a record at level whose message says msg.
func recordedAt(h *harness, level, msg string) bool {
	return loggedLike(h, logLike{level: level, text: msg})
}

// logLike is what a test looks for in the harness's log: every field set must
// match -- the level and operation exactly, the message by containing text,
// and each context key by its value.
type logLike struct {
	level, op, text string
	context         map[string]string
}

// loggedLike reports whether h's log holds a record like want. It is the one
// matcher every "was it recorded" helper of this package's tests reads.
func loggedLike(h *harness, want logLike) bool {
	_, ok := recordLike(h, want)
	return ok
}

// recordLike returns the first record loggedLike matches, for a test that
// asserts on what that record carries beyond the match.
func recordLike(h *harness, want logLike) (dlog.Record, bool) {
	for _, r := range h.logs.Records() {
		if want.level != "" && r.Level != want.level || want.op != "" && r.Operation != want.op || !strings.Contains(r.Message, want.text) {
			continue
		}
		matched := true
		for k, v := range want.context {
			if fmt.Sprint(r.Context[k]) != v {
				matched = false
			}
		}
		if matched {
			return r, true
		}
	}
	return dlog.Record{}, false
}

func TestRecoverSweepsTheMergeStateNoQueueEntryNames(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	// Assert
	if h.db.sweeps != 1 {
		t.Fatalf("SweepOrphanedMergeState ran %d times, want once per recovery", h.db.sweeps)
	}
}

func TestRecoverRecordsWhatTheSweepRemoved(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.db.swept = mergestate.OrphanedMergeState{ProgressRecords: 1, ClosedRounds: []mergestate.AbandonedRound{{Lease: "lease-1", Workspace: theWorkspace, Round: 1, Kind: "tests"}}}

	// Act
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	// Assert
	if !recordedAt(h, "info", "swept the merge state no queue entry names any more") {
		t.Fatal("the sweep's removals were not recorded")
	}
}

func TestRecoverRecordsEachRoundTheSweepSettledWithItsLedgerAndHold(t *testing.T) {
	heldSince := time.Date(2026, 11, 17, 13, 53, 52, 0, time.UTC)
	tests := []struct {
		name  string
		round mergestate.AbandonedRound
		want  map[string]string
	}{
		{
			name:  "a held round names its hold",
			round: mergestate.AbandonedRound{Lease: "lease-held", Workspace: theWorkspace, Round: 3, Kind: "fixes", HeldSince: &heldSince},
			want:  map[string]string{dlog.KeyWorkspaceID: string(theWorkspace), "lease": "lease-held", "round": "3", "kind": "fixes", "held": "true", "held_since": "2026-11-17T13:53:52Z"},
		},
		{
			name:  "a running round says it was not held",
			round: mergestate.AbandonedRound{Lease: "lease-running", Workspace: theWorkspace, Round: 1, Kind: "tests"},
			want:  map[string]string{dlog.KeyWorkspaceID: string(theWorkspace), "lease": "lease-running", "round": "1", "kind": "tests", "held": "false"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.db.swept = mergestate.OrphanedMergeState{ClosedRounds: []mergestate.AbandonedRound{tt.round}}

			// Act
			if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
				t.Fatalf("Recover: %v", err)
			}

			// Assert
			rec, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "info", Operation: "daemon.merge.recover",
				Message: "settled a live merge round no queue entry names any more as abandoned, clearing its hold"})
			if !ok {
				t.Fatalf("records = %+v, want the settled round recorded at INFO", h.logs.Records())
			}
			for k, v := range tt.want {
				if fmt.Sprint(rec.Context[k]) != v {
					t.Fatalf("record context %v, want %s = %s", rec.Context, k, v)
				}
			}
			if _, has := rec.Context["held_since"]; has != (tt.round.HeldSince != nil) {
				t.Fatalf("record context %v, want held_since only for a held round", rec.Context)
			}
		})
	}
}

func TestRecoverGoesOnWhenTheSweepFailsAndSaysSoAtError(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.db.sweepErr = errors.New("disk full")

	// Act
	err := h.o.Recover(context.Background(), provenLast(t))

	// Assert
	if err != nil {
		t.Fatalf("Recover = %v, want recovery to go on past a failed sweep", err)
	}
	if !recordedAt(h, "error", "could not sweep the merge state no queue entry names any more") {
		t.Fatal("the failed sweep was not recorded at ERROR")
	}
}

func TestRecoverRecordsEachMergeLeaseTheSweepReleasedWithItsWorkspaceAndTellsTheQueue(t *testing.T) {
	// Arrange: the lease an eviction left standing over no entry.
	h := newHarness(t)
	orphan := sessionstate.Lease{ID: "lease-orphan", Workspace: theWorkspace, Holder: sessionstate.HolderMerge}
	h.db.mu.Lock()
	h.db.leases[theWorkspace] = orphan
	h.db.swept = mergestate.OrphanedMergeState{ReleasedLeases: []sessionstate.Lease{orphan}}
	h.db.mu.Unlock()

	// Act.
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	// Assert.
	rec, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "info", Operation: "daemon.merge.recover", Message: "released a merge lease no queue entry names any more; the workspace takes prompts again"})
	if !ok || rec.Context[dlog.KeyWorkspaceID] != string(theWorkspace) || rec.Context["lease"] != "lease-orphan" {
		t.Fatalf("the released lease was recorded as %+v, want INFO naming its workspace and lease", rec)
	}
	h.queue.mu.Lock()
	defer h.queue.mu.Unlock()
	if n := len(h.queue.leaseEvents); n == 0 || h.queue.leaseEvents[n-1] {
		t.Fatalf("lease events %v, want the queue told the merge lease is gone", h.queue.leaseEvents)
	}
}

func TestLoggedLikeMatchesEveryFieldItIsGiven(t *testing.T) {
	// Arrange: one record.
	h := newHarness(t)
	h.logs.Global().Info("daemon.merge.test", "the merge did the thing", dlog.Context{dlog.KeyWorkspaceID: "ws-1", "round": 2})
	tests := []struct {
		name string
		want logLike
		hit  bool
	}{
		{name: "nothing asked", want: logLike{}, hit: true},
		{name: "level and op", want: logLike{level: "info", op: "daemon.merge.test"}, hit: true},
		{name: "part of the message", want: logLike{text: "did the"}, hit: true},
		{name: "a context value, any type", want: logLike{context: map[string]string{dlog.KeyWorkspaceID: "ws-1", "round": "2"}}, hit: true},
		{name: "another level", want: logLike{level: "error"}, hit: false},
		{name: "another op", want: logLike{op: "daemon.merge.other"}, hit: false},
		{name: "another message", want: logLike{text: "did nothing"}, hit: false},
		{name: "another context value", want: logLike{context: map[string]string{dlog.KeyWorkspaceID: "ws-2"}}, hit: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act / Assert.
			if got := loggedLike(h, tt.want); got != tt.hit {
				t.Fatalf("loggedLike(%+v) = %v, want %v", tt.want, got, tt.hit)
			}
		})
	}
}

func TestRecordLikeReturnsTheRecordItMatched(t *testing.T) {
	tests := []struct {
		name   string
		want   logLike
		wantOK bool
		round  string
	}{
		{name: "the first matching record is returned", want: logLike{op: "daemon.merge.test", context: map[string]string{dlog.KeyWorkspaceID: "ws-2"}}, wantOK: true, round: "3"},
		{name: "no match returns no record", want: logLike{text: "did nothing"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: two records of one operation.
			h := newHarness(t)
			h.logs.Global().Info("daemon.merge.test", "the merge did the thing", dlog.Context{dlog.KeyWorkspaceID: "ws-1", "round": 2})
			h.logs.Global().Info("daemon.merge.test", "the merge did the thing", dlog.Context{dlog.KeyWorkspaceID: "ws-2", "round": 3})

			// Act
			rec, ok := recordLike(h, tt.want)

			// Assert
			if ok != tt.wantOK {
				t.Fatalf("recordLike(%+v) ok = %v, want %v", tt.want, ok, tt.wantOK)
			}
			if tt.wantOK && fmt.Sprint(rec.Context["round"]) != tt.round {
				t.Fatalf("record %+v, want round %s", rec, tt.round)
			}
			if !tt.wantOK && rec.Message != "" {
				t.Fatalf("record %+v, want none", rec)
			}
		})
	}
}

func TestRecoverUnderAPausedQueueRecordsThatTheMergeStaysSuspended(t *testing.T) {
	// Arrange: a merge a restart interrupted in its tests, on a paused queue.
	h := newHarness(t)
	interruptedAt(t, h, atStep(TabTests, 1))
	h.db.mu.Lock()
	h.db.paused[h.repoKey()] = true
	h.db.mu.Unlock()

	// Act.
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	// Assert.
	rec, found := dlog.FindRecord(h.logs.Global().(*dlog.TestLogger).Records(), dlog.RecordQuery{
		Level: dlog.LevelInfo, Operation: "daemon.merge.recover", Message: "a suspended merge is taken back at the step it recorded; its queue is paused, so it stays suspended until the queue is resumed"})
	if !found || rec.Context["paused"] != true {
		t.Fatalf("recover record = %v (found %v), want that the merge stays suspended on its paused queue", rec, found)
	}
}

func TestRecoverUnderARunningQueueRecordsThatTheMergeResumes(t *testing.T) {
	// Arrange: a merge a restart interrupted in its tests.
	h := newHarness(t)
	interruptedAt(t, h, atStep(TabTests, 1))

	// Act.
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	// Assert.
	rec, found := dlog.FindRecord(h.logs.Global().(*dlog.TestLogger).Records(), dlog.RecordQuery{
		Level: dlog.LevelInfo, Operation: "daemon.merge.recover", Message: "a merge a restart interrupted resumes at the step it recorded"})
	if !found || rec.Context["paused"] != false {
		t.Fatalf("recover record = %v (found %v), want that the merge resumes", rec, found)
	}
}

func TestRecoverRefusesTheBootWhenTheQueuesPauseCannotBeRead(t *testing.T) {
	// Arrange: a merge a restart interrupted, and a pause that cannot be read.
	h := newHarness(t)
	interruptedAt(t, h, atStep(TabTests, 1))
	h.db.mu.Lock()
	h.db.pausedReadErr = errors.New("database is locked")
	h.db.mu.Unlock()

	// Act.
	err := h.o.Recover(context.Background(), provenLast(t))

	// Assert: the boot is refused, recorded, and nothing was taken.
	if err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("Recover = %v, want the unreadable pause", err)
	}
	rec, found := dlog.FindRecord(h.logs.Global().(*dlog.TestLogger).Records(), dlog.RecordQuery{
		Level: dlog.LevelError, Operation: "daemon.merge.recover"})
	if !found || rec.Context["repo"] != string(h.repoKey()) || rec.Context["error"] != "database is locked" {
		t.Fatalf("error record = %v (found %v), want the repo and the cause", rec, found)
	}
	if len(h.db.adopted) != 0 {
		t.Fatalf("adopted = %v, want no lease taken", h.db.adopted)
	}
}

func TestRecoverPutsARecordlessHeadBackAtItsOwnPlace(t *testing.T) {
	// Arrange: the head was interrupted before it took a step, with two
	// merges waiting behind it.
	h := newHarness(t)
	enqueue(t, h)
	queueAnother(t, h, "ws-2", "two")
	queueAnother(t, h, "ws-3", "three")
	interruptMerge(t, h)

	// Act.
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover failed: %v", err)
	}

	// Assert: it heads the line again, waiting, and was told requeued.
	queue, err := h.db.MergeQueue(context.Background(), h.repoKey())
	if err != nil || len(queue) != 3 || queue[0].Workspace != theWorkspace || queue[0].State != mergestate.MergeQueued {
		t.Fatalf("queue = %+v, %v; want the interrupted head first, waiting", queue, err)
	}
	if kinds := h.events.kinds(); len(kinds) == 0 || kinds[len(kinds)-1] != QueueChangeRequeued {
		t.Fatalf("changes = %v, want the head reported requeued", kinds)
	}
}

// staleRebaseLease is the lease a background rebase took over the harness's
// waiting merge (rebasewaiting.go): a merge holder under the hold policy.
var staleRebaseLease = sessionstate.Lease{ID: "lease-dead-rebase", Workspace: theWorkspace, Holder: sessionstate.HolderMerge, Policy: sessionstate.PolicyHold}

// leaveLease stands LEASE in the harness's store, as the process that took it
// left it when it died.
func leaveLease(h *harness, lease sessionstate.Lease) {
	h.db.mu.Lock()
	defer h.db.mu.Unlock()
	h.db.leases[lease.Workspace] = lease
}

// takeBack is one way a successor takes a waiting merge back from the store:
// a boot's recovery, or a takeover's review of the queues.
type takeBack struct {
	name string
	call func(t *testing.T, o *orchestrator) error
}

// nothingHanded is a takeover's review with no adoption still handing a
// workspace here: every merge this daemon does not hold is taken up.
func nothingHanded(ids.WorkspaceID) bool { return false }

var takeBacks = []takeBack{
	{name: "a boot's recovery", call: func(t *testing.T, o *orchestrator) error {
		return o.Recover(context.Background(), provenLast(t))
	}},
	{name: "a successor's takeover", call: func(_ *testing.T, o *orchestrator) error { return o.ReviewQueues(context.Background(), nothingHanded) }},
}

// successorOf builds the daemon that takes the harness's queue over from a
// process that died.
func successorOf(t *testing.T, h *harness) *orchestrator {
	t.Helper()
	fresh, err := newOrchestrator(h.deps())
	if err != nil {
		t.Fatalf("building the successor: %v", err)
	}
	return fresh
}

// TestTakeBackReleasesTheLeaseADeadBackgroundRebaseLeftOnAWaitingMerge covers
// the 2026-11-03 stall: a daemon exited mid background rebase, its lease
// outlived it, and the pump's every admission of the merge at the head was
// refused by it.
func TestTakeBackReleasesTheLeaseADeadBackgroundRebaseLeftOnAWaitingMerge(t *testing.T) {
	for _, tb := range takeBacks {
		t.Run(tb.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			enqueue(t, h)
			leaveLease(h, staleRebaseLease)
			fresh := successorOf(t, h)

			// Act.
			if err := tb.call(t, fresh); err != nil {
				t.Fatalf("take-back: %v", err)
			}

			// Assert.
			_, held, _ := h.db.Lease(context.Background(), theWorkspace)
			entries, _ := h.db.MergeQueue(context.Background(), h.repoKey())
			got := []any{held, len(entries) == 1 && entries[0].State == mergestate.MergeQueued}
			if want := []any{false, true}; !reflect.DeepEqual(got, want) {
				t.Fatalf("lease held, merge still waiting = %v, want %v", got, want)
			}
		})
	}
}

// TestTakeBackRecordsTheReleasedRebaseLeaseAndTellsTheQueue covers the record
// and the queue's notice of a released dead rebase's lease.
func TestTakeBackRecordsTheReleasedRebaseLeaseAndTellsTheQueue(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	enqueue(t, h)
	leaveLease(h, staleRebaseLease)
	fresh := successorOf(t, h)

	// Act.
	if err := fresh.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	// Assert.
	rec, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "info", Operation: "daemon.merge.recover",
		Message: "released the merge lease a background rebase left on a waiting merge when its process died; the merge waits in line unheld"})
	if !ok || rec.Context[dlog.KeyWorkspaceID] != string(theWorkspace) || rec.Context["lease"] != "lease-dead-rebase" {
		t.Fatalf("the released lease was recorded as %+v, want INFO naming its workspace and lease", rec)
	}
	h.queue.mu.Lock()
	defer h.queue.mu.Unlock()
	if n := len(h.queue.leaseEvents); n == 0 || h.queue.leaseEvents[n-1] {
		t.Fatalf("lease events %v, want the queue told the merge lease is gone", h.queue.leaseEvents)
	}
}

// TestTakeBackLeavesAWaitingMergesLeaseItIsNotTheMergesToJudge covers the
// leases the release must never touch: another holder's, and one a live run
// of this daemon holds.
func TestTakeBackLeavesAWaitingMergesLeaseItIsNotTheMergesToJudge(t *testing.T) {
	tests := []struct {
		name  string
		lease sessionstate.Lease
		live  bool
	}{
		{name: "another holder's lease", lease: sessionstate.Lease{ID: "lease-restart", Workspace: theWorkspace, Holder: sessionstate.HolderRestart, Policy: sessionstate.PolicyHold}},
		{name: "a live run of this daemon's", lease: staleRebaseLease, live: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			enqueue(t, h)
			leaveLease(h, tt.lease)
			fresh := successorOf(t, h)
			if tt.live {
				fresh.mu.Lock()
				fresh.runsByWorkspace[theWorkspace] = &run{ws: theWorkspace}
				fresh.mu.Unlock()
			}

			// Act.
			if err := fresh.releaseWaitingRebaseLease(context.Background(), h.repoKey(), theWorkspace); err != nil {
				t.Fatalf("release: %v", err)
			}

			// Assert.
			if got, held, _ := h.db.Lease(context.Background(), theWorkspace); !held || got.ID != tt.lease.ID {
				t.Fatalf("the lease after the take-back is %+v (held %v), want %s left standing", got, held, tt.lease.ID)
			}
		})
	}
}

// TestTakeBackRefusesWhenTheWaitingMergesLeaseCannotBeSettled covers both
// store failures: the take-back fails loudly at ERROR, and a lease it could not
// release is left as it stood.
func TestTakeBackRefusesWhenTheWaitingMergesLeaseCannotBeSettled(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(f *fakeDB)
		message string
	}{
		{name: "the lease cannot be read", arrange: func(f *fakeDB) { f.leaseReadErr = errors.New("disk I/O error") },
			message: "could not read whether a waiting merge's workspace holds a lease"},
		{name: "the lease cannot be released", arrange: func(f *fakeDB) { f.releaseErr = errors.New("disk I/O error") },
			message: "could not release the merge lease a dead background rebase left on a waiting merge"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			enqueue(t, h)
			leaveLease(h, staleRebaseLease)
			fresh := successorOf(t, h)
			h.db.mu.Lock()
			tt.arrange(h.db)
			h.db.mu.Unlock()

			// Act.
			err := fresh.releaseWaitingRebaseLease(context.Background(), h.repoKey(), theWorkspace)

			// Assert.
			h.db.mu.Lock()
			h.db.leaseReadErr = nil
			h.db.mu.Unlock()
			_, held, _ := h.db.Lease(context.Background(), theWorkspace)
			_, logged := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.merge.recover", Message: tt.message})
			if got := []any{err != nil, held, logged}; !reflect.DeepEqual(got, []any{true, true, true}) {
				t.Fatalf("failed, lease kept, logged at ERROR = %v, want all true (err %v)", got, err)
			}
		})
	}
}

func TestDisplacedResubmissionPutsTheTextBackUnderTheClaimedTurn(t *testing.T) {
	// Act
	sub := displacedResubmission("ws-1", "again", "the displaced work")

	// Assert
	if sub.WS != "ws-1" || sub.Turn != "again" || sub.Said.GetContent().GetBlocks()[0].GetText().GetText() != "the displaced work" ||
		sub.Origin != conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_DISPLACED_TURN_RESUME {
		t.Fatalf("submission = %+v, want the text put back under the claimed turn and the displaced-turn origin", sub)
	}
}

func TestARestartTakesAWaitingReturnerBackToResumeAtItsPlace(t *testing.T) {
	// Arrange: the failed head came back in line, first, and the daemon
	// restarts before it heads the queue.
	c := returnedScenario(t)
	c.h.restart(t)
	c.wire(c.h.o)

	// Act
	if err := c.h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	// Assert
	if !c.h.o.pendingResume(theWorkspace) {
		t.Fatal("the waiting returner was not taken back to resume")
	}
	if entry, _ := c.entryOf(t, theWorkspace); entry.State != mergestate.MergeQueued || c.lineOrder(t)[0] != theWorkspace {
		t.Fatalf("returner = %+v, line %v; want it still waiting first", entry, c.lineOrder(t))
	}
}

func TestRecoverBackInLineRefusesAWaitingMergesRecordItsReturnDidNotWrite(t *testing.T) {
	const stray = "refusing the take-back: a waiting merge carries a record its return did not write"
	tests := []struct {
		name       string
		backInLine bool
		version    int
		ledger     func(entry mergestate.MergeQueueEntry) ids.LeaseID
		message    string
		invariant  bool
	}{
		{name: "a record that is not back in line", version: progressVersion,
			ledger: func(entry mergestate.MergeQueueEntry) ids.LeaseID { return entry.Ledger }, message: stray, invariant: true},
		{name: "a record under another lease than the entry's ledger", backInLine: true, version: progressVersion,
			ledger: func(mergestate.MergeQueueEntry) ids.LeaseID { return "another-lease" }, message: stray, invariant: true},
		{name: "a record that will not decode", backInLine: true, version: progressVersion + 1,
			ledger:  func(entry mergestate.MergeQueueEntry) ids.LeaseID { return entry.Ledger },
			message: "refusing the take-back: a waiting merge's progress record will not decode"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			enqueue(t, h)
			entry := entryIn(t, h, theWorkspace)
			doc := progressDoc{Version: tt.version, Repo: string(h.repoKey()), Step: TabFixes, BackInLine: tt.backInLine,
				Subject: subjectDoc{TargetDir: h.repoRoot}, Active: roundDoc{Kind: TabFixes, N: 1}}
			encoded, err := json.Marshal(doc)
			if err != nil {
				t.Fatalf("json.Marshal: %v", err)
			}
			if err := h.db.PutMergeProgress(context.Background(), mergestate.MergeProgress{Workspace: theWorkspace, Lease: tt.ledger(entry), UpdatedAt: time.Now(), Document: encoded}); err != nil {
				t.Fatalf("PutMergeProgress: %v", err)
			}

			// Act
			err = h.o.recoverBackInLine(context.Background(), h.repoKey(), entry)

			// Assert
			if err == nil {
				t.Fatal("recoverBackInLine = nil, want the record refused")
			}
			rec, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.merge.recover", Message: tt.message})
			if !ok || rec.Context[dlog.KeyWorkspaceID] != string(theWorkspace) || (rec.Context["invariant_violation"] != nil) != tt.invariant {
				t.Fatalf("ERROR record = %+v (found %v), want the workspace, the invariant named %v", rec, ok, tt.invariant)
			}
			if h.o.pendingResume(theWorkspace) {
				t.Fatal("the refused record was taken back to resume")
			}
		})
	}
}

func TestRecoverBackInLineTakesNothingOfAWaitingMergeWithNoRecord(t *testing.T) {
	// Arrange
	h := newHarness(t)
	enqueue(t, h)

	// Act
	err := h.o.recoverBackInLine(context.Background(), h.repoKey(), entryIn(t, h, theWorkspace))

	// Assert
	if err != nil || h.o.pendingResume(theWorkspace) {
		t.Fatalf("recoverBackInLine = %v, pending %v; want an ordinary waiting merge left as it is", err, h.o.pendingResume(theWorkspace))
	}
}

func TestTakingBackAWaitingSyncMergeAsksForTheParkOfItsSession(t *testing.T) {
	tests := []struct {
		name string
		take func(h *harness) error
	}{
		{name: "the boot", take: func(h *harness) error { return h.o.Recover(context.Background(), provenLast(t)) }},
		{name: "a takeover", take: func(h *harness) error { return h.o.AdoptWorkspace(context.Background(), theWorkspace) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a sync merge waiting in line across a restart.
			h := newHarness(t)
			enqueue(t, h)
			entry, _ := h.entryOf(theWorkspace)
			h.restart(t)
			h.parksAsked()

			// Act.
			if err := tt.take(h); err != nil {
				t.Fatalf("taking the merges back: %v", err)
			}

			// Assert.
			parks := h.parksAsked()
			if len(parks) != 1 || parks[0] != (parkAsk{ws: theWorkspace, repo: h.repoKey(), ledger: entry.Ledger}) {
				t.Fatalf("parks = %+v, want one scoped to the entry %+v", parks, entry)
			}
		})
	}
}

func TestRecoverAsksNoParkForAnAdmittedMerge(t *testing.T) {
	// Arrange: a merge admitted when the daemon died runs on its session.
	h := newHarness(t)
	enqueue(t, h)
	interruptMerge(t, h)
	h.git.clean = true
	h.parksAsked()

	// Act.
	if err := h.o.Recover(context.Background(), provenLast(t)); err != nil {
		t.Fatalf("Recover failed: %v", err)
	}

	// Assert.
	if parks := h.parksAsked(); len(parks) != 0 {
		t.Fatalf("parks = %+v, want none for an admitted merge", parks)
	}
}

// TestPublishRosterQueuesTellsTheRosterEveryQueueAndRecoversNothing pins what
// a joining daemon tells its roster before it adopts: each repository's queue
// as the store holds it, with no merge admitted or resumed.
func TestPublishRosterQueuesTellsTheRosterEveryQueueAndRecoversNothing(t *testing.T) {
	// Arrange: two merges queued.
	h := newHarness(t)
	h.register("ws-2", "ws-two")
	for _, ws := range []ids.WorkspaceID{"ws-1", "ws-2"} {
		enqueueWorkspace(t, h, ws)
	}
	before, _ := h.db.MergeQueue(context.Background(), h.repoKey())

	// Act.
	if err := h.o.PublishRosterQueues(context.Background()); err != nil {
		t.Fatalf("PublishRosterQueues: %v", err)
	}

	// Assert.
	after, _ := h.db.MergeQueue(context.Background(), h.repoKey())
	told := h.sidebar.queueOf(h.repoKey()).Workspaces
	if !slices.Equal(told, []ids.WorkspaceID{"ws-1", "ws-2"}) || !reflect.DeepEqual(before, after) {
		t.Fatalf("roster told %v, queue %+v -> %+v; want both merges told and the queue untouched", told, before, after)
	}
}

// TestPublishRosterQueuesFailsLoudlyOnAFailedRead pins the error path: the
// caller is told, the canonical log records it, and the roster is told nothing.
func TestPublishRosterQueuesFailsLoudlyOnAFailedRead(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	enqueueWorkspace(t, h, "ws-1")
	h.db.allQueuesErr = errors.New("disk gone")
	toldBefore := h.sidebar.toldCount()

	// Act.
	err := h.o.PublishRosterQueues(context.Background())

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "disk gone") {
		t.Fatalf("err = %v, want the read's failure", err)
	}
	if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.merge.roster_queues"}); !ok {
		t.Fatalf("no ERROR record of the failed read")
	}
	if h.sidebar.toldCount() != toldBefore {
		t.Fatalf("the roster was told %d queues after a failed read", h.sidebar.toldCount()-toldBefore)
	}
}

// TestQueueReposAnswersEveryRepositoryInKeyOrder pins the one order every walk
// over all the merge queues takes.
func TestQueueReposAnswersEveryRepositoryInKeyOrder(t *testing.T) {
	cases := []struct {
		name   string
		queues map[mergestate.RepoKey][]mergestate.MergeQueueEntry
		want   []mergestate.RepoKey
	}{
		{name: "no queue answers none", queues: nil, want: []mergestate.RepoKey{}},
		{name: "every repository in key order", queues: map[mergestate.RepoKey][]mergestate.MergeQueueEntry{"/b": nil, "/a": {{Workspace: "ws-1"}}, "/c": nil}, want: []mergestate.RepoKey{"/a", "/b", "/c"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := queueRepos(tc.queues)

			// Assert
			if !slices.Equal(got, tc.want) {
				t.Fatalf("queueRepos = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestPublishRosterQueuesTellsAnEmptyRegisteredQueue pins that a joining
// daemon tells its roster every registered repository's queue, so an empty
// queue's pause is drawn from the boot on.
func TestPublishRosterQueuesTellsAnEmptyRegisteredQueue(t *testing.T) {
	// Arrange: no merge queued, and the queue paused.
	h := newHarness(t)
	if err := h.db.SetMergeQueuePaused(context.Background(), scopedKey(h), &mergestate.MergeQueuePause{At: time.Now(), By: mergestate.MergeQueuePauser{Kind: mergestate.MergeQueuePauserUser}}); err != nil {
		t.Fatalf("SetMergeQueuePaused: %v", err)
	}

	// Act.
	if err := h.o.PublishRosterQueues(context.Background()); err != nil {
		t.Fatalf("PublishRosterQueues: %v", err)
	}

	// Assert.
	told := h.sidebar.queueOf(scopedKey(h))
	if told.Repository != theRepository || told.Pause == nil || len(told.Workspaces) != 0 {
		t.Fatalf("roster told %+v, want the empty paused queue of %s", told, theRepository)
	}
}

// TestPublishRosterQueuesFailsLoudlyOnAFailedRegistryRead pins the registry's
// error path: the caller is told, the canonical log records it, and the
// roster is told nothing.
func TestPublishRosterQueuesFailsLoudlyOnAFailedRegistryRead(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.db.mu.Lock()
	h.db.reposErr = errors.New("registry gone")
	h.db.mu.Unlock()

	// Act.
	err := h.o.PublishRosterQueues(context.Background())

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "registry gone") {
		t.Fatalf("err = %v, want the registry read's failure", err)
	}
	if rec, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.merge.roster_queues"}); !ok || rec.Context["error"] == nil {
		t.Fatalf("no ERROR record of the failed registry read: %+v", h.logs.Records())
	}
	if told := h.sidebar.toldCount(); told != 0 {
		t.Fatalf("the roster was told %d queues after a failed registry read", told)
	}
}
