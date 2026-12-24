package merge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/handovercheck"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/resolve/footer"
	"zettel/daemon/internal/scriptrunner"
	"zettel/daemon/internal/wsm"
)

// daemonChange is a change the state probe builds from.
const daemonChange = "daemon/internal/wsm/x.go"

// handoverMerge is a merge of Zettel's own repository whose suites pass
// on CHANGED, with the handover check answering V and ERR.
func handoverMerge(t *testing.T, changed string, v handovercheck.Verdict, err error) *harness {
	t.Helper()
	h := newHarness(t)
	h.emacsRepo()
	h.landsCleanly("abc123def4567")
	h.git.changed = []string{changed}
	h.gatePasses("daemon")
	h.handover.answer(v, err)
	enqueue(t, h)
	_ = h.admit(context.Background())
	return h
}

func TestTheHandoverCheckOfALandingRunsOnceAndLeavesOnlyItsLog(t *testing.T) {
	// Arrange / Act
	h := handoverMerge(t, daemonChange, handovercheck.Verdict{}, nil)

	// Assert: one check of the rebased branch, in a work directory among
	// the queue's logs that is gone once it ended, its output kept.
	facts, _ := h.o.Facts(theWorkspace)
	if facts.State != StateMerged {
		t.Fatalf("the merge is %q (%s), want it merged", facts.State, facts.Detail)
	}
	asked := h.handover.asked()
	if len(asked) != 1 {
		t.Fatalf("the check ran %d times, want once", len(asked))
	}
	req := asked[0]
	if req.Tip == "" || req.Repo == "" || filepath.Dir(req.WorkDir) != LogsDir(h.stateDir) {
		t.Fatalf("the check was asked %+v, want the module, the tip, the branch and a work directory among the queue's logs", req)
	}
	if _, err := os.Stat(req.WorkDir); !os.IsNotExist(err) {
		t.Errorf("the work directory %s outlived the check: %v", req.WorkDir, err)
	}
	logs, _ := filepath.Glob(filepath.Join(LogsDir(h.stateDir), "*-handover-*.log"))
	if len(logs) != 1 || !IsLog(filepath.Base(logs[0])) {
		t.Fatalf("handover logs %v, want one the retention pass knows", logs)
	}
	if body, _ := os.ReadFile(logs[0]); !strings.Contains(string(body), "checked "+req.Repo) {
		t.Errorf("the log holds %q, want the check's output", body)
	}
	if len(h.recordsFor("info", opHandoverCheck, "the handover check passed")) != 1 {
		t.Errorf("no record of the passed check")
	}
}

func TestABranchChangingNothingTheProbeBuildsFromIsNotChecked(t *testing.T) {
	// Arrange / Act
	h := handoverMerge(t, "webapp/src/App.tsx", handovercheck.Verdict{Failed: "never asked"}, nil)

	// Assert
	if facts, _ := h.o.Facts(theWorkspace); facts.State != StateMerged {
		t.Fatalf("the merge is %q (%s), want it merged", facts.State, facts.Detail)
	}
	if asked := h.handover.asked(); len(asked) != 0 {
		t.Fatalf("the check ran for a webapp change: %+v", asked)
	}
}

func TestAHandoverCheckThatDoesNotFailLetsTheMergeLand(t *testing.T) {
	tests := []struct {
		name    string
		verdict handovercheck.Verdict
		record  string
	}{
		{name: "a tip with no probe", verdict: handovercheck.Verdict{Skipped: "the tip carries no state probe"}, record: "the handover check was skipped"},
		{name: "a breaking chain", verdict: handovercheck.Verdict{Exempt: "a breaking step"}, record: "the branch is exempt from the handover check"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange / Act
			h := handoverMerge(t, daemonChange, tc.verdict, nil)

			// Assert
			if facts, _ := h.o.Facts(theWorkspace); facts.State != StateMerged {
				t.Fatalf("the merge is %q (%s), want it merged", facts.State, facts.Detail)
			}
			if len(h.recordsFor("info", opHandoverCheck, tc.record)) != 1 {
				t.Errorf("no record %q", tc.record)
			}
		})
	}
}

