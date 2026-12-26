package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/logging/repeats/repeatstest"
	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
	"zettel/shim-claude-sidecar/internal/discover"
	"zettel/shim-claude-sidecar/internal/logging"
	"zettel/shim-claude-sidecar/internal/tail"
)

func ownerIndexFor(t *testing.T) (*ownerIndex, *repeatstest.Capture) {
	t.Helper()
	logs := &repeatstest.Capture{}
	log := logging.New(io.Discard, logs).With(logging.Context{Component: "owner-test"})
	return newOwnerIndex(log), logs
}

func spoolTarget(path, taskID string) discover.Target {
	return discover.Target{Path: path, TaskID: taskID}
}

func TestOwnerResolvesByTaskID(t *testing.T) {
	// Arrange.
	index, _ := ownerIndexFor(t)
	index.observe(observation{taskID: "b1", activityID: "call-1", agentID: ""})

	// Act.
	got, ok := index.resolve(spoolTarget("/private/tmp/b1.output", "b1"))

	// Assert.
	if !ok || got.activityID != "call-1" {
		t.Fatalf("resolve = %+v ok=%t, want the spawning call", got, ok)
	}
}

func TestOwnerResolvesByExactOutputPath(t *testing.T) {
	// Arrange: the vendor named this exact file, which needs no id comparison.
	index, _ := ownerIndexFor(t)
	index.observe(observation{taskID: "b1", activityID: "call-1", outputPath: "/private/tmp/b1.output"})

	// Act.
	got, ok := index.resolve(spoolTarget("/private/tmp/b1.output", "b1"))

	// Assert.
	if !ok || got.activityID != "call-1" {
		t.Fatalf("resolve = %+v ok=%t, want the spawning call", got, ok)
	}
}

func TestOwnerIsUnknownUntilASpawnIsObserved(t *testing.T) {
	// Arrange.
	index, _ := ownerIndexFor(t)

	// Act.
	_, ok := index.resolve(spoolTarget("/private/tmp/b1.output", "b1"))

	// Assert.
	if ok {
		t.Fatal("a spool resolved to an owner nobody reported")
	}
}

func TestConflictingSpawnsResolveToNothing(t *testing.T) {
	// Arrange: two calls claim one task.
	index, _ := ownerIndexFor(t)
	index.observe(observation{taskID: "b1", activityID: "call-1"})
	index.observe(observation{taskID: "b1", activityID: "call-2"})

	// Act.
	_, ok := index.resolve(spoolTarget("/private/tmp/b1.output", "b1"))

	// Assert: guessing between two claims is how one run's output lands in
	// another run's card.
	if ok {
		t.Fatal("a conflicted task resolved to a guess")
	}
}

func TestConflictingSpawnsAreLoggedAsAnError(t *testing.T) {
	// Arrange.
	index, logs := ownerIndexFor(t)
	index.observe(observation{taskID: "b1", activityID: "call-1"})

	// Act.
	index.observe(observation{taskID: "b1", activityID: "call-2"})

	// Assert: the conflict is its own operation at error, naming the task it
	// made permanently unresolvable.
	rec := requireOnceIn(t, parseLogLines(t, logs.Lines()), "record-spawn-conflict", "error")
	if got := ctxString(t, rec, "task_id"); got != "b1" {
		t.Fatalf("task_id = %q, want the conflicted task", got)
	}
}

func TestASpawnRePortedByTheSameCallIsNotAConflict(t *testing.T) {
	// Arrange: a re-read record reports the same spawn again.
	index, _ := ownerIndexFor(t)
	index.observe(observation{taskID: "b1", activityID: "call-1"})

	// Act.
	index.observe(observation{taskID: "b1", activityID: "call-1"})
	_, ok := index.resolve(spoolTarget("/private/tmp/b1.output", "b1"))

	// Assert.
	if !ok {
		t.Fatal("a replayed spawn observation was treated as a conflict")
	}
}

func TestAMismatchedOutputPathRefusesResolution(t *testing.T) {
	// Arrange: the task's authoritative output is elsewhere.
	index, _ := ownerIndexFor(t)
	index.observe(observation{taskID: "b1", activityID: "call-1", outputPath: "/private/tmp/elsewhere.output"})

	// Act.
	_, ok := index.resolve(spoolTarget("/private/tmp/b1.output", "b1"))

	// Assert.
	if ok {
		t.Fatal("a spool resolved against a task whose authoritative output is a different file")
	}
}

func TestAnOwnerRefusalIsStatedOncePerSpool(t *testing.T) {
	tests := []struct {
		name      string
		arrange   func(index *ownerIndex)
		operation string
	}{
		{
			name: "a task two calls claim",
			arrange: func(index *ownerIndex) {
				index.observe(observation{taskID: "b1", activityID: "call-1"})
				index.observe(observation{taskID: "b1", activityID: "call-2"})
			},
			operation: "resolve-spool-owner-conflicted",
		},
		{
			name: "a task whose authoritative output is another file",
			arrange: func(index *ownerIndex) {
				index.observe(observation{taskID: "b1", activityID: "call-1", outputPath: "/private/tmp/elsewhere.output"})
			},
			operation: "resolve-spool-owner-path-mismatch",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a refused spool is never read, so every rescan resolves it
			// again.
			index, logs := ownerIndexFor(t)
			tc.arrange(index)

			// Act.
			index.resolve(spoolTarget("/private/tmp/b1.output", "b1"))
			index.resolve(spoolTarget("/private/tmp/b1.output", "b1"))

			// Assert: one ERROR naming the spool, not one per pass.
			rec := requireOnceIn(t, parseLogLines(t, logs.Lines()), tc.operation, "error")
			if got := ctxString(t, rec, "path"); got != "/private/tmp/b1.output" {
				t.Fatalf("path = %q, want the refused spool", got)
			}
		})
	}
}

func TestASpawnWithNoCallIsRejected(t *testing.T) {
	// Arrange.
	index, logs := ownerIndexFor(t)

	// Act.
	index.observe(observation{taskID: "b1"})

	// Assert.
	if _, ok := index.resolve(spoolTarget("/private/tmp/b1.output", "b1")); ok {
		t.Fatal("a spawn naming no call was recorded")
	}
	requireOnceIn(t, parseLogLines(t, logs.Lines()), "record-spawn", "error")
}

func TestTaskSpawnedRejectsIncompleteWorkspaceAttribution(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})

	// Act.
	h.sc.TaskSpawned("b1", "call-1", "agent-1", "/tmp/b1.output", false, "", "", "", noLaunch)

	// Assert.
	if _, ok := h.sc.owners.resolve(spoolTarget("/tmp/b1.output", "b1")); ok {
		t.Fatal("spawn with no workspace attribution was recorded")
	}
	h.requireOnce(t, "record-spawn", "error")
}

func TestMainAgentOfASessionTranscriptIsItsFileName(t *testing.T) {
	// Arrange: the per-record sessionId diverges from the file's; the file wins.
	index, _ := ownerIndexFor(t)

	// Act.
	got := index.mainAgentFor(discover.Target{Path: "/c/projects/p/sess-1.jsonl", SessionID: "sess-1"})

	// Assert.
	if got != "sess-1" {
		t.Fatalf("main agent = %q, want the transcript file's own session uuid", got)
	}
}

func TestObserverNormalizesTheOutputPath(t *testing.T) {
	// Arrange: the converter reports the /tmp spelling of a /private/tmp file.
	h := newHarness(t, &fakeStore{})
	spool := h.spoolFile(t, "b1", "hello\n")

	// Act.
	h.sc.TaskSpawned("b1", "call-1", "", filepath.Join(h.base, "spool", "claude-501", "proj", "runtime-sess", "tasks", "b1.output"), false, "/workspace", "workspace-id", "session-1", noLaunch)
	got, ok := h.sc.owners.resolve(spoolTarget(spool, "b1"))

	// Assert: the same file must not read as two.
	if !ok || got.activityID != "call-1" {
		t.Fatalf("resolve = %+v ok=%t, want the spawn found under the resolved spelling", got, ok)
	}
}

func TestAStopMintsTheCancelledTerminalThroughTheSpoolsReader(t *testing.T) {
	// Arrange. The terminal owes the OUTPUT the run produced, and only the
	// spool's handler holds those bytes — so the transcript's converter reports
	// the stop and the reader mints the terminal here.
	store := &fakeStore{}
	h := newHarness(t, store)
	spool := h.spoolFile(t, "b1stopped", "partial work\n")
	h.sc.TaskSpawned("b1stopped", "toolu_stopped_run", "", spool, false, "/workspace", "workspace-id", "session-1", noLaunch)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.readAll()

	// Act.
	h.sc.TaskStopped("b1stopped")

	// Assert.
	cut := interruptedFor(store.writes, "toolu_stopped_run")
	if cut == nil {
		t.Fatalf("no cancelled terminal was written for the stopped run: %s", h.logText())
	}
	if cut.GetByUser() == nil {
		t.Fatalf("a stop is a person's decision and must state by_user: %v", cut.GetCause())
	}
	if got := cut.GetOutput().GetText().GetStdout(); got != "partial work\n" {
		t.Fatalf("cancelled stdout = %q, want the output the spool held", got)
	}
}

func TestAStoppedRunIsNeverConcludedLost(t *testing.T) {
	// Arrange. Deliberately-stopped work must resolve CANCELLED, never LOST:
	// the sweep is what would restate it, so the subject is the sweep.
	store := &fakeStore{}
	h := newHarness(t, store)
	spool := h.spoolFile(t, "b1stopswept", "partial work\n")
	h.sc.TaskSpawned("b1stopswept", "toolu_stopswept_run", "", spool, false, "/workspace", "workspace-id", "session-1", noLaunch)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.readAll()
	h.sc.TaskStopped("b1stopswept")

	// Act.
	h.advance(24 * time.Hour)
	h.sc.sweep()

	// Assert: the policy reached no LOST conclusion (its conclusions are the
	// warn-level `lost-policy` records), so no terminal branch of the seam ran.
	h.requireNone(t, "lost-policy", "warn")
	for _, operation := range []string{"lost-terminal", "lost-terminal-unwatched", "lost-terminal-residue", "lost-terminal-unsupported"} {
		h.requireNone(t, operation, "")
	}
}

func TestAStopForAnUnclaimedSpoolIsHeldAndAppliedOnClaim(t *testing.T) {
	// Arrange. A spool is frequently written before the transcript line naming
	// it, so a stop arriving in that window has no reader to mint its terminal —
	// and dropping it would leave the run to be concluded LOST instead.
	store := &fakeStore{}
	h := newHarness(t, store)
	spool := h.spoolFile(t, "b1late", "work before the claim\n")
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Act: the stop arrives while the spool is still unowned, and only then does
	// its launch appear.
	h.sc.TaskStopped("b1late")
	if cut := interruptedFor(store.writes, "toolu_late_run"); cut != nil {
		t.Fatal("a terminal was minted for a spool that had no reader yet")
	}
	h.sc.TaskSpawned("b1late", "toolu_late_run", "", spool, false, "/workspace", "workspace-id", "session-1", noLaunch)
	h.sc.rescan()
	h.readAll()

	// Assert.
	cut := interruptedFor(store.writes, "toolu_late_run")
	if cut == nil {
		t.Fatalf("the held stop was never applied once the spool was claimed: %s", h.logText())
	}
	if cut.GetByUser() == nil {
		t.Fatalf("the applied stop must still state by_user: %v", cut.GetCause())
	}
}