func TestAnIncompatibleBranchFailsItsMergeWithNoFixingAttempt(t *testing.T) {
	// Arrange / Act
	h := handoverMerge(t, daemonChange, handovercheck.Verdict{Failed: "the tip's incumbent could not read the file the branch joined: a workspace leads at most one space"}, nil)

	// Assert
	facts, _ := h.o.Facts(theWorkspace)
	if facts.State != StateFailed || facts.FailedArea != footer.FailedTests {
		t.Fatalf("the merge is %q in %q, want it failed in tests", facts.State, facts.FailedArea)
	}
	if !strings.Contains(facts.Detail, "the handover check failed: the tip's incumbent could not read") || !strings.Contains(facts.Detail, "-handover-") {
		t.Fatalf("the failure reads %q, want the check's step and its log named", facts.Detail)
	}
	if subs := h.queue.submissions; len(subs) != 0 {
		t.Fatalf("submitted %+v, want no fixing attempt", subs)
	}
	if len(h.git.landed) == 0 || h.handover.asked() == nil {
		t.Fatalf("the harness lost its arrangement")
	}
	if len(h.recordsFor("info", opHandoverCheck, "the branch's build and the tip's cannot hand over to each other; the landing fails")) != 1 {
		t.Errorf("no record of the incompatible branch")
	}
}

func TestAHandoverCheckThatCouldNotRunFailsTheMerge(t *testing.T) {
	// Arrange / Act
	h := handoverMerge(t, daemonChange, handovercheck.Verdict{}, errors.New("build the tip's state probe: undefined: wsm.SeedCorpus"))

	// Assert
	facts, _ := h.o.Facts(theWorkspace)
	if facts.State != StateFailed || facts.FailedArea != footer.FailedOther {
		t.Fatalf("the merge is %q in %q, want it failed as other", facts.State, facts.FailedArea)
	}
	if !strings.Contains(facts.Detail, "the handover check could not run: build the tip's state probe") {
		t.Fatalf("the failure reads %q, want the check's own failure", facts.Detail)
	}
	if len(h.recordsFor("error", opHandoverCheck, "the handover check could not run; the landing fails")) != 1 {
		t.Errorf("no error record of the unrun check")
	}
}

func TestUnreadableChangedPathsStillRunTheHandoverCheck(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.emacsRepo()
	h.landsCleanly("abc123def4567")
	h.git.changedErr = errors.New("bad revision")
	h.gatePasses("daemon")
	enqueue(t, h)

	// Act
	_ = h.admit(context.Background())

	// Assert
	if asked := h.handover.asked(); len(asked) != 1 {
		t.Fatalf("the check ran %d times, want once", len(asked))
	}
	if len(h.recordsFor("warn", opHandoverCheck, "the branch's changed paths could not be read; the handover check runs")) != 1 {
		t.Errorf("no warning of the unread paths")
	}
}

// stoppedRecord is the record of a check stopped with its verdict unread.
const stoppedRecord = "the handover check was stopped with its verdict unread"

func TestAGateThatDidNotPassLeavesTheHandoverVerdictUnread(t *testing.T) {
	// Arrange: a gate whose script is gone fails the merge before any suite
	// passes, while the check beside it would refuse the branch.
	h := newHarness(t)
	h.emacsRepo()
	h.git.changed = []string{daemonChange}
	h.handover.answer(handovercheck.Verdict{Failed: "a workspace leads at most one space"}, nil)
	if err := os.Remove(h.script); err != nil {
		t.Fatal(err)
	}
	enqueue(t, h)

	// Act
	_ = h.admit(context.Background())

	// Assert: the merge fails as its gate did.
	facts, _ := h.o.Facts(theWorkspace)
	if facts.State != StateFailed || facts.FailedArea != footer.FailedOther || strings.Contains(facts.Detail, "handover") {
		t.Fatalf("the merge is %q in %q (%s), want it failed on its gate alone", facts.State, facts.FailedArea, facts.Detail)
	}
	if got := len(h.recordsFor("info", opHandoverCheck, stoppedRecord)); got != 1 {
		t.Errorf("%d records of a stopped check, want one", got)
	}
}

// aGateHeldOpen makes H's first gate run wait for RELEASE, the check beside
// it recorded first.
func aGateHeldOpen(h *harness, release <-chan struct{}) {
	h.runner.before = func() {
		h.runner.mu.Lock()
		h.runner.before = nil
		h.runner.mu.Unlock()
		<-release
	}
}

// TestTheHandoverCheckRunsBesideTheGate holds the gate open until the check
// has started and the check open until the gate has passed: neither waits for
// the other, and the merge lands once both ended.
func TestTheHandoverCheckRunsBesideTheGate(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.emacsRepo()
	h.landsCleanly("abc123def4567")
	h.git.changed = []string{daemonChange}
	h.gatePasses("daemon")
	checkStarted, gatePassed := make(chan struct{}), make(chan struct{})
	aGateHeldOpen(h, checkStarted)
	h.handover.during = func(context.Context, handovercheck.Request) {
		close(checkStarted)
		<-gatePassed
	}
	h.git.onTreeOf = func() { close(gatePassed) }
	enqueue(t, h)

	// Act
	err := receiveWithin(t, admitAsync(h, context.Background()), "the merge ending")

	// Assert
	if err != nil {
		t.Fatalf("the merge failed: %v", err)
	}
	if facts, _ := h.o.Facts(theWorkspace); facts.State != StateMerged {
		t.Fatalf("the merge is %q (%s), want it merged", facts.State, facts.Detail)
	}
	if got := len(h.handover.asked()); got != 1 {
		t.Fatalf("the check ran %d times, want once", got)
	}
	passed := h.recordsFor("info", opHandoverCheck, "the handover check passed")
	if len(passed) != 1 || passed[0].Context["check_seconds"] == nil || passed[0].Context["waited_seconds"] == nil {
		t.Fatalf("records = %+v, want the passed check with how long it took and how long the landing waited", passed)
	}
}

// TestAFailedGateStopsItsHandoverCheckBeforeTheFixingAttempt covers the check
// of a head whose suites failed: it is cancelled and over, its work directory
// gone, before the fixing attempt starts, and the repaired head gets a check
// of its own.
func TestAFailedGateStopsItsHandoverCheckBeforeTheFixingAttempt(t *testing.T) {
	// Arrange: the first head's check ends only by its cancellation.
	h := newHarness(t)
	h.emacsRepo()
	h.landsCleanly("abc123def4567")
	h.git.refs["feature"] = "head"
	h.git.changed = []string{daemonChange}
	h.gateFails("daemon")
	h.gatePasses("daemon")
	checkStarted := make(chan struct{})
	aGateHeldOpen(h, checkStarted)
	var mu sync.Mutex
	var events []string
	happened := func(what string) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, what)
	}
	h.handover.during = func(ctx context.Context, req handovercheck.Request) {
		if len(h.handover.asked()) > 1 {
			happened("the repaired head's check")
			return
		}
		close(checkStarted)
		<-ctx.Done()
		happened("the failed head's check ended: " + context.Cause(ctx).Error())
	}
	h.queue.onSubmit = func(promptqueue.Submission) {
		happened("the fixing attempt")
		if _, err := os.Stat(h.handover.asked()[0].WorkDir); !os.IsNotExist(err) {
			t.Errorf("the stopped check's work directory still stands at the fixing attempt: %v", err)
		}
	}
	enqueue(t, h)

	// Act
	err := receiveWithin(t, admitAsync(h, context.Background()), "the merge ending")

	// Assert
	if err != nil {
		t.Fatalf("the merge failed: %v", err)
	}
	if facts, _ := h.o.Facts(theWorkspace); facts.State != StateMerged {
		t.Fatalf("the merge is %q (%s), want it merged", facts.State, facts.Detail)
	}
	want := []string{"the failed head's check ended: " + errHandoverUnwanted.Error(), "the fixing attempt", "the repaired head's check"}
	if !slices.Equal(events, want) {
		t.Fatalf("events = %q, want %q", events, want)
	}
	asked := h.handover.asked()
	if len(asked) != 2 || asked[0].WorkDir == asked[1].WorkDir {
		t.Fatalf("checks = %+v, want one for each head, each in its own directory", asked)
	}
	if got := len(h.recordsFor("info", opHandoverCheck, stoppedRecord)); got != 1 {
		t.Errorf("%d records of a stopped check, want one", got)
	}
}