// lapsedSpoolWithAStoppedRun arranges the shape realtest 3 produced: a spool
// whose hold lapsed before the transcript backlog delivered the launch line, and
// whose spawning call and stop are only then read off that transcript. A lapsed
// spool is not read, so the launch CLAIMS it: the next rescan reads it as the
// shell run it is, and its first durable batch applies the waiting stop. It
// answers the harness.
func lapsedSpoolWithAStoppedRun(t *testing.T, store *fakeStore, task, run, output string) *harness {
	t.Helper()
	h := newHarness(t, store)
	spool := h.spoolFile(t, task, output)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.advance(UnownedSpoolWindow)
	h.sc.rescan()
	if _, watched := h.sc.watchers[spool]; watched {
		t.Fatal("a lapsed unclaimed spool was read before anything claimed it")
	}
	// Only now does the transcript catch up and state who owned it and that a
	// person stopped it.
	h.sc.TaskSpawned(task, run, "", spool, false, "/workspace", "workspace-id", "session-1", noLaunch)
	h.sc.TaskStopped(task)
	h.sc.rescan()
	h.readAll()
	return h
}

func TestAStopMintsTheCancelledTerminalForASpoolClaimedAfterItsHoldLapsed(t *testing.T) {
	// Arrange. A lapsed hold says nothing about the run. The launch line naming
	// it arrives after the hold lapsed, which is the ordinary shape of a restart
	// with a transcript backlog, and the stop that follows must still settle it.
	store := &fakeStore{}

	// Act.
	lapsedSpoolWithAStoppedRun(t, store, "b1lapsedstop", "toolu_lapsed_run", "partial work\n")

	// Assert.
	cut := interruptedFor(store.writes, "toolu_lapsed_run")
	if cut == nil {
		t.Fatal("no cancelled terminal was written for a run stopped after its spool's hold lapsed")
	}
	if cut.GetByUser() == nil {
		t.Fatalf("a stop is a person's decision and must state by_user: %v", cut.GetCause())
	}
}

func TestTheLapsedSpoolsCancelledTerminalCarriesTheOutputItRead(t *testing.T) {
	// Arrange. A terminal owes the run's output, and the claimed spool's handler
	// is its sole reader — so it must carry what it read rather than settling
	// the run as though nothing had been observed.
	store := &fakeStore{}

	// Act.
	lapsedSpoolWithAStoppedRun(t, store, "b1lapsedbytes", "toolu_lapsed_bytes", "partial work\n")

	// Assert.
	got := interruptedFor(store.writes, "toolu_lapsed_bytes").GetOutput().GetText().GetStdout()
	if got != "partial work\n" {
		t.Fatalf("cancelled stdout = %q, want the output the claimed spool held", got)
	}
}

func TestAStopForASpoolClaimedAfterItsHoldLapsedStatesNoConverterGap(t *testing.T) {
	// Arrange. The reader states a converter that could not be asked for a
	// terminal at error level; a claimed shell spool CAN be asked for one.
	store := &fakeStore{}

	// Act.
	h := lapsedSpoolWithAStoppedRun(t, store, "b1lapsedquiet", "toolu_lapsed_quiet", "partial work\n")

	// Assert.
	h.requireNone(t, "cancel-terminal", "error")
}

func TestAStopWithNoTaskIsRefusedLoudly(t *testing.T) {
	// Arrange. A stop that names no task names no run, and attributing it to
	// anything would settle a row on a guess.
	h := newHarness(t, &fakeStore{})

	// Act.
	h.sc.TaskStopped("")

	// Assert.
	h.requireOnce(t, "task-stopped", "error")
}

// interruptedFor answers the interrupted terminal a producer wrote for a run,
// or nil when it wrote none.
func interruptedFor(batches []*storev1.EntryBatch, run string) *conversationv1.AgentBashInterrupted {
	var out *conversationv1.AgentBashInterrupted
	for _, batch := range batches {
		for _, e := range batch.GetEntries() {
			bash := e.GetAgentUpdate().GetBash()
			if bash.GetRun().GetValue() != run {
				continue
			}
			if cut := bash.GetFrame().GetSuccess().GetInterrupted(); cut != nil {
				out = cut
			}
		}
	}
	return out
}

func TestABackgroundedSpawnIsKnownByItsTaskIdForTheSpool(t *testing.T) {
	// Arrange. A task SPOOL is keyed by task id, which is the identity its
	// discovery target carries.
	index, _ := ownerIndexFor(t)
	index.observe(observation{taskID: "a15", activityID: "toolu_spawn", backgrounded: true})

	// Act.
	got := index.backgroundedFor(spoolTarget("/private/tmp/a15.output", "a15"))

	// Assert.
	if !got {
		t.Fatal("a backgrounded spawn is not reported for its own task spool")
	}
}

func TestABackgroundedSpawnIsKnownByItsCallForTheSidechain(t *testing.T) {
	// Arrange. THE SAME AGENT'S SIDECHAIN TRANSCRIPT NAMES NO TASK: its only
	// identity is the spawning call its meta file states. A flag reachable only
	// by task id answered false here, so the sidechain's frames named the
	// session's main agent as top_level while the spool's named the subagent —
	// one agent, two planes, two answers no consumer could reconcile.
	index, _ := ownerIndexFor(t)
	index.observe(observation{taskID: "a15", activityID: "toolu_spawn", backgrounded: true})

	// Act.
	got := index.backgroundedFor(discover.Target{
		// A sidechain's discovery TaskID is its `agent-<id>` LOCATOR, which no
		// launch ever names — so the task lookup MUST miss and the call-id
		// index is what answers.
		Path: "/p/s/subagents/agent-a15.jsonl", AgentID: "toolu_spawn", SessionID: "s", TaskID: "a15locator",
	})

	// Assert.
	if !got {
		t.Fatal("a backgrounded spawn is not reported for the same agent's sidechain transcript")
	}
}

func TestAForegroundSpawnIsNeverReportedAsBackgrounded(t *testing.T) {
	// Arrange. A synchronous subagent's stream ends with the turn, so its work
	// belongs to the session's main agent and marking it backgrounded would move
	// every one of its frames into a top_level of its own.
	index, _ := ownerIndexFor(t)
	index.observe(observation{taskID: "a16", activityID: "toolu_sync", backgrounded: false})

	// Act.
	got := index.backgroundedFor(discover.Target{
		Path: "/p/s/subagents/agent-a16.jsonl", AgentID: "toolu_sync", SessionID: "s", TaskID: "a16locator",
	})

	// Assert.
	if got {
		t.Fatal("a foreground spawn is reported as backgrounded")
	}
}

// TestAStopWhoseSpawningCallIsUnknownIsHeldNotErrored pins the LEVEL. The spool
// lapsed with nothing naming its spawning call, so it is not read; the launch
// line is tens of megabytes back in a transcript the restarted reader is still
// catching up on. There is nothing to settle YET — a wait, not a failure.
func TestAStopWhoseSpawningCallIsUnknownIsHeldNotErrored(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	h.spoolFile(t, "b1unknown", "work with no launch in sight\n")
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.advance(UnownedSpoolWindow)
	h.sc.rescan()

	// Act.
	h.sc.TaskStopped("b1unknown")

	// Assert.
	h.requireNone(t, "cancel-terminal", "error")
}

// claimedWorkflowSpoolWithAStoppedRun arranges the remaining converter-gap case:
// a w* spool a spawning call CLAIMED, so it is tailed under the declared-residue
// handler rather than demoted, and a person then stops its run.
func claimedWorkflowSpoolWithAStoppedRun(t *testing.T, store *fakeStore, task, run, output string) *harness {
	t.Helper()
	h := newHarness(t, store)
	spool := h.spoolFile(t, task, output)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.sc.TaskSpawned(task, run, "", spool, false, "/workspace", "workspace-id", "session-1", noLaunch)
	h.sc.rescan()
	if got := h.sc.watchers[spool].target.Kind; got != tail.KindWorkflowSpool {
		t.Fatalf("kind = %s, want the claimed w* spool tailed as a declared-kind spool", got)
	}
	h.readAll()
	h.sc.TaskStopped(task)
	return h
}

func TestAStopMintsTheCancelledTerminalForAClaimedWorkflowSpool(t *testing.T) {
	// Arrange. Kicking workflow CONVERSION says nothing about whether a workflow
	// run can be stopped: the reader knows the run and its owner, so the unit is
	// open downstream and a stop must settle it.
	store := &fakeStore{}

	// Act.
	claimedWorkflowSpoolWithAStoppedRun(t, store, "w1stopped", "toolu_workflow_run", "workflow work\n")

	// Assert.
	cut := interruptedFor(store.writes, "toolu_workflow_run")
	if cut == nil {
		t.Fatal("no cancelled terminal was written for a stopped run whose spool is a claimed w* spool")
	}
	if cut.GetByUser() == nil {
		t.Fatalf("a stop is a person's decision and must state by_user: %v", cut.GetCause())
	}
}

func TestTheWorkflowSpoolsCancelledTerminalCarriesTheOutputItRead(t *testing.T) {
	// Arrange. A terminal owes the run's output, and this handler is the spool's
	// sole reader — so it must carry what it read rather than claiming nothing
	// was observed.
	store := &fakeStore{}

	// Act.
	claimedWorkflowSpoolWithAStoppedRun(t, store, "w1bytes", "toolu_workflow_bytes", "workflow work\n")

	// Assert.
	got := interruptedFor(store.writes, "toolu_workflow_bytes").GetOutput().GetText().GetStdout()
	if got != "workflow work\n" {
		t.Fatalf("cancelled stdout = %q, want the output the workflow spool held", got)
	}
}

func TestAStopForAClaimedWorkflowSpoolStatesNoConverterGap(t *testing.T) {
	// Arrange. The reader states a converter that could not be asked for a
	// terminal at error level. The declared-residue handler CAN be asked for one
	// now, so that record is a false alarm and must not be written.
	store := &fakeStore{}

	// Act.
	h := claimedWorkflowSpoolWithAStoppedRun(t, store, "w1nogap", "toolu_workflow_nogap", "workflow work\n")

	// Assert.
	h.requireNone(t, "cancel-terminal", "error")
}

// TestAShutdownWithdrawingTheTerminalWriteIsNotAStoreFailure closes the last
// storeWrite caller that had no interrupted() guard. Its two siblings in
// cycle.go return quietly when the shutdown withdraws a write — storeWrite has
// already stated the one INFO `shutdown` record — while this one accused the
// store of a failure it did not have.
func TestAShutdownWithdrawingTheTerminalWriteIsNotAStoreFailure(t *testing.T) {
	// Arrange: a stop ready to settle, against a store that never answers.
	store := &fakeStore{}
	h := newHarness(t, store)
	spool := h.spoolFile(t, "b1withdrawn", "work\n")
	h.sc.TaskSpawned("b1withdrawn", "toolu_withdrawn", "", spool, false, "/workspace", "workspace-id", "session-1", noLaunch)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.readAll()
	shutdown, cancel := context.WithCancel(context.Background())
	h.sc.shutdown = shutdown
	rpcClock := h.drivesRPCs(t)
	// Wedged only NOW: the setup's own reads must commit normally.
	entered := make(chan struct{})
	store.entered = entered
	store.writeWedged = true
	applied := make(chan struct{})

	// Act: the terminal write wedges, then the shutdown withdraws it.
	go func() {
		defer close(applied)
		h.sc.TaskStopped("b1withdrawn")
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the store was never asked to write, so nothing is wedged to withdraw")
	}
	cancel()
	rpcClock.AwaitArmed(shutdownSettle)
	rpcClock.Advance(shutdownSettle)
	select {
	case <-applied:
	case <-time.After(2 * time.Second):
		t.Fatal("the withdrawn write never returned")
	}

	// Assert.
	h.requireNone(t, "cancel-terminal", "error")
}