// TestAMovedTargetGetsAHandoverCheckOfItsOwn covers a start-over: the verdict
// made on the tip the target left is never used for the new one, whether the
// suites run again or their pass stands.
func TestAMovedTargetGetsAHandoverCheckOfItsOwn(t *testing.T) {
	tests := []struct {
		name  string
		trees []string
		gates int
	}{
		{name: "the rebase gives a new tree, so the suites run again", trees: []string{"tree-one", "tree-two", "tree-two"}, gates: 2},
		{name: "the rebase gives the tree that passed, so the pass stands", trees: []string{"same-tree", "same-tree"}, gates: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			landing(h, 1)
			h.gatePasses("daemon")
			h.git.refSeqs["HEAD"] = []string{"old", "new", "new", "new"}
			h.git.treeSeq = tt.trees

			// Act
			admitted(t, h)

			// Assert
			if facts, _ := h.o.Facts(theWorkspace); facts.State != StateMerged {
				t.Fatalf("the merge is %q (%s), want it merged", facts.State, facts.Detail)
			}
			if len(h.runner.argv) != tt.gates {
				t.Fatalf("the gate ran %d times, want %d", len(h.runner.argv), tt.gates)
			}
			var tips []string
			for _, req := range h.handover.asked() {
				tips = append(tips, req.Tip)
			}
			if want := []string{"old", "new"}; !slices.Equal(tips, want) {
				t.Fatalf("checked against %v, want %v", tips, want)
			}
		})
	}
}

// TestAPassThatStandsIsStillRefusedByTheHandoverCheck covers the reused
// pass's own reading of the verdict: the new tip's build may refuse what the
// old one took.
func TestAPassThatStandsIsStillRefusedByTheHandoverCheck(t *testing.T) {
	// Arrange
	h := newHarness(t)
	landing(h, 1)
	h.git.refSeqs["HEAD"] = []string{"old", "new", "new", "new"}
	h.git.treeSeq = []string{"same-tree", "same-tree"}
	h.handover.during = func(_ context.Context, req handovercheck.Request) {
		if req.Tip == "new" {
			h.handover.answer(handovercheck.Verdict{Failed: "a workspace leads at most one space"}, nil)
		}
	}

	// Act
	admitted(t, h)

	// Assert
	facts, _ := h.o.Facts(theWorkspace)
	if facts.State != StateFailed || !strings.Contains(facts.Detail, "the handover check failed: a workspace leads at most one space") {
		t.Fatalf("the merge is %q (%s), want it refused by the check of the new tip", facts.State, facts.Detail)
	}
	if len(h.git.fastForwards) != 0 {
		t.Fatalf("fast-forwards = %v, want none", h.git.fastForwards)
	}
}