// renamedSpoolHarness claims and reads a spool at its launch-named path, then
// lays down a file for the same task at a new runtime-session path — the SAME
// file moved there when rename is true, a different one otherwise.
func renamedSpoolHarness(t *testing.T, rename bool) (*harness, string) {
	t.Helper()
	h := newHarness(t, &fakeStore{})
	spool := h.spoolFile(t, "b1moved", "before the move\n")
	h.sc.TaskSpawned("b1moved", "toolu_moved", "agent-1", spool, false, "/workspace", "workspace-id", "session-1", noLaunch)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.readAll()
	moved := filepath.Join(h.spool, "claude-501", "proj", "resumed-sess", "tasks", "b1moved.output")
	if err := os.MkdirAll(filepath.Dir(moved), 0o755); err != nil {
		t.Fatalf("creating %s: %v", filepath.Dir(moved), err)
	}
	if rename {
		if err := os.Rename(spool, moved); err != nil {
			t.Fatalf("renaming the spool: %v", err)
		}
	} else {
		h.write(t, moved, "a different file for the same task\n")
	}
	return h, normalized(moved)
}

func TestARenamedClaimedSpoolIsReadAtItsNewPath(t *testing.T) {
	// Arrange.
	h, moved := renamedSpoolHarness(t, true)

	// Act.
	h.sc.rescan()

	// Assert: the same file is the same run, so its reader follows it.
	if _, watched := h.sc.watchers[moved]; !watched {
		t.Fatalf("the renamed spool of a claimed run is not read at its new path: %s", h.logText())
	}
	h.requireOnce(t, "spool-rename", "info")
}

func TestADifferentFileAtANewPathIsNotTakenForARename(t *testing.T) {
	// Arrange.
	h, moved := renamedSpoolHarness(t, false)

	// Act.
	h.sc.rescan()

	// Assert: a name is never evidence, so another file stays refused.
	if _, watched := h.sc.watchers[moved]; watched {
		t.Fatal("a different file was read as the claimed run's renamed spool")
	}
	h.requireOnce(t, "resolve-spool-owner-path-mismatch", "error")
}

func TestAClaimAppliesAStopThatWasWaitingForIt(t *testing.T) {
	// Arrange: the run is stopped while nothing names its call, so its spool is
	// held and unread and the stop waits as one pending value for the task.
	store := &fakeStore{}
	h := newHarness(t, store)
	spool := h.spoolFile(t, "b1waiting", "everything this run ever said\n")
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.sc.TaskStopped("b1waiting")
	if cut := interruptedFor(store.writes, "toolu_waiting_run"); cut != nil {
		t.Fatal("a terminal was minted before anything named the run's spawning call")
	}

	// Act: the transcript catches up and states who spawned it; the claim reads
	// the spool and its first durable batch applies the waiting stop.
	h.sc.TaskSpawned("b1waiting", "toolu_waiting_run", "", spool, false, "/workspace", "workspace-id", "session-1", noLaunch)
	h.sc.rescan()
	h.readAll()

	// Assert.
	cut := interruptedFor(store.writes, "toolu_waiting_run")
	if cut == nil {
		t.Fatalf("the claim did not apply the stop that was waiting for it: %s", h.logText())
	}
	if cut.GetByUser() == nil {
		t.Fatalf("the applied stop must state by_user: %v", cut.GetCause())
	}
}

func TestAConcludedAgentRunIsNeverConcludedLost(t *testing.T) {
	tests := []struct {
		name          string
		concludeFirst bool
	}{
		{name: "concluded while its spool is read", concludeFirst: false},
		{name: "concluded before its spool is claimed", concludeFirst: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, &fakeStore{})
			spool := h.spoolFile(t, "a1notified", "work\n")
			if tt.concludeFirst {
				h.sc.TaskConcluded("a1notified")
			}
			h.sc.TaskSpawned("a1notified", "toolu_notified", "agent-1", spool, true, "/workspace", "workspace-id", "session-1", noLaunch)
			if err := h.sc.beginCycle(); err != nil {
				t.Fatalf("beginCycle: %v", err)
			}
			h.readAll()
			if !tt.concludeFirst {
				h.sc.TaskConcluded("a1notified")
			}

			// Act: the run passes the silence window.
			h.advance(24 * time.Hour)
			h.sc.sweep()

			// Assert.
			h.requireNone(t, "lost-policy", "warn")
			for _, operation := range []string{"lost-terminal", "lost-terminal-refused", "lost-terminal-unwatched", "lost-terminal-residue", "lost-terminal-unsupported"} {
				h.requireNone(t, operation, "")
			}
		})
	}
}

func TestASilentUnconcludedAgentRunIsStillConcludedLost(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	spool := h.spoolFile(t, "a1silent", "work\n")
	h.sc.TaskSpawned("a1silent", "toolu_silent", "agent-1", spool, true, "/workspace", "workspace-id", "session-1", noLaunch)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.readAll()

	// Act.
	h.advance(24 * time.Hour)
	h.sc.sweep()

	// Assert.
	h.requireOnce(t, "lost-terminal", "")
}

func TestAConclusionWithNoTaskIsRefusedLoudly(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})

	// Act.
	h.sc.TaskConcluded("")

	// Assert.
	h.requireOnce(t, "task-concluded", "error")
}

// terminalsFor answers every terminal frame written for RUN, in write order.
// A run gets exactly one terminal, so a subject counts them.
func terminalsFor(batches []*storev1.EntryBatch, run string) []*conversationv1.AgentBashSuccess {
	var out []*conversationv1.AgentBashSuccess
	for _, batch := range batches {
		for _, e := range batch.GetEntries() {
			bash := e.GetAgentUpdate().GetBash()
			if bash.GetRun().GetValue() != run {
				continue
			}
			if success := bash.GetFrame().GetSuccess(); success != nil {
				out = append(out, success)
			}
		}
	}
	return out
}

// watchedShellRun claims and reads a shell spool holding CONTENT for TASK/RUN,
// and answers the harness and the spool's path.
func watchedShellRun(t *testing.T, store *fakeStore, task, run, content string) (*harness, string) {
	t.Helper()
	h := newHarness(t, store)
	spool := h.spoolFile(t, task, content)
	h.sc.TaskSpawned(task, run, "", spool, false, "/workspace", "workspace-id", "session-1", noLaunch)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.readAll()
	return h, spool
}

func TestANotifiedRunWithNoTerminatorEndsOnItsNotificationAtTheSpoolsEnd(t *testing.T) {
	// Arrange. A spool the vendor's wrapper wrote no terminator into.
	store := &fakeStore{}
	h, _ := watchedShellRun(t, store, "b1notified", "toolu_notified_run", "line-1\nline-2\n")

	// Act.
	h.sc.ShellConcluded("b1notified", "completed", 1700)
	h.readAll()

	// Assert.
	got := terminalsFor(store.writes, "toolu_notified_run")
	if len(got) != 1 {
		t.Fatalf("terminals = %d, want exactly one: %s", len(got), h.logText())
	}
	completed := got[0].GetCompleted()
	if completed == nil || completed.GetTermination() != nil {
		t.Fatalf("terminal = %v, want completed with no exit status", got[0])
	}
	if stdout := completed.GetOutput().GetText().GetStdout(); stdout != "line-1\nline-2\n" {
		t.Fatalf("stdout = %q, want the output the spool held", stdout)
	}
	if _, pending := h.sc.notified["b1notified"]; pending {
		t.Fatal("the notice is still pending after its terminal was committed")
	}
}

func TestATerminatorWrittenBeforeTheNotificationWinsOverIt(t *testing.T) {
	// Arrange. The vendor wrote the rest of the spool, terminator included,
	// after the reader's last read and before it notified: the drain at the
	// notification must find the terminator.
	store := &fakeStore{}
	h, spool := watchedShellRun(t, store, "b1exitfirst", "toolu_exitfirst_run", "line-1\n")
	h.write(t, spool, "line-1\nline-2\nEXIT=0\n")

	// Act.
	h.sc.ShellConcluded("b1exitfirst", "completed", 1700)
	h.readAll()

	// Assert.
	got := terminalsFor(store.writes, "toolu_exitfirst_run")
	if len(got) != 1 {
		t.Fatalf("terminals = %d, want exactly one: %s", len(got), h.logText())
	}
	if exited := got[0].GetCompleted().GetTermination().GetExited(); exited == nil || exited.GetCode() != 0 {
		t.Fatalf("terminal = %v, want the spool's own exit 0", got[0])
	}
	h.requireNone(t, "notified-terminal", "error")
}

func TestANotificationAfterTheTerminatorAddsNoSecondTerminal(t *testing.T) {
	// Arrange. The spool's terminator already ended the run.
	store := &fakeStore{}
	h, _ := watchedShellRun(t, store, "b1ended", "toolu_ended_run", "done\nEXIT=3\n")

	// Act.
	h.sc.ShellConcluded("b1ended", "failed", 1700)
	h.readAll()

	// Assert.
	got := terminalsFor(store.writes, "toolu_ended_run")
	if len(got) != 1 || got[0].GetCompleted().GetTermination().GetExited().GetCode() != 3 {
		t.Fatalf("terminals = %v, want only the spool's own exit 3", got)
	}
	if _, pending := h.sc.notified["b1ended"]; pending {
		t.Fatal("the notice for an already-ended run is still pending")
	}
}

// missingSpool is where a launch may name TASK's spool though the vendor never wrote
// it.
func (h *harness) missingSpool(task string) string {
	return filepath.Join(h.spool, "claude-501", "proj", "runtime-sess", "tasks", task+".output")
}

// notifiedShellTurn is a turn that launched a background shell and in which its
// notification arrived. The launch names the spool OUTPUT, unless it is empty: a
// real shell's launch names none.
func notifiedShellTurn(task, run, status, output string) []string {
	named := ""
	if output != "" {
		named = `,"outputFile":"` + output + `"`
	}
	return []string{promptLine,
		`{"type":"assistant","uuid":"a-sh","message":{"id":"m-sh","role":"assistant","content":[{"type":"tool_use","id":"` + run + `","name":"Bash","input":{"command":"make","run_in_background":true}}]}}`,
		`{"type":"user","uuid":"u-sh","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + run + `","content":"started"}]},"toolUseResult":{"stdout":"","backgroundTaskId":"` + task + `"` + named + `}}`,
		`{"type":"attachment","uuid":"n-sh","timestamp":"2026-07-21T15:36:10.000Z","attachment":{"type":"queued_command","prompt":"<task-notification><task-id>` + task + `</task-id><tool-use-id>` + run + `</tool-use-id><status>` + status + `</status></task-notification>"}}`,
	}
}

// TestANotificationReadAgainOnceItsSpoolIsGoneAddsNoSecondTerminal asserts the
// record decides it, so that whatever has the turn read again, this process or
// the next, the terminal read off the spool stands.
func TestANotificationReadAgainOnceItsSpoolIsGoneAddsNoSecondTerminal(t *testing.T) {
	restart := func(t *testing.T, h *harness) {
		h.restart(t)
		h.attribute(t, "proj", "sess-1")
		if err := h.sc.beginCycle(); err != nil {
			t.Fatalf("beginCycle: %v", err)
		}
	}
	outage := func(t *testing.T, h *harness) { h.outage(t) }
	tests := []struct {
		name  string
		named bool
		again func(t *testing.T, h *harness)
	}{
		{name: "by a restart", again: restart},
		{name: "by a restart, its launch naming the spool", named: true, again: restart},
		{name: "by a store outage", again: outage},
		{name: "by a store outage, its launch naming the spool", named: true, again: outage},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a transcript whose turn launched a shell, whose spool ended
			// it, and whose notification arrived in the same turn.
			store := &fakeStore{}
			h := newHarness(t, store)
			spool := h.spoolFile(t, "b1again", "done\nEXIT=3\n")
			output := ""
			if tc.named {
				output = spool
			}
			h.transcript(t, "sess-1", notifiedShellTurn("b1again", "toolu_again", "failed", output)...)
			h.begin(t)
			before := terminalsFor(store.writes, "toolu_again")
			if len(before) != 1 || before[0].GetCompleted().GetTermination().GetExited().GetCode() != 3 {
				t.Fatalf("precondition: terminals = %v, want the spool's own exit 3: %s", before, h.logText())
			}
			if err := os.Remove(spool); err != nil {
				t.Fatalf("removing the spool: %v", err)
			}

			// Act.
			tc.again(t, h)
			h.logs.Reset()
			h.readAll()
			h.sc.rescan()

			// Assert.
			h.requireOnce(t, "shell-concluded", "info")
			if got := terminalsFor(store.writes, "toolu_again"); len(got) != 1 {
				t.Fatalf("terminals = %v, want only the spool's own exit 3", got)
			}
			if _, pending := h.sc.notified["b1again"]; pending {
				t.Error("the notification is still pending for a run the record holds as ended")
			}
		})
	}
}

// TestAnOwedNotificationIsAppliedByTheNextSweep asserts that a notification whose
// terminal could not be written ends its run without being read again: once the
// watch is replaced, the transcript is read from its turn in progress, which need
// not hold the shell's launch.
func TestAnOwedNotificationIsAppliedByTheNextSweep(t *testing.T) {
	const task, run = "b1owed", "toolu_owed"
	unspooled := func(t *testing.T, store *fakeStore) *harness {
		h := newHarness(t, store)
		if err := h.sc.beginCycle(); err != nil {
			t.Fatalf("beginCycle: %v", err)
		}
		h.sc.TaskSpawned(task, run, "", h.missingSpool(task), false, "/workspace", "workspace-id", "session-1", noLaunch)
		return h
	}
	tests := []struct {
		name string
		// fails has the notification arrive and its terminal fail.
		fails func(t *testing.T, store *fakeStore) *harness
	}{
		{name: "the store could not say whether the run ended", fails: func(t *testing.T, store *fakeStore) *harness {
			h := unspooled(t, store)
			store.settlementsFail = "disk I/O error"
			h.sc.ShellConcluded(task, "completed", 1700)
			return h
		}},
		{name: "the store refused the terminal", fails: func(t *testing.T, store *fakeStore) *harness {
			h := unspooled(t, store)
			store.writeFail = "disk full"
			h.sc.ShellConcluded(task, "completed", 1700)
			return h
		}},
		{name: "the store could not say, once the spool had vanished", fails: func(t *testing.T, store *fakeStore) *harness {
			h, spool := watchedShellRun(t, store, task, run, "partial work\n")
			h.write(t, spool, "partial work\nand the rest\n")
			h.sc.ShellConcluded(task, "completed", 1700)
			if err := os.Remove(spool); err != nil {
				t.Fatalf("removing the spool: %v", err)
			}
			h.readAll()
			store.settlementsFail = "disk I/O error"
			h.readAll()
			return h
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			store := &fakeStore{}
			h := tc.fails(t, store)
			if _, pending := h.sc.notified[task]; !pending || h.sc.cursors != nil {
				t.Fatalf("precondition: want the notification pending and production suspended: %s", h.logText())
			}
			store.settlementsFail, store.writeFail = "", ""
			if err := h.sc.beginCycle(); err != nil {
				t.Fatalf("beginCycle: %v", err)
			}

			// Act.
			h.sc.sweep()

			// Assert.
			if got := terminalsFor(store.accepted(), run); len(got) != 1 || got[0].GetCompleted() == nil {
				t.Fatalf("terminals = %v, want the notification's: %s", got, h.logText())
			}
			if _, pending := h.sc.notified[task]; pending {
				t.Error("the notification is still pending though its terminal is durable")
			}
		})
	}
}

func TestASweepWhoseOwedNotificationSuspendsProductionConcludesNothing(t *testing.T) {
	// Arrange: a notification still owed its terminal, and a silent run.
	store := &fakeStore{}
	h, _ := watchedShellRun(t, store, "b1silent", "toolu_silent", "partial work\n")
	h.sc.notified["b1owed"] = statedEnd{status: "completed", atMs: 1700}
	h.sc.owners.observe(observation{taskID: "b1owed", activityID: "toolu_owed"})
	h.advance(24 * time.Hour)
	store.settlementsFail = "disk I/O error"
	asked := len(store.settlementsAsked)

	// Act.
	h.sc.sweep()

	// Assert.
	if got := len(store.settlementsAsked) - asked; got != 1 {
		t.Errorf("the store was asked %d question(s), want none after it could not answer the first", got)
	}
	if got := store.settlementsAsked[len(store.settlementsAsked)-1]; !slices.Equal(got, []string{"toolu_owed"}) {
		t.Errorf("the store was last asked about %v, want the owed run alone", got)
	}
	if h.sc.cursors != nil {
		t.Error("production goes on with a store that could not answer")
	}
}

// TestASecondNotificationOfABatchWaitsForItsSpool asserts that a notification
// read after the store failed within the same batch is not taken for one of a run
// without a spool, though every watch is gone by then.
func TestASecondNotificationOfABatchWaitsForItsSpool(t *testing.T) {
	// Arrange: a run without a spool, and one whose spool is being read.
	store := &fakeStore{}
	h := newHarness(t, store)
	spool := h.spoolFile(t, "b1second", "partial work\n")
	h.sc.TaskSpawned("b1first", "toolu_first", "", h.missingSpool("b1first"), false, "/workspace", "workspace-id", "session-1", noLaunch)
	h.sc.TaskSpawned("b1second", "toolu_second", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.readAll()
	if h.sc.watchers[spool] == nil {
		t.Fatalf("precondition: the second run's spool is not watched: %s", h.logText())
	}
	store.settlementsFail = "disk I/O error"
	asked := len(store.settlementsAsked)

	// Act.
	h.sc.ShellConcluded("b1first", "completed", 1700)
	h.sc.ShellConcluded("b1second", "completed", 1700)

	// Assert: nothing is decided for the second while production is suspended,
	// and it ends with its output in the next cycle.
	if got := len(store.settlementsAsked) - asked; got != 1 {
		t.Errorf("the store was asked %d question(s), want the first run's alone", got)
	}
	store.settlementsFail = ""
	h.write(t, spool, "partial work\nand the rest\n")
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.readAll()
	got := terminalsFor(store.writes, "toolu_second")
	if len(got) != 1 || got[0].GetCompleted().GetOutput().GetText().GetStdout() != "partial work\nand the rest\n" {
		t.Errorf("terminals = %v, want one carrying the spool's output", got)
	}
}

func TestANotifiedRunWhoseSpoolVanishesEndsWithTheOutputRead(t *testing.T) {
	// Arrange: the spool goes before it is read to its end for the notification.
	store := &fakeStore{}
	h, spool := watchedShellRun(t, store, "b1gone", "toolu_gone", "partial work\n")
	h.write(t, spool, "partial work\nand the rest\n")
	h.sc.ShellConcluded("b1gone", "completed", 1700)

	// Act.
	h.removeSpool(t, spool)

	// Assert.
	got := terminalsFor(store.writes, "toolu_gone")
	if len(got) != 1 || got[0].GetCompleted().GetOutput().GetText().GetStdout() != "partial work\n" {
		t.Fatalf("terminals = %v, want the notification's, carrying what was read: %s", got, h.logText())
	}
	if _, pending := h.sc.notified["b1gone"]; pending {
		t.Error("the notification is still pending though its terminal is durable")
	}
}

func TestANotifiedRunWaitsForASpoolThatIsHeldForItsClaim(t *testing.T) {
	// Arrange: a held spool, notified before the store's claim names its run.
	h, _ := claimsHarness(t, &fakeStore{claims: []*storev1.ShellRunClaimed{shellClaim("sess-1")}})
	h.sc.ShellConcluded("b1", "completed", 1700)

	// Act: the claim names the run, and the spool is read.
	h.sc.rescan()
	h.readAll()

	// Assert.
	got := terminalsFor(h.store.writes, "call-1")
	if len(got) != 1 || got[0].GetCompleted().GetOutput().GetText().GetStdout() != "hello\n" {
		t.Fatalf("terminals = %v, want one carrying the held spool's output: %s", got, h.logText())
	}
}

func TestANotifiedRunWaitsForADormantSpoolWhileItExists(t *testing.T) {
	// Arrange: the run's spool waits for its workspace, and nothing reads it.
	store := &fakeStore{}
	h := newHarness(t, store)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.sc.TaskSpawned("b1dormant", "toolu_dormant", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)
	spool := h.spoolFile(t, "b1dormant", "partial work\n")
	h.sc.dormant[spool] = spoolTarget(spool, "b1dormant")

	// Act.
	h.sc.ShellConcluded("b1dormant", "completed", 1700)
	h.sc.sweep()
	waiting := terminalsFor(store.writes, "toolu_dormant")
	if err := os.Remove(spool); err != nil {
		t.Fatalf("removing the spool: %v", err)
	}
	h.sc.sweep()

	// Assert.
	if len(waiting) != 0 {
		t.Errorf("terminals = %v while the spool exists unread, want none", waiting)
	}
	if got := terminalsFor(store.writes, "toolu_dormant"); len(got) != 1 {
		t.Errorf("terminals = %d once the spool is gone, want the notification's", len(got))
	}
}

func TestASpoolThatCannotBeLookedForIsWarnedOfOnce(t *testing.T) {
	// Arrange: the launch names a spool in a directory that may not be searched.
	store := &fakeStore{}
	h := newHarness(t, store)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	unreachable := filepath.Join(h.base, "closed", "b1unseen.output")
	h.write(t, unreachable, "x\n")
	h.unlistable(t, filepath.Dir(unreachable))
	h.sc.TaskSpawned("b1unseen", "toolu_unseen", "", unreachable, false, "/workspace", "workspace-id", "session-1", noLaunch)

	// Act.
	h.sc.ShellConcluded("b1unseen", "completed", 1700)
	h.sc.sweep()

	// Assert.
	rec := h.requireOnce(t, "notified-terminal", "warn")
	if got := ctxString(t, rec, "task_id"); got != "b1unseen" {
		t.Errorf("task_id = %q, want the held run", got)
	}
	if _, pending := h.sc.notified["b1unseen"]; !pending {
		t.Error("the notification was forgotten")
	}
	if got := terminalsFor(store.writes, "toolu_unseen"); len(got) != 0 {
		t.Errorf("terminals = %v though the spool may exist, want none", got)
	}
}

// TestAStopThatSuspendsProductionLeavesTheNotificationPending asserts that a
// notification is not applied through a watch the stop before it had dropped.
func TestAStopThatSuspendsProductionLeavesTheNotificationPending(t *testing.T) {
	// Arrange: a run both stopped and notified before its spool is read, and a
	// store that takes the spool's batch and then fails.
	store := &fakeStore{}
	h := newHarness(t, store)
	spool := h.spoolFile(t, "b1both", "partial work\n")
	h.sc.TaskSpawned("b1both", "toolu_both", "", spool, false, "/workspace", "workspace-id", "session-1", noLaunch)
	h.sc.TaskStopped("b1both")
	h.sc.ShellConcluded("b1both", "completed", 1700)
	store.onWrite = func() {
		if store.writeCalls == 2 {
			store.writeFail = "disk full"
		}
	}

	// Act.
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.readAll()

	// Assert.
	h.requireOnce(t, "cancel-terminal", "error")
	if h.sc.cursors != nil {
		t.Error("production goes on with a store that refused a write")
	}
	if _, pending := h.sc.notified["b1both"]; !pending {
		t.Error("the notification was forgotten")
	}
	if got := terminalsFor(store.accepted(), "toolu_both"); len(got) != 0 {
		t.Errorf("terminals = %v, want none yet", got)
	}
}

// withdrawnByShutdown runs READ until it calls the store, which the caller has
// wedged, and has a shutdown withdraw that call.
func withdrawnByShutdown(t *testing.T, h *harness, store *fakeStore, read func()) {
	t.Helper()
	shutdown, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.sc.shutdown = shutdown
	rpcClock := h.drivesRPCs(t)
	entered, over := make(chan struct{}), make(chan struct{})
	store.entered = entered
	go func() {
		defer close(over)
		read()
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the store was never called, so nothing is wedged to withdraw")
	}
	cancel()
	rpcClock.AwaitArmed(shutdownSettle)
	rpcClock.Advance(shutdownSettle)
	select {
	case <-over:
	case <-time.After(2 * time.Second):
		t.Fatal("the withdrawn call never returned")
	}
}

// TestAShutdownThatWithdrawsANotificationLeavesItsBatchUnread asserts that the
// batch whose conversion reported the notification is not written past it, so the
// next boot reads the notification again.
func TestAShutdownThatWithdrawsANotificationLeavesItsBatchUnread(t *testing.T) {
	tests := []struct {
		name   string
		wedge  func(store *fakeStore, wedged bool)
		writes int
	}{
		{name: "while the store is asked whether the run ended", wedge: func(store *fakeStore, wedged bool) { store.settlementsWedged = wedged }},
		{name: "while the terminal is written", wedge: func(store *fakeStore, wedged bool) { store.writeWedged = wedged }, writes: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a store that stops answering as the turn is read.
			store := &fakeStore{}
			h := newHarness(t, store)
			h.transcript(t, "sess-1", notifiedShellTurn("b1cut", "toolu_cut", "completed", h.missingSpool("b1cut"))...)
			if err := h.sc.beginCycle(); err != nil {
				t.Fatalf("beginCycle: %v", err)
			}
			if store.writeCalls != 0 {
				t.Fatalf("precondition: %d batch(es) were written before the turn was read", store.writeCalls)
			}
			tc.wedge(store, true)

			// Act.
			withdrawnByShutdown(t, h, store, h.readAll)

			// Assert.
			if store.writeCalls != tc.writes {
				t.Errorf("%d batch(es) were sent, want %d: the transcript's must wait for the next boot", store.writeCalls, tc.writes)
			}
			h.requireNone(t, "notified-terminal", "error")
			tc.wedge(store, false)
			h.restart(t)
			h.attribute(t, "proj", "sess-1")
			if err := h.sc.beginCycle(); err != nil {
				t.Fatalf("beginCycle: %v", err)
			}
			h.readAll()
			if got := terminalsFor(store.accepted(), "toolu_cut"); len(got) != 1 {
				t.Errorf("terminals after the next boot = %d, want the notification's", len(got))
			}
		})
	}
}