// TestAMergeTakenAwayEndsItsHandoverCheck covers a merge whose suites passed
// and that waits only for its check: the check ends with the merge, and what
// it answers when cut is no failure of the branch.
func TestAMergeTakenAwayEndsItsHandoverCheck(t *testing.T) {
	tests := []struct {
		name string
		take func(t *testing.T, h *harness)
		// queued is whether the merge is still in its line, to be resumed.
		queued int
	}{
		{name: "the daemon exits", queued: 1, take: func(_ *testing.T, h *harness) { h.o.Drain(context.Background()) }},
		{name: "the merge is evicted", take: func(t *testing.T, h *harness) {
			if err := h.o.Evict(context.Background(), theWorkspace); err != nil {
				t.Fatalf("Evict: %v", err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.emacsRepo()
			h.landsCleanly("abc123def4567")
			h.git.changed = []string{daemonChange}
			h.gatePasses("daemon")
			checkStarted, gatePassed := make(chan struct{}), make(chan struct{})
			aGateHeldOpen(h, checkStarted)
			h.git.onTreeOf = func() { close(gatePassed) }
			h.handover.answer(handovercheck.Verdict{}, errors.New("handovercheck: the check was cancelled"))
			h.handover.during = func(ctx context.Context, _ handovercheck.Request) {
				close(checkStarted)
				<-ctx.Done()
			}
			enqueue(t, h)
			done := admitAsync(h, context.Background())
			receiveWithin(t, gatePassed, "the gate passing")
			// The exit's own bound is no subject here.
			h.o.drainBound = waitBound

			// Act
			tt.take(t, h)
			_ = receiveWithin(t, done, "the merge ending")

			// Assert
			if _, err := os.Stat(h.handover.asked()[0].WorkDir); !os.IsNotExist(err) {
				t.Errorf("the check's work directory outlived the merge: %v", err)
			}
			if entries, _ := h.db.MergeQueue(context.Background(), h.repoKey()); len(entries) != tt.queued {
				t.Fatalf("queue = %+v, want %d entries", entries, tt.queued)
			}
			if len(h.git.fastForwards) != 0 {
				t.Fatalf("fast-forwards = %v, want none", h.git.fastForwards)
			}
			if errs := recordsAtLevel(h, "error"); len(errs) != 0 {
				t.Fatalf("errors = %+v, want none for a merge taken away", errs)
			}
			stopped := h.recordsFor("info", opHandoverCheck, stoppedRecord)
			if len(stopped) != 1 || !strings.Contains(fmt.Sprint(stopped[0].Context["error"]), "the check was cancelled") {
				t.Fatalf("records = %+v, want the check stopped with how it ended", stopped)
			}
		})
	}
}

// aDeadChecksWork makes the work directory a daemon killed in a handover check
// of KEY left, with a file in it.
func aDeadChecksWork(t *testing.T, h *harness, key string) string {
	t.Helper()
	work := strings.Replace(handoverWorkPattern(h.stateDir, key), "*", "thehead", 1)
	if err := os.MkdirAll(filepath.Join(work, "gotmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	return work
}

// unremovable makes a directory under DIR whose entry cannot be removed until
// the test ends.
func unremovable(t *testing.T, dir string) {
	stuck := filepath.Join(dir, "stuck")
	if err := os.MkdirAll(filepath.Join(stuck, "file"), 0o755); err != nil {
		t.Error(err)
	}
	if err := os.Chmod(stuck, 0o500); err != nil {
		t.Error(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stuck, 0o755) })
}

// checkOf runs the handover check of the lease "lease" to its end.
func checkOf(h *harness) (handovercheck.Verdict, error) {
	log := h.o.log(context.Background(), theWorkspace)
	return h.o.runHandoverCheck(context.Background(), log, "lease", h.sourceD, "thetip", HandoverLogPath(h.stateDir, "lease", "thehead"))
}

// TestAHandoverCheckStartsInADirectoryOfItsOwn covers the check of a head
// whose earlier check a dead daemon left half done: that one's directory goes,
// and nothing of it is used.
func TestAHandoverCheckStartsInADirectoryOfItsOwn(t *testing.T) {
	// Arrange
	h := newHarness(t)
	dead := aDeadChecksWork(t, h, "lease")
	another := aDeadChecksWork(t, h, "other")
	var found []os.DirEntry
	var readErr error
	h.handover.during = func(_ context.Context, req handovercheck.Request) { found, readErr = os.ReadDir(req.WorkDir) }

	// Act
	_, err := checkOf(h)

	// Assert
	if err != nil || readErr != nil || len(found) != 0 {
		t.Fatalf("the check began with %v (%v), %v; want an empty directory", found, readErr, err)
	}
	if work := h.handover.asked()[0].WorkDir; work == dead {
		t.Fatalf("the check worked in %s, the dead check's directory", work)
	}
	if _, err := os.Stat(dead); !os.IsNotExist(err) {
		t.Errorf("the dead check's directory still stands: %v", err)
	}
	if _, err := os.Stat(another); err != nil {
		t.Errorf("another merge's directory is gone: %v", err)
	}
}

// TestADeadChecksDirectoryThatWillNotGoStopsNoCheck covers a dead daemon's
// build still writing: its directory is recorded and left, and the check runs.
func TestADeadChecksDirectoryThatWillNotGoStopsNoCheck(t *testing.T) {
	// Arrange
	h := newHarness(t)
	dead := aDeadChecksWork(t, h, "lease")
	unremovable(t, dead)

	// Act
	_, err := checkOf(h)

	// Assert
	if err != nil || len(h.handover.asked()) != 1 {
		t.Fatalf("runHandoverCheck = %v after %d checks, want the check run", err, len(h.handover.asked()))
	}
	records := h.recordsFor("error", opHandoverCheck, "could not remove the work directory of a dead handover check")
	if len(records) != 1 || records[0].Context["work_dir"] != dead || records[0].Context["error"] == nil {
		t.Fatalf("records = %+v, want the directory and why at ERROR", h.logs.Records())
	}
}

// TestACheckWithNowhereToWorkIsItsOwnFailure covers a logs directory that
// cannot be made.
func TestACheckWithNowhereToWorkIsItsOwnFailure(t *testing.T) {
	// Arrange
	h := newHarness(t)
	if err := os.WriteFile(LogsDir(h.stateDir), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := checkOf(h)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "make the directory of its work directory") || len(h.handover.asked()) != 0 {
		t.Fatalf("runHandoverCheck = %v after %d checks, want it refused before the check", err, len(h.handover.asked()))
	}
}

// TestAStoppedCheckThatLeavesProcessesIsRecordedAtError covers a check nobody
// reads whose processes could not be killed.
func TestAStoppedCheckThatLeavesProcessesIsRecordedAtError(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.git.changed = []string{daemonChange}
	h.handover.answer(handovercheck.Verdict{}, fmt.Errorf("cancelled; %w", &handovercheck.UnkilledError{Err: errors.New("list the group: operation not permitted")}))
	ready := make(chan struct{})
	h.handover.during = func(context.Context, handovercheck.Request) { close(ready) }
	check := h.o.startHandoverCheck(context.Background(), h.o.log(context.Background(), theWorkspace), "lease", h.sourceD, "thetip", "thehead", h.script, "ws-one")
	receiveWithin(t, ready, "the check starting")

	// Act
	check.stop()

	// Assert
	records := h.recordsFor("error", opHandoverCheck, "a stopped handover check left processes it could not kill")
	if len(records) != 1 || records[0].Context["error"] != "list the group: operation not permitted" {
		t.Fatalf("records = %+v, want the failed kill at ERROR", h.logs.Records())
	}
}

// TestAStoppedCheckThatLeavesItsWorkDirectoryIsRecordedAtError covers the one
// failure of a check nobody reads that is still a fault: files left behind.
func TestAStoppedCheckThatLeavesItsWorkDirectoryIsRecordedAtError(t *testing.T) {
	// Arrange: the check fills its directory with one that cannot be emptied.
	h := newHarness(t)
	h.git.changed = []string{daemonChange}
	ready := make(chan struct{})
	h.handover.during = func(ctx context.Context, req handovercheck.Request) {
		defer close(ready)
		unremovable(t, req.WorkDir)
	}
	log := h.o.log(context.Background(), theWorkspace)
	check := h.o.startHandoverCheck(context.Background(), log, "lease", h.sourceD, "thetip", "thehead", h.script, "ws-one")
	receiveWithin(t, ready, "the check filling its directory")

	// Act
	check.stop()

	// Assert
	records := h.recordsFor("error", opHandoverCheck, "a stopped handover check left its work directory behind")
	if len(records) != 1 || records[0].Context["work_dir"] != h.handover.asked()[0].WorkDir || records[0].Context["error"] == nil {
		t.Fatalf("records = %+v, want the directory and why at ERROR", h.logs.Records())
	}
}

// TestStoppingACheckWhoseVerdictWasReadRecordsNothingMore covers the deferred
// stop of every check that was awaited.
func TestStoppingACheckWhoseVerdictWasReadRecordsNothingMore(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.git.changed = []string{daemonChange}
	check := h.o.startHandoverCheck(context.Background(), h.o.log(context.Background(), theWorkspace), "lease", h.sourceD, "thetip", "thehead", h.script, "ws-one")
	if _, err := check.await(context.Background()); err != nil {
		t.Fatalf("await: %v", err)
	}
	before := len(h.logs.Records())

	// Act
	check.stop()

	// Assert
	if after := h.logs.Records(); len(after) != before {
		t.Fatalf("records = %+v, want none after the %d of the read verdict", after, before)
	}
}

func TestTheOrchestratorNeedsAHandoverCheck(t *testing.T) {
	// Arrange
	h := newHarness(t)
	deps := h.deps()
	deps.HandoverCheck = nil

	// Act
	_, err := newOrchestrator(deps)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "HandoverCheck") {
		t.Fatalf("newOrchestrator without a handover check = %v, want it refused", err)
	}
}

func TestARemediationWhoseHandoverCheckCouldNotRunIsNotLanded(t *testing.T) {
	// Arrange
	h := finishing(t)
	h.git.mu.Lock()
	h.git.changed = []string{daemonChange}
	h.git.mu.Unlock()
	h.handover.answer(handovercheck.Verdict{}, errors.New("archive the tip: not a tree"))

	// Act
	err := h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch)

	// Assert: the step fails as any step that could not run does, and
	// nothing lands.
	if err != nil {
		t.Fatalf("FinishRemediation: %v", err)
	}
	rec, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: opRemediationFinish, Message: stepFailedRecord})
	if !ok || !strings.Contains(fmt.Sprint(rec.Context), "the handover check could not run: archive the tip") {
		t.Fatalf("records = %v, want the failed step naming the unrun check", h.logs.Records())
	}
	if len(h.recordsFor("error", opHandoverCheck, "the handover check could not run; the landing fails")) != 1 {
		t.Errorf("no error record of the unrun check")
	}
	if len(h.hooks.runs) != 0 || h.rollout.fired != 0 {
		t.Fatalf("landing runs %+v, rollouts %d; want nothing landed", h.hooks.runs, h.rollout.fired)
	}
}