// lostShellRun is a shell that went quiet, was concluded LOST by its silence,
// and is still watched.
func lostShellRun(t *testing.T, store *fakeStore, task, run string) (*harness, string) {
	t.Helper()
	h, spool := watchedShellRun(t, store, task, run, "partial work\n")
	h.advance(24 * time.Hour)
	h.sc.sweep()
	if got := lostTerminalsFor(store.writes, run); got != 1 {
		t.Fatalf("precondition: the run has %d LOST terminal(s), want one: %s", got, h.logText())
	}
	return h, spool
}

// restartKnowing is the next process, once it has read the launch again.
func (h *harness) restartKnowing(t *testing.T, task, run, spool string) {
	t.Helper()
	h.restart(t)
	h.sc.TaskSpawned(task, run, "", spool, false, "/workspace", "workspace-id", "session-1", noLaunch)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.readAll()
}

// removeSpool removes a watched run's spool, and looks twice for it: the reader
// lets a file go at the second look that does not find it.
func (h *harness) removeSpool(t *testing.T, spool string) {
	t.Helper()
	if err := os.Remove(spool); err != nil {
		t.Fatalf("removing the spool: %v", err)
	}
	h.readAll()
	h.readAll()
	if _, watched := h.sc.watchers[spool]; watched {
		t.Fatalf("precondition: the removed spool is still watched: %s", h.logText())
	}
}

func TestANotificationReplacesALostTerminal(t *testing.T) {
	const task, run = "b1waslost", "toolu_waslost"
	tests := []struct {
		name  string
		until func(t *testing.T, h *harness, spool string)
		// output is what the terminal says the run printed, empty for a terminal
		// that must say it was not observed.
		output string
	}{
		{name: "its spool still watched", until: func(*testing.T, *harness, string) {}, output: "partial work\n"},
		{name: "its spool still watched, by the next process", until: func(t *testing.T, h *harness, spool string) {
			h.restartKnowing(t, task, run, spool)
		}, output: "partial work\n"},
		{name: "its spool gone", until: func(t *testing.T, h *harness, spool string) {
			h.removeSpool(t, spool)
		}},
		{name: "its spool gone, to the next process", until: func(t *testing.T, h *harness, spool string) {
			h.removeSpool(t, spool)
			h.restartKnowing(t, task, run, spool)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			store := &fakeStore{}
			h, spool := lostShellRun(t, store, task, run)
			tc.until(t, h, spool)
			h.logs.Reset()

			// Act.
			h.sc.ShellConcluded(task, "completed", 1700)
			h.readAll()

			// Assert.
			got := terminalsFor(store.writes, run)
			if len(got) != 2 || got[1].GetCompleted() == nil {
				t.Fatalf("terminals = %v, want the LOST one and then the notification's: %s", got, h.logText())
			}
			output := got[1].GetCompleted().GetOutput()
			if output.GetText().GetStdout() != tc.output || (output.GetNotObserved() != nil) != (tc.output == "") {
				t.Errorf("output = %v, want %q (empty: not observed)", output, tc.output)
			}
			if _, pending := h.sc.notified[task]; pending {
				t.Error("the notification is still pending though its terminal is durable")
			}
			h.requireNone(t, "notified-terminal", "warn")

			// THE RUN NOW ENDED ON EVIDENCE, so the same notification read again
			// adds nothing.
			h.sc.ShellConcluded(task, "completed", 1700)
			h.readAll()
			if again := terminalsFor(store.writes, run); len(again) != 2 {
				t.Errorf("terminals after the notification was read again = %d, want the same 2", len(again))
			}
		})
	}
}

// TestANotificationIsWrittenOverAnEndingTheRecordDoesNotQualify asserts that a
// store that does not say what an ending rests on is never read as saying that
// it rests on evidence.
func TestANotificationIsWrittenOverAnEndingTheRecordDoesNotQualify(t *testing.T) {
	const task, run = "b1unsaidend", "toolu_unsaidend"
	tests := []struct {
		name  string
		ended func(t *testing.T, store *fakeStore) *harness
	}{
		{name: "a run that was concluded LOST", ended: func(t *testing.T, store *fakeStore) *harness {
			h, _ := lostShellRun(t, store, task, run)
			return h
		}},
		{name: "a run its spool ended", ended: func(t *testing.T, store *fakeStore) *harness {
			h, _ := watchedShellRun(t, store, task, run, "done\nEXIT=3\n")
			return h
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			store := &fakeStore{endingUnstated: true}
			h := tc.ended(t, store)

			// Act.
			h.sc.ShellConcluded(task, "completed", 1700)
			h.readAll()

			// Assert.
			if got := terminalsFor(store.writes, run); len(got) != 2 || got[1].GetCompleted() == nil {
				t.Fatalf("terminals = %v, want the notification's written last: %s", got, h.logText())
			}
			rec := h.requireOnce(t, "notified-terminal", "warn")
			if got := ctxString(t, rec, "activity_id"); got != run {
				t.Errorf("activity_id = %q, want %q", got, run)
			}
			if _, pending := h.sc.notified[task]; pending {
				t.Error("the notification is still pending though its terminal is durable")
			}
		})
	}
}

func TestANotifiedRunTheStoreCannotAnswerForStaysPending(t *testing.T) {
	// Arrange: a run with no spool, and a store that cannot say whether it ended.
	store := &fakeStore{}
	h := newHarness(t, store)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.sc.TaskSpawned("b1unsaid", "toolu_unsaid_run", "", h.missingSpool("b1unsaid"), false, "/workspace", "workspace-id", "session-1", noLaunch)
	store.settlementsFail = "disk I/O error"

	// Act.
	h.sc.ShellConcluded("b1unsaid", "completed", 1700)

	// Assert.
	rec := h.requireOnce(t, "notified-terminal", "error")
	if got := ctxString(t, rec, "task_id"); got != "b1unsaid" {
		t.Errorf("task_id = %q, want the run left without a terminal", got)
	}
	if !strings.Contains(rec.Message, "disk I/O error") {
		t.Errorf("the record says %q, want the store's own cause", rec.Message)
	}
	if got := terminalsFor(store.writes, "toolu_unsaid_run"); len(got) != 0 {
		t.Errorf("a terminal was written without the store's answer: %v", got)
	}
	if _, pending := h.sc.notified["b1unsaid"]; !pending {
		t.Error("the notification was forgotten")
	}
	if h.sc.cursors != nil {
		t.Error("production goes on with a store that could not answer")
	}
}

func TestANotifiedRunWhoseSpoolIsUnclaimedEndsAtThatSpoolsEnd(t *testing.T) {
	// Arrange. The spool exists but no rescan has claimed it yet.
	store := &fakeStore{}
	h := newHarness(t, store)
	spool := h.spoolFile(t, "b1unclaimed", "only line\n")
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.sc.TaskSpawned("b1unclaimed", "toolu_unclaimed_run", "", spool, false, "/workspace", "workspace-id", "session-1", noLaunch)

	// Act.
	h.sc.ShellConcluded("b1unclaimed", "completed", 1700)
	if got := terminalsFor(store.writes, "toolu_unclaimed_run"); len(got) != 0 {
		t.Fatalf("a terminal was written before the existing spool was read: %v", got)
	}
	h.sc.rescan()
	h.readAll()

	// Assert.
	got := terminalsFor(store.writes, "toolu_unclaimed_run")
	if len(got) != 1 || got[0].GetCompleted().GetOutput().GetText().GetStdout() != "only line\n" {
		t.Fatalf("terminals = %v, want one carrying the spool's output", got)
	}
}

func TestANotifiedRunWithNoSpoolEndsOnItsNotificationAtOnce(t *testing.T) {
	// Arrange. The vendor named a spool it never wrote: nothing will ever be
	// read, so the notification is the run's whole account.
	store := &fakeStore{}
	h := newHarness(t, store)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.sc.TaskSpawned("b1nospool", "toolu_nospool_run", "", h.missingSpool("b1nospool"), false, "/workspace", "workspace-id", "session-1", noLaunch)

	// Act.
	h.sc.ShellConcluded("b1nospool", "completed", 1700)

	// Assert.
	got := terminalsFor(store.writes, "toolu_nospool_run")
	if len(got) != 1 || got[0].GetCompleted().GetOutput().GetNotObserved() == nil {
		t.Fatalf("terminals = %v, want one stating its output not_observed", got)
	}
}

func TestANotificationBeforeItsLaunchIsHeldUntilTheLaunch(t *testing.T) {
	// Arrange.
	store := &fakeStore{}
	h := newHarness(t, store)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.sc.ShellConcluded("b1early", "completed", 1700)
	if len(store.writes) != 0 {
		t.Fatal("a terminal was written for a run whose spawning call is unknown")
	}

	// Act.
	h.sc.TaskSpawned("b1early", "toolu_early_run", "", h.missingSpool("b1early"), false, "/workspace", "workspace-id", "session-1", noLaunch)

	// Assert.
	if got := terminalsFor(store.writes, "toolu_early_run"); len(got) != 1 {
		t.Fatalf("terminals = %d, want the held notification applied at the launch", len(got))
	}
}

func TestAStopAfterTheRunEndedAddsNoCancelledTerminal(t *testing.T) {
	// Arrange. The spool's terminator already ended the run.
	store := &fakeStore{}
	h, _ := watchedShellRun(t, store, "b1stoplate", "toolu_stoplate_run", "done\nEXIT=0\n")

	// Act.
	h.sc.TaskStopped("b1stoplate")

	// Assert.
	if cut := interruptedFor(store.writes, "toolu_stoplate_run"); cut != nil {
		t.Fatalf("a cancelled terminal overwrote the run's own exit: %v", cut)
	}
	if _, pending := h.sc.stopped["b1stoplate"]; pending {
		t.Fatal("the stop for an already-ended run is still pending")
	}
}

func TestAShellConclusionWithNoTaskIsRefusedLoudly(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})

	// Act.
	h.sc.ShellConcluded("", "completed", 1700)

	// Assert.
	h.requireOnce(t, "shell-concluded", "error")
	if len(h.sc.notified) != 0 {
		t.Fatalf("notified = %v, want nothing recorded for an unnamed run", h.sc.notified)
	}
}

func TestANotifiedTerminalTheStoreRefusedStaysPending(t *testing.T) {
	// Arrange.
	store := &fakeStore{}
	h := newHarness(t, store)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.sc.TaskSpawned("b1refused", "toolu_refused_run", "", h.missingSpool("b1refused"), false, "/workspace", "workspace-id", "session-1", noLaunch)
	store.writeFail = "disk full"

	// Act.
	h.sc.ShellConcluded("b1refused", "completed", 1700)

	// Assert.
	rec := h.requireOnce(t, "notified-terminal", "error")
	if got := ctxString(t, rec, "task_id"); got != "b1refused" {
		t.Fatalf("task_id = %q, want the refused run", got)
	}
	if _, pending := h.sc.notified["b1refused"]; !pending {
		t.Fatal("a notice whose terminal never committed was forgotten")
	}
}

// TestATerminalTheStoreCanNeverAcceptIsMintedOnce asserts that a terminal
// refused as an invalid_request is stated once as this reader's defect, and
// neither the sweep nor the spool's next end sends it again.
func TestATerminalTheStoreCanNeverAcceptIsMintedOnce(t *testing.T) {
	const task, run, field = "b1invalid", "toolu_invalid_run", "batch.entries[0].upsert_key"
	tests := []struct {
		name    string
		launch  func(t *testing.T, store *fakeStore) *harness
		reapply func(h *harness)
	}{
		{name: "a run without a spool, at each sweep", launch: func(t *testing.T, store *fakeStore) *harness {
			h := newHarness(t, store)
			if err := h.sc.beginCycle(); err != nil {
				t.Fatalf("beginCycle: %v", err)
			}
			h.sc.TaskSpawned(task, run, "", h.missingSpool(task), false, "/workspace", "workspace-id", "session-1", noLaunch)
			return h
		}, reapply: func(h *harness) { h.sc.sweep() }},
		{name: "a run whose spool is read, at its end", launch: func(t *testing.T, store *fakeStore) *harness {
			h, _ := watchedShellRun(t, store, task, run, "partial work\n")
			return h
		}, reapply: func(h *harness) { h.readAll() }},
	}
	facts := map[string]func(h *harness){
		"notified": func(h *harness) { h.sc.ShellConcluded(task, "completed", 1700) },
		"stopped":  func(h *harness) { h.sc.TaskStopped(task) },
	}
	for fact, state := range facts {
		for _, tc := range tests {
			t.Run(fact+": "+tc.name, func(t *testing.T) {
				// Arrange.
				store := &fakeStore{}
				h := tc.launch(t, store)
				store.writeFail, store.writeInvalidField = "entry 0 carries no upsert_key", field

				// Act.
				state(h)
				h.readAll()
				tc.reapply(h)
				tc.reapply(h)

				// Assert.
				if got := terminalsFor(store.writes, run); len(got) != 1 {
					t.Errorf("the refused terminal was sent %d time(s), want once: %s", len(got), h.logText())
				}
				rec := h.requireOnce(t, "producer-defect", "error")
				if got := ctxString(t, rec, "field"); got != field {
					t.Errorf("field = %q, want the one the store named", got)
				}
				if ids, ok := rec.Context["write_ids"].([]any); !ok || len(ids) != 1 {
					t.Errorf("write_ids = %v, want the refused terminal's", rec.Context["write_ids"])
				}
				if h.sc.cursors == nil {
					t.Error("production was suspended over a defect of this reader's own")
				}
			})
		}
	}
}

// TestANotificationWhoseSpoolsPastCannotBeReadIsHeld asserts that a process that
// joined a spool past its start does not call the run's output unobserved while
// the spool may still be read, and says so once.
func TestANotificationWhoseSpoolsPastCannotBeReadIsHeld(t *testing.T) {
	const task, run = "b1unread", "toolu_unread"
	// Arrange.
	if os.Geteuid() == 0 {
		t.Skip("root reads a file closed to everyone")
	}
	store := &fakeStore{}
	h, spool := lostShellRun(t, store, task, run)
	h.restartKnowing(t, task, run, spool)
	if err := os.Chmod(spool, 0); err != nil {
		t.Fatalf("closing the spool: %v", err)
	}
	h.logs.Reset()

	// Act.
	h.sc.ShellConcluded(task, "completed", 1700)
	h.readAll()
	h.readAll()

	// Assert.
	h.requireOnce(t, "notified-terminal", "error")
	if got := terminalsFor(store.writes, run); len(got) != 1 {
		t.Fatalf("terminals = %v, want the LOST one alone while the spool cannot be read", got)
	}
	if got := h.opsAt(t, "notified-terminal", "info"); len(got) != 0 {
		t.Errorf("the held notification was recorded as replacing the LOST terminal: %s", h.logText())
	}

	// THE SPOOL CAN BE READ AGAIN, so its next end writes the terminal whole.
	if err := os.Chmod(spool, 0o600); err != nil {
		t.Fatalf("opening the spool: %v", err)
	}
	h.readAll()
	got := terminalsFor(store.writes, run)
	if len(got) != 2 || got[1].GetCompleted().GetOutput().GetText().GetStdout() != "partial work\n" {
		t.Errorf("terminals = %v, want the notification's with the spool's output: %s", got, h.logText())
	}
}

// TestANotificationWhoseSpoolGoesBeforeItsPastIsReadSaysNotObserved asserts that
// what a removed spool said before this process joined it is not waited for.
func TestANotificationWhoseSpoolGoesBeforeItsPastIsReadSaysNotObserved(t *testing.T) {
	const task, run = "b1gonepast", "toolu_gonepast"
	// Arrange: a spool the next process joined at its end, then removed.
	store := &fakeStore{}
	h, spool := watchedShellRun(t, store, task, run, "partial work\n")
	h.restartKnowing(t, task, run, spool)
	if h.sc.watchers[spool] == nil {
		t.Fatalf("precondition: the next process does not watch the spool: %s", h.logText())
	}
	if err := os.Remove(spool); err != nil {
		t.Fatalf("removing the spool: %v", err)
	}
	h.sc.ShellConcluded(task, "completed", 1700)

	// Act: the reader lets a file go at the second look that does not find it.
	h.readAll()
	h.readAll()

	// Assert.
	got := terminalsFor(store.writes, run)
	if len(got) != 1 || got[0].GetCompleted().GetOutput().GetNotObserved() == nil {
		t.Fatalf("terminals = %v, want one stating its output not observed: %s", got, h.logText())
	}
	h.requireNone(t, "notified-terminal", "error")
}

func TestCommitInferredTerminalRetiresTheFactOnlyWhenDurable(t *testing.T) {
	entry := &storev1.StoreEntry{WriteId: "w1", UpsertKey: "bash:toolu_x:terminal"}
	cases := []struct {
		name        string
		writeFail   string
		entries     []*storev1.StoreEntry
		wantRetired bool
		wantError   bool
		wantWrites  int
	}{
		{"a durable write retires the fact", "", []*storev1.StoreEntry{entry}, true, false, 1},
		{"a refused write keeps the fact pending", "disk full", []*storev1.StoreEntry{entry}, false, true, 0},
		{"nothing minted writes nothing", "", nil, false, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			store := &fakeStore{writeFail: tc.writeFail}
			h := newHarness(t, store)
			if err := h.sc.beginCycle(); err != nil {
				t.Fatalf("beginCycle: %v", err)
			}
			retired := false
			bound := h.sc.log.With(logging.Context{Operation: "test-terminal"})

			// Act.
			h.sc.commitInferredTerminal(bound, inferredTerminal{
				what: "test terminal", fact: "test fact", retry: "retried",
				run: "toolu_x", retire: func() { retired = true },
			}, tc.entries)

			// Assert.
			if retired != tc.wantRetired {
				t.Fatalf("retired = %t, want %t", retired, tc.wantRetired)
			}
			if got := len(h.opsAt(t, "test-terminal", "error")); (got == 1) != tc.wantError {
				t.Fatalf("error records = %d, want error=%t", got, tc.wantError)
			}
			if tc.wantWrites == 1 && len(store.writes) != 1 {
				t.Fatalf("writes = %d, want the terminal written once", len(store.writes))
			}
		})
	}
}

// TestARefusedStopIsAppliedAgainAtTheSpoolsEnd: the spool has nothing more to
// say, so its next batch, which would apply the stop, never comes.
func TestARefusedStopIsAppliedAgainAtTheSpoolsEnd(t *testing.T) {
	// Arrange: the whole spool is durable, and the stop's terminal is refused.
	store := &fakeStore{}
	h, _ := watchedShellRun(t, store, "b1again", "toolu_again_run", "partial work\n")
	h.rememberCursors()
	store.writeFail = "disk full"
	h.sc.TaskStopped("b1again")
	store.writeFail, store.writes = "", nil

	// Act.
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.readAll()

	// Assert.
	cut := interruptedFor(store.writes, "toolu_again_run")
	if cut == nil {
		t.Fatalf("the refused stop was not applied again: %s", h.logText())
	}
	// The next cycle joined the spool at its end, and still states all of it.
	if got := cut.GetOutput().GetText().GetStdout(); got != "partial work\n" {
		t.Errorf("cancelled stdout = %q, want the output the spool holds", got)
	}
}

// TestARefusedStopLeavesItsRunsNotificationPending: a run a person stopped is
// notified too, and the refusal of the first terminal drops the spool the second
// would be read from.
func TestARefusedStopLeavesItsRunsNotificationPending(t *testing.T) {
	// Arrange.
	store := &fakeStore{}
	h, _ := watchedShellRun(t, store, "b1both", "toolu_both_run", "partial work\n")
	h.sc.stopped["b1both"] = statedEnd{atMs: 1700}
	store.writeFail = "disk full"

	// Act.
	h.sc.ShellConcluded("b1both", "killed", 1700)

	// Assert: neither fact is lost.
	h.requireOnce(t, "cancel-terminal", "error")
	h.requireNone(t, "notified-terminal", "error")
	if _, pending := h.sc.stopped["b1both"]; !pending {
		t.Fatal("the stop was forgotten against a refused write")
	}
	if _, pending := h.sc.notified["b1both"]; !pending {
		t.Fatal("the notification was forgotten with its spool unread")
	}
}