// TestAStoppedCheckWhoseSelectionCouldNotBeReadSaysWhy covers a check nobody
// reads whose tree could not say whether it applies.
func TestAStoppedCheckWhoseSelectionCouldNotBeReadSaysWhy(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.git.changed = []string{daemonChange}
	h.selector.run = &scriptrunner.Run{ExitCode: 1, Output: "does not compile"}
	check := h.o.startHandoverCheck(context.Background(), h.o.log(context.Background(), theWorkspace), "lease", h.sourceD, "thetip", "thehead", h.script, "ws-one")
	receiveWithin(t, check.ended, "the check ending")

	// Act
	check.stop()

	// Assert
	stopped := h.recordsFor("info", opHandoverCheck, stoppedRecord)
	if len(stopped) != 1 || !strings.Contains(fmt.Sprint(stopped[0].Context["error"]), "does not compile") {
		t.Fatalf("records = %+v, want the check stopped with why its selection could not be read", h.logs.Records())
	}
	if len(h.handover.asked()) != 0 {
		t.Fatalf("checks = %+v, want none", h.handover.asked())
	}
}

// TestARemediationsHandoverCheckCutByTheDaemonsExitIsLeftForTheNextDaemon
// covers the exit in the check that follows a remediation's passed gate: it is
// a cut, never a failed step sent back to the lead.
func TestARemediationsHandoverCheckCutByTheDaemonsExitIsLeftForTheNextDaemon(t *testing.T) {
	// Arrange: the check ends only by the exit.
	h := finishing(t)
	f, err := h.db.BeginRemediationFinish(context.Background(), wsm.RemediationFinish{Workspace: "ws-fixer", Repo: deployCheckKey(h), StartedAt: deployStarted, Version: aRemediationPatch})
	if err != nil {
		t.Fatal(err)
	}
	h.git.mu.Lock()
	h.git.changed = []string{daemonChange}
	h.git.mu.Unlock()
	h.handover.answer(handovercheck.Verdict{}, errors.New("handovercheck: the check was cancelled"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.handover.during = func(ctx context.Context, _ handovercheck.Request) {
		cancel()
		<-ctx.Done()
	}

	// Act
	h.o.runRemediationFinish(ctx, f)

	// Assert
	if got := finishOf(t, h); got == nil || got.Step != wsm.RemediationGating || got.GateRounds != 0 {
		t.Fatalf("finish %+v, want it still gating for the next daemon", got)
	}
	if len(h.recordsFor("info", opDeployCheck, "the deploy check was cut by the daemon's exit; the next boot's pass runs it again")) != 1 {
		t.Fatalf("records = %+v, want the cut at INFO", h.logs.Records())
	}
	if errs := recordsAtLevel(h, "error"); len(errs) != 0 {
		t.Fatalf("errors = %+v, want none for a cut", errs)
	}
}