// TestABatchWhoseConversionLostTheStoreIsNotWritten: a transcript record that ends
// another run writes that run's terminal while the batch is still being read.
func TestABatchWhoseConversionLostTheStoreIsNotWritten(t *testing.T) {
	// Arrange: a shell whose spool is read to its end. The store then refuses the
	// terminal, and would take the batch.
	store := &fakeStore{}
	h := newHarness(t, store)
	spool := h.spoolFile(t, "bsh1", "partial work\n")
	path := h.transcript(t, "sess-1",
		`{"type":"assistant","uuid":"u1","isSidechain":false,"timestamp":"2026-08-29T12:00:00.000Z","message":{"id":"m1","role":"assistant","content":[`+
			`{"type":"tool_use","id":"toolu_unread_run","name":"Bash","input":{"command":"sleep 1","run_in_background":true}}]}}`,
		`{"type":"user","uuid":"u2","isSidechain":false,"timestamp":"2026-08-29T12:00:01.000Z","message":{"role":"user","content":[`+
			`{"type":"tool_result","tool_use_id":"toolu_unread_run","content":[{"type":"text","text":"started"}]}]},"toolUseResult":{"stdout":"","backgroundTaskId":"bsh1"}}`)
	h.begin(t)
	if w := h.sc.watchers[spool]; w == nil || !h.sc.readToEnd(spool) {
		t.Fatalf("precondition: the spool is not read to its end: %s", h.logText())
	}
	h.forget()
	h.add(t, path,
		`{"type":"user","uuid":"u3","isSidechain":false,"entrypoint":"cli","origin":{"kind":"task-notification"},"timestamp":"2026-08-29T12:00:02.000Z","message":{"role":"user","content":`+
			`"<task-notification>\n<task-id>bsh1</task-id>\n<tool-use-id>toolu_unread_run</tool-use-id>\n<status>completed</status>\n</task-notification>"}}`)
	store.onWrite = func() {
		store.writeFail = ""
		if store.writeCalls == 1 {
			store.writeFail = "database is locked"
		}
	}

	// Act.
	h.readAll()

	// Assert.
	h.requireOnce(t, "notified-terminal", "error")
	if store.writeCalls != 1 {
		t.Fatalf("the store was written to %d times, want nothing after it was lost", store.writeCalls)
	}
	if h.sc.cursors != nil || !h.sc.outageOpen {
		t.Fatal("the outage the terminal opened was closed with production suspended")
	}
}

func TestInferredTerminalsShareOneRefusedWriteShape(t *testing.T) {
	// Every inferred terminal goes through commitInferredTerminal, so a refused
	// write is stated once at error under the caller's own operation and its
	// fact stays pending — a hand-rolled commit that forgot either fails here.
	cases := []struct {
		name      string
		operation string
		pending   func(s *sidecar) bool
		apply     func(h *harness)
	}{
		{
			"a stop", "cancel-terminal",
			func(s *sidecar) bool { _, ok := s.stopped["b1shape"]; return ok },
			func(h *harness) { h.sc.TaskStopped("b1shape") },
		},
		{
			"a notification", "notified-terminal",
			func(s *sidecar) bool { _, ok := s.notified["b1shape"]; return ok },
			func(h *harness) { h.sc.ShellConcluded("b1shape", "completed", 1700) },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			store := &fakeStore{}
			h, _ := watchedShellRun(t, store, "b1shape", "toolu_shape_run", "partial\n")
			store.writeFail = "disk full"

			// Act.
			tc.apply(h)

			// Assert.
			h.requireOnce(t, tc.operation, "error")
			if !tc.pending(h.sc) {
				t.Fatal("the fact was forgotten against a write that never committed")
			}
		})
	}
}

func TestAStopReplacesALostTerminal(t *testing.T) {
	const task, run = "b1lostthenstopped", "toolu_lostthenstopped"
	tests := []struct {
		name  string
		until func(t *testing.T, h *harness, spool string)
		// output is what the terminal says the run printed, empty for a terminal
		// that must say it was not observed.
		output string
	}{
		{name: "its spool still watched", until: func(*testing.T, *harness, string) {}, output: "partial work\n"},
		{name: "its spool joined at its end by the next process", until: func(t *testing.T, h *harness, spool string) {
			h.restartKnowing(t, task, run, spool)
		}, output: "partial work\n"},
		{name: "its spool gone", until: func(t *testing.T, h *harness, spool string) { h.removeSpool(t, spool) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			store := &fakeStore{}
			h, spool := lostShellRun(t, store, task, run)
			tc.until(t, h, spool)

			// Act.
			h.sc.TaskStopped(task)

			// Assert.
			got := terminalsFor(store.writes, run)
			if len(got) != 2 || got[1].GetInterrupted().GetByUser() == nil {
				t.Fatalf("terminals = %v, want the LOST one and then the stop's: %s", got, h.logText())
			}
			output := got[1].GetInterrupted().GetOutput()
			if output.GetText().GetStdout() != tc.output || (output.GetNotObserved() != nil) != (tc.output == "") {
				t.Errorf("output = %v, want %q (empty: not observed)", output, tc.output)
			}
			if _, pending := h.sc.stopped[task]; pending {
				t.Error("the stop is still pending though its terminal is durable")
			}
		})
	}
}

func TestAStopReadAgainOnceItsSpoolIsGoneAddsNoSecondTerminal(t *testing.T) {
	// Arrange: a run its spool ended, whose spool is gone for the next process.
	store := &fakeStore{}
	h, spool := watchedShellRun(t, store, "b1stopagain", "toolu_stopagain", "done\nEXIT=3\n")
	if err := os.Remove(spool); err != nil {
		t.Fatalf("removing the spool: %v", err)
	}
	h.restartKnowing(t, "b1stopagain", "toolu_stopagain", spool)

	// Act.
	h.sc.TaskStopped("b1stopagain")

	// Assert.
	if got := terminalsFor(store.writes, "toolu_stopagain"); len(got) != 1 {
		t.Fatalf("terminals = %v, want only the spool's own exit 3", got)
	}
	if _, pending := h.sc.stopped["b1stopagain"]; pending {
		t.Error("the stop is still pending for a run the record holds as ended")
	}
}

func TestAStopWaitsForATerminatorTheSpoolAlreadyHolds(t *testing.T) {
	// Arrange: the run ended by itself after the reader's last read.
	store := &fakeStore{}
	h, spool := watchedShellRun(t, store, "b1ranout", "toolu_ranout", "line-1\n")
	h.write(t, spool, "line-1\nline-2\nEXIT=0\n")

	// Act.
	h.sc.TaskStopped("b1ranout")
	early := terminalsFor(store.writes, "toolu_ranout")
	h.readAll()

	// Assert.
	if len(early) != 0 {
		t.Errorf("terminals = %v with the spool unread, want none", early)
	}
	got := terminalsFor(store.writes, "toolu_ranout")
	if len(got) != 1 || got[0].GetCompleted().GetTermination().GetExited() == nil {
		t.Fatalf("terminals = %v, want the spool's own exit 0: %s", got, h.logText())
	}
}

func TestAStopOfAnUnreadTaskThatIsNoShellIsHeld(t *testing.T) {
	// Arrange: a workflow, whose terminal a shell's reader must not spell.
	store := &fakeStore{}
	h := newHarness(t, store)
	h.begin(t)
	h.sc.TaskSpawned("w1unread", "toolu_w1unread", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)

	// Act.
	h.sc.TaskStopped("w1unread")

	// Assert.
	if got := terminalsFor(store.writes, "toolu_w1unread"); len(got) != 0 {
		t.Fatalf("terminals = %v, want none", got)
	}
	if _, pending := h.sc.stopped["w1unread"]; !pending {
		t.Error("the stop was forgotten")
	}
	h.logs.Reset()
	h.sc.sweep()
	h.requireNone(t, "cancel-terminal", "debug")
}

func TestANotificationOfATaskThatIsNoShellIsDropped(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})

	// Act.
	h.sc.ShellConcluded("a1agent", "completed", 1700)

	// Assert.
	if len(h.sc.notified) != 0 {
		t.Fatalf("notified = %v, want nothing recorded for an agent", h.sc.notified)
	}
	h.requireOnce(t, "shell-concluded", "debug")
}

// TestAnEndWaitsForAScanThatBeganAfterIt: a shell's launch names no spool, and one
// launched since the last scan has a spool that no scan has found.
func TestAnEndWaitsForAScanThatBeganAfterIt(t *testing.T) {
	const task, run = "b1unfound", "toolu_unfound"
	tests := []struct {
		name    string
		spooled bool
		want    func(output *conversationv1.AgentBashOutput) bool
	}{
		{name: "which finds its spool", spooled: true,
			want: func(output *conversationv1.AgentBashOutput) bool {
				return output.GetText().GetStdout() == "partial work\n"
			}},
		{name: "which finds none",
			want: func(output *conversationv1.AgentBashOutput) bool { return output.GetNotObserved() != nil }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the shell is launched, and ends, once the first scan is over.
			store := &fakeStore{}
			h := newHarness(t, store)
			h.begin(t)
			if tc.spooled {
				h.spoolFile(t, task, "partial work\n")
			}
			h.sc.TaskSpawned(task, run, "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)

			// Act.
			h.sc.ShellConcluded(task, "completed", 1700)
			early := terminalsFor(store.writes, run)
			h.sc.rescan()
			h.readAll()

			// Assert.
			if len(early) != 0 {
				t.Errorf("terminals = %v before the scan, want none", early)
			}
			got := terminalsFor(store.writes, run)
			if len(got) != 1 || !tc.want(got[0].GetCompleted().GetOutput()) {
				t.Fatalf("terminals = %v, want one: %s", got, h.logText())
			}
		})
	}
}

// TestAnEndReadWhileAScanIsWalkedWaitsForTheNext: that scan had listed the files
// before the end was read, and the run may have been launched in between.
func TestAnEndReadWhileAScanIsWalkedWaitsForTheNext(t *testing.T) {
	// Arrange.
	store := &fakeStore{}
	h := newHarness(t, store)
	h.begin(t)
	h.sc.TaskSpawned("b1during", "toolu_during", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)
	h.sc.scansBegun++
	h.sc.ShellConcluded("b1during", "completed", 1700)
	h.sc.scanOver = h.sc.scansBegun

	// Act.
	h.sc.applyOwedEnds()

	// Assert.
	if got := terminalsFor(store.writes, "toolu_during"); len(got) != 0 {
		t.Fatalf("terminals = %v, want none until a scan that began after the end is over", got)
	}
}

func TestASuspensionForgetsThatAScanWasOver(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	h.begin(t)
	if h.sc.scanOver == 0 {
		t.Fatal("precondition: the first scan is not over")
	}

	// Act.
	h.sc.suspend("test", errors.New("the store went away"))

	// Assert.
	if h.sc.scanOver != 0 {
		t.Fatal("a scan of the last cycle is taken for one of the next")
	}
}

// TestAStopHeldForItsSpoolIsAppliedBeforeTheNotification: the notification that
// clears the way must not end the run first, since the stop says who ended it.
func TestAStopHeldForItsSpoolIsAppliedBeforeTheNotification(t *testing.T) {
	// Arrange: a stop held because the spool could not be looked for.
	const task, run = "b1overtaken", "toolu_overtaken"
	store := &fakeStore{}
	h := newHarness(t, store)
	h.begin(t)
	missing := h.missingSpool(task)
	h.sc.TaskSpawned(task, run, "", missing, false, "/workspace", "workspace-id", "session-1", noLaunch)
	h.sc.stopped[task] = statedEnd{atMs: 1600}

	// Act.
	h.sc.ShellConcluded(task, "killed", 1700)

	// Assert.
	got := terminalsFor(store.writes, run)
	if len(got) != 1 || got[0].GetInterrupted().GetByUser() == nil {
		t.Fatalf("terminals = %v, want the stop's alone: %s", got, h.logText())
	}
}

func TestANotificationWaitsBehindAStopThatIsStillHeld(t *testing.T) {
	// Arrange: the stop was read after the last scan began, the notification is
	// taken for one read before it.
	const task, run = "b1behind", "toolu_behind"
	store := &fakeStore{}
	h := newHarness(t, store)
	h.begin(t)
	h.sc.TaskSpawned(task, run, "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)
	h.sc.stopped[task] = statedEnd{atMs: 1600, scansAt: h.sc.scansBegun}
	h.sc.notified[task] = statedEnd{status: "killed", atMs: 1700}

	// Act.
	h.sc.applyStated(task)

	// Assert.
	if got := terminalsFor(store.writes, run); len(got) != 0 {
		t.Fatalf("terminals = %v, want none while the stop is held", got)
	}
}

// parkedShellRun is a shell whose spool's last batch, which held LAST, the store
// refused as one it can never accept.
func parkedShellRun(t *testing.T, store *fakeStore, task, run, last string) *harness {
	t.Helper()
	h, spool := watchedShellRun(t, store, task, run, "partial work\n")
	refuseBatchOf(store, spool)
	h.write(t, spool, "partial work\n"+last)
	h.readAll()
	if !h.sc.parked[spool] {
		t.Fatalf("precondition: the spool is not parked: %s", h.logText())
	}
	return h
}

// refuseBatchOf has the store refuse every batch read off PATH as an
// invalid_request, and take every other one.
func refuseBatchOf(store *fakeStore, path string) {
	store.onWrite = func() {
		store.writeFail, store.writeInvalidField = "", ""
		if store.writes[len(store.writes)-1].GetCursorAdvance().GetPath() == path {
			store.writeFail, store.writeInvalidField = "the entry can never be stored", "batch.entries[0]"
		}
	}
}

func TestARunWhoseSpoolIsParkedStillEnds(t *testing.T) {
	const task, run = "b1parked", "toolu_parked"
	tests := []struct {
		name string
		ends func(h *harness)
		want func(terminal *conversationv1.AgentBashSuccess) bool
	}{
		{name: "on its notification", ends: func(h *harness) { h.sc.ShellConcluded(task, "completed", 1700) },
			want: func(got *conversationv1.AgentBashSuccess) bool { return got.GetCompleted() != nil }},
		{name: "on its stop", ends: func(h *harness) { h.sc.TaskStopped(task) },
			want: func(got *conversationv1.AgentBashSuccess) bool { return got.GetInterrupted().GetByUser() != nil }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the refused batch held the run's own terminator, which is
			// therefore on no record.
			store := &fakeStore{}
			h := parkedShellRun(t, store, task, run, "EXIT=0\n")

			// Act.
			tc.ends(h)

			// Assert.
			got := terminalsFor(store.accepted(), run)
			if len(got) != 1 || !tc.want(got[0]) {
				t.Fatalf("terminals = %v, want one: %s", got, h.logText())
			}
		})
	}
}

func TestAPendingNotificationIsAppliedWhenItsSpoolIsParked(t *testing.T) {
	// Arrange: the notification waits for bytes the store will refuse.
	store := &fakeStore{}
	h, spool := watchedShellRun(t, store, "b1parking", "toolu_parking", "partial work\n")
	refuseBatchOf(store, spool)
	h.write(t, spool, "partial work\nmore\n")
	h.sc.ShellConcluded("b1parking", "completed", 1700)

	// Act.
	h.readAll()

	// Assert.
	if got := terminalsFor(store.accepted(), "toolu_parking"); len(got) != 1 || got[0].GetCompleted() == nil {
		t.Fatalf("terminals = %v, want the notification's: %s", got, h.logText())
	}
}

func TestTheSweepAppliesAnEndOwedToAParkedRun(t *testing.T) {
	const run = "toolu_owedpark"
	tests := []struct {
		name, task string
		ends       func(h *harness, task string)
		want       func(terminal *conversationv1.AgentBashSuccess) *conversationv1.AgentBashOutput
	}{
		{name: "a shell's notification", task: "b1owedpark",
			ends: func(h *harness, task string) { h.sc.ShellConcluded(task, "completed", 1700) },
			want: func(got *conversationv1.AgentBashSuccess) *conversationv1.AgentBashOutput {
				return got.GetCompleted().GetOutput()
			}},
		{name: "a workflow's stop", task: "w1owedpark",
			ends: func(h *harness, task string) { h.sc.TaskStopped(task) },
			want: func(got *conversationv1.AgentBashSuccess) *conversationv1.AgentBashOutput {
				return got.GetInterrupted().GetOutput()
			}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the store fails the end's own terminal, once.
			store := &fakeStore{}
			h := parkedShellRun(t, store, tc.task, run, "more\n")
			store.onWrite = nil
			store.writeFail, store.writeInvalidField = "disk full", ""
			tc.ends(h, tc.task)
			store.writeFail = ""
			h.rememberCursors()
			if err := h.sc.beginCycle(); err != nil {
				t.Fatalf("beginCycle: %v", err)
			}

			// Act.
			h.sc.sweep()

			// Assert.
			got := terminalsFor(store.accepted(), run)
			if len(got) != 1 || tc.want(got[0]).GetText().GetStdout() != "partial work\n" {
				t.Fatalf("terminals = %v, want the owed one: %s", got, h.logText())
			}
		})
	}
}

// TestASpoolIsReadToItsEndBeforeTheBatchThatStatedItsRunsEnd: past that batch's
// cursor, a later process would not read the notification again.
func TestASpoolIsReadToItsEndBeforeTheBatchThatStatedItsRunsEnd(t *testing.T) {
	const task, run = "b1ordered", "toolu_ordered"
	arrange := func(t *testing.T, store *fakeStore) (h *harness, transcript string) {
		h = newHarness(t, store)
		spool := h.spoolFile(t, task, "partial work\n")
		turn := notifiedShellTurn(task, run, "completed", spool)
		transcript = h.transcript(t, "sess-1", turn[:3]...)
		h.begin(t)
		if h.sc.watchers[spool] == nil {
			t.Fatalf("precondition: the spool is not watched: %s", h.logText())
		}
		h.addRaw(t, spool, "the rest\n")
		h.add(t, transcript, turn[3])
		store.writes = nil
		return h, transcript
	}
	t.Run("the terminal is written first", func(t *testing.T) {
		// Arrange.
		store := &fakeStore{}
		h, transcript := arrange(t, store)

		// Act.
		h.sc.readFile(transcript)

		// Assert.
		got := terminalsFor(store.writes, run)
		if len(got) != 1 || got[0].GetCompleted().GetOutput().GetText().GetStdout() != "partial work\nthe rest\n" {
			t.Fatalf("terminals = %v, want one with the whole output: %s", got, h.logText())
		}
		if last := store.writes[len(store.writes)-1]; last.GetCursorAdvance().GetPath() != transcript {
			t.Errorf("the last batch is of %q, want the transcript's", last.GetCursorAdvance().GetPath())
		}
	})
	t.Run("a shutdown that cuts the spool's read off keeps the batch unwritten", func(t *testing.T) {
		// Arrange.
		store := &fakeStore{}
		h, transcript := arrange(t, store)
		store.writeWedged = true

		// Act.
		withdrawnByShutdown(t, h, store, func() { h.sc.readFile(transcript) })

		// Assert.
		if len(store.writes) != 1 || store.writes[0].GetCursorAdvance().GetPath() == transcript {
			t.Fatalf("%d batch(es) were sent, want the spool's alone", len(store.writes))
		}
	})
	t.Run("a terminal that is not durable keeps the batch unwritten", func(t *testing.T) {
		// Arrange.
		store := &fakeStore{}
		h, transcript := arrange(t, store)
		store.settlementsFail = "disk I/O error"

		// Act.
		h.sc.readFile(transcript)

		// Assert.
		for _, batch := range store.writes {
			if batch.GetCursorAdvance().GetPath() == transcript {
				t.Fatal("the batch that stated the notification was written past it")
			}
		}
		if _, pending := h.sc.notified[task]; !pending {
			t.Error("the notification was forgotten")
		}
	})
}

// TestAnOwedSpoolsBatchSettlesNoOtherFilesRun: the batch of the file being polled is
// converted and not yet written while an owed spool is read.
func TestAnOwedSpoolsBatchSettlesNoOtherFilesRun(t *testing.T) {
	// Arrange: one spool with an unread terminator, one with unread output.
	store := &fakeStore{}
	h := newHarness(t, store)
	ending := h.spoolFile(t, "b1ending", "work\n")
	owed := h.spoolFile(t, "b1owedread", "work\n")
	h.sc.TaskSpawned("b1ending", "toolu_ending", "", ending, false, "/workspace", "workspace-id", "session-1", noLaunch)
	h.sc.TaskSpawned("b1owedread", "toolu_owedread", "", owed, false, "/workspace", "workspace-id", "session-1", noLaunch)
	h.begin(t)
	h.addRaw(t, ending, "EXIT=0\n")
	h.addRaw(t, owed, "more\n")
	h.sc.owedSpools[owed] = true
	store.writes = nil
	var settledAt []string
	store.onWrite = func() {
		if h.sc.tracker.Settled(ending) {
			settledAt = append(settledAt, store.writes[len(store.writes)-1].GetCursorAdvance().GetPath())
		}
	}

	// Act.
	h.sc.readFile(ending)

	// Assert.
	if len(store.writes) != 2 || len(settledAt) != 0 {
		t.Fatalf("writes = %d, settled during %v; want both spools written and the run settled only after its own batch", len(store.writes), settledAt)
	}
	if !h.sc.tracker.Settled(ending) {
		t.Error("the run its terminator ended is not settled")
	}
}

func TestALostTerminalCarriesWhatTheSpoolSaidBeforeThisProcess(t *testing.T) {
	// Arrange: the next process joined the spool at its end.
	const task, run = "b1lostlate", "toolu_lostlate"
	store := &fakeStore{}
	h, spool := watchedShellRun(t, store, task, run, "partial work\n")
	h.restartKnowing(t, task, run, spool)

	// Act.
	h.advance(24 * time.Hour)
	h.sc.sweep()

	// Assert.
	got := terminalsFor(store.writes, run)
	if len(got) != 1 || got[0].GetInterrupted().GetLost() == nil || got[0].GetInterrupted().GetOutput().GetText().GetStdout() != "partial work\n" {
		t.Fatalf("terminals = %v, want one LOST with the spool's output: %s", got, h.logText())
	}
}

func TestARunIsNotConcludedLostWhileItsSpoolCannotBeRead(t *testing.T) {
	// Arrange: a spool the next process joined at its end, and may not read.
	const task, run = "b1lostshut", "toolu_lostshut"
	if os.Geteuid() == 0 {
		t.Skip("root reads a file closed to everyone")
	}
	store := &fakeStore{}
	h, spool := watchedShellRun(t, store, task, run, "partial work\n")
	h.restartKnowing(t, task, run, spool)
	if err := os.Chmod(spool, 0); err != nil {
		t.Fatalf("closing the spool: %v", err)
	}
	h.advance(24 * time.Hour)

	// Act.
	h.sc.sweep()
	h.sc.sweep()

	// Assert: held, and said once.
	if got := terminalsFor(store.writes, run); len(got) != 0 {
		t.Fatalf("terminals = %v while the spool cannot be read, want none", got)
	}
	h.requireOnce(t, "lost-terminal", "error")
	if err := os.Chmod(spool, 0o600); err != nil {
		t.Fatalf("opening the spool: %v", err)
	}
	h.sc.sweep()
	if got := lostTerminalsFor(store.writes, run); got != 1 {
		t.Errorf("LOST terminals once the spool can be read = %d, want one: %s", got, h.logText())
	}
}
