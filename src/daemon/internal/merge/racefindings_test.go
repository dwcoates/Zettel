package merge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protodelim"

	"zettel/daemon/internal/promptapi"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/mergestate"
	conversationv1 "zettel/proto/conversation/v1"
	testrunv1 "zettel/proto/testrun/v1"
	zettelv1 "zettel/proto/zettel/v1"
)

// unit is a unit verdict of SUITE whose unit and tests are under DIGEST (""
// for none) with TESTS, each "name" passed or "!name" failed; a unit with a
// failed test failed, its output tail TAIL.
func unit(suite, digest, tail string, tests ...string) *testrunv1.TestRunUnitEnded {
	return batchUnit(suite, digest, digest, tail, tests...)
}

// batchUnit is unit with the unit under UNITDIGEST and its tests under
// TESTDIGEST, as a batch's digest covers every file it ran and each test is
// under its file's own ("" for none).
func batchUnit(suite, unitDigest, testDigest, tail string, tests ...string) *testrunv1.TestRunUnitEnded {
	u := &testrunv1.TestRunUnitEnded{UnitId: suite + ":x#00", Suite: suite}
	if unitDigest != "" {
		u.InputsDigest = &unitDigest
	}
	failed := false
	for _, name := range tests {
		r := &testrunv1.TestRunTestResult{Name: strings.TrimPrefix(name, "!")}
		if testDigest != "" {
			r.InputsDigest = &testDigest
		}
		if strings.HasPrefix(name, "!") {
			failed = true
			r.Outcome = &testrunv1.TestRunTestResult_Failed{Failed: &testrunv1.TestRunTestFailed{}}
		} else {
			r.Outcome = &testrunv1.TestRunTestResult_Passed{Passed: &testrunv1.TestRunTestPassed{}}
		}
		u.Tests = append(u.Tests, r)
	}
	if failed {
		u.Verdict = &testrunv1.TestRunUnitEnded_Failed{Failed: &testrunv1.TestRunUnitFailed{ExitCode: 1, OutputTail: tail}}
	} else {
		u.Verdict = &testrunv1.TestRunUnitEnded_Passed{Passed: &testrunv1.TestRunUnitPassed{}}
	}
	return u
}

var racyRef = deploystate.RaceFindingRef{Suite: "daemon", Test: "TestRacy"}

func TestTestOutcomesReadsEachTestUnderItsOwnDigest(t *testing.T) {
	tests := []struct {
		name       string
		units      []*testrunv1.TestRunUnitEnded
		wantFailed []string
		wantPassed []string
	}{
		{name: "a failed and a passed test under the unit's digest",
			units:      []*testrunv1.TestRunUnitEnded{unit("daemon", "d1", "boom", "!TestA", "TestB")},
			wantFailed: []string{"daemon/TestA@d1:boom"}, wantPassed: []string{"daemon/TestB@d1"}},
		{name: "a unit with no digest proves nothing",
			units: []*testrunv1.TestRunUnitEnded{unit("daemon", "", "boom", "!TestA", "TestB")}},
		{name: "a batch's tests are under their file's digest, never the batch's",
			units:      []*testrunv1.TestRunUnitEnded{batchUnit("shim", "batch", "file", "boom", "!a.test.ts > x", "a.test.ts > y")},
			wantFailed: []string{"shim/a.test.ts > x@file:boom"}, wantPassed: []string{"shim/a.test.ts > y@file"}},
		{name: "a test carrying only its unit's digest proves nothing",
			units: []*testrunv1.TestRunUnitEnded{batchUnit("daemon", "d1", "", "boom", "!TestA", "TestB")}},
		{name: "a subtest's failure fails its top-level test",
			units:      []*testrunv1.TestRunUnitEnded{unit("daemon", "d1", "boom", "!TestA/case_one")},
			wantFailed: []string{"daemon/TestA@d1:boom"}},
		{name: "a test is no pass while one of its subtests failed",
			units:      []*testrunv1.TestRunUnitEnded{unit("daemon", "d1", "boom", "TestA/case_one", "!TestA/case_two")},
			wantFailed: []string{"daemon/TestA@d1:boom"}},
		{name: "a test passed in two units of one digest is one pass",
			units:      []*testrunv1.TestRunUnitEnded{unit("e2e", "d1", "", "TestLanding/a"), unit("e2e", "d1", "", "TestLanding/b")},
			wantPassed: []string{"e2e/TestLanding@d1"}},
		{name: "a vitest name keeps its slashes",
			units:      []*testrunv1.TestRunUnitEnded{unit("webapp", "d1", "", "test/a.test.ts > a / b")},
			wantPassed: []string{"webapp/test/a.test.ts > a / b@d1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			failed, passed := TestOutcomes(tt.units)

			// Assert
			var gotFailed, gotPassed []string
			for _, f := range failed {
				gotFailed = append(gotFailed, f.ref.String()+"@"+f.digest+":"+f.failure)
			}
			for _, p := range passed {
				gotPassed = append(gotPassed, p.Ref.String()+"@"+p.InputsDigest)
			}
			if !slices.Equal(gotFailed, tt.wantFailed) || !slices.Equal(gotPassed, tt.wantPassed) {
				t.Fatalf("failed %v passed %v, want %v and %v", gotFailed, gotPassed, tt.wantFailed, tt.wantPassed)
			}
		})
	}
}

// writeEvents writes UNITS to a run's events file under T's temp dir.
func writeEvents(t *testing.T, units ...*testrunv1.TestRunUnitEnded) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "x-tests-1-events.log")
	if err := writeRunEvents([]string{"env", testEventsFileEnv + "=" + path}, units); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadRunEvents(t *testing.T) {
	tests := []struct {
		name      string
		path      func(t *testing.T) string
		wantUnits int
		wantErr   string
	}{
		{name: "every unit verdict is read, and no other event",
			path: func(t *testing.T) string {
				path := writeEvents(t, unit("daemon", "d1", "", "TestA"), unit("e2e", "d2", "", "TestB"))
				file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer file.Close()
				if _, err := protodelim.MarshalTo(file, &testrunv1.TestRunEvent{Event: &testrunv1.TestRunEvent_Ended{Ended: &testrunv1.TestRunEnded{}}}); err != nil {
					t.Fatal(err)
				}
				return path
			},
			wantUnits: 2},
		{name: "a missing file is an error",
			path:    func(t *testing.T) string { return filepath.Join(t.TempDir(), "none") },
			wantErr: "open the run's events"},
		{name: "a file that is no event stream is an error",
			path: func(t *testing.T) string {
				path := filepath.Join(t.TempDir(), "bad")
				if err := os.WriteFile(path, []byte{0xff, 0xff, 0xff, 0xff, 0x0f}, 0o644); err != nil {
					t.Fatal(err)
				}
				return path
			},
			wantErr: "read the run's events"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := ReadRunEvents(tt.path(t))

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ReadRunEvents = %v, want an error naming %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || len(got) != tt.wantUnits {
				t.Fatalf("ReadRunEvents = (%d units, %v), want %d", len(got), err, tt.wantUnits)
			}
		})
	}
}

func TestTheGateHandsTheRunnerAnEventsFileBesideItsLog(t *testing.T) {
	// Arrange
	h := newHarness(t)
	landing(h, 1)

	// Act
	admitted(t, h)

	// Assert
	var events string
	for _, arg := range h.runner.argv[0] {
		if path, ok := strings.CutPrefix(arg, testEventsFileEnv+"="); ok {
			events = path
		}
	}
	if !strings.HasSuffix(events, "-tests-1-events.log") || filepath.Dir(events) != LogsDir(h.stateDir) {
		t.Fatalf("gate argv = %v, want the events file beside the gate's log in its environment", h.runner.argv[0])
	}
	if !IsLog(filepath.Base(events)) {
		t.Fatalf("%s is no log the retention pass keeps and prunes", events)
	}
}

func TestAGateFailureThatPassesInTheRepairsRerunIsARaceAndTheSuitesRunAgain(t *testing.T) {
	// Arrange: the gate fails TestRacy under d1; the repair's rerun passes it
	// under d1 and commits nothing; the next gate passes.
	h := newHarness(t)
	namedRepository(h, "zettel")
	landing(h, 1)
	h.runner.runs = []scriptedRun{
		{Output: "[zettel-tests] ERROR: daemon failed after 4s with exit code 1\n", Code: 1, Units: []*testrunv1.TestRunUnitEnded{unit("daemon", "d1", "racy_test.go:9: lost the race", "!TestRacy")}},
		{Output: "[zettel-tests] daemon: passed in 3s\n"},
	}
	h.git.fixesCommitNothing = true
	h.queue.onSubmit = func(sub promptapi.Submission) {
		if sub.Origin == conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_TEST_REPAIR {
			h.o.promoteRaces(context.Background(), h.repoKey(), []deploystate.TestPass{{Ref: racyRef, InputsDigest: "d1"}}, nil)
		}
	}

	// Act
	admitted(t, h)

	// Assert
	if got := h.footer.last().State; got != StateMerged {
		t.Fatalf("state = %q, want merged after the suites ran again", got)
	}
	findings, err := h.db.RaceFindings(context.Background(), h.repoKey())
	if err != nil || len(findings) != 1 || findings[0].Ref != racyRef || len(findings[0].Merges) != 1 || !strings.Contains(findings[0].Failure, "lost the race") {
		t.Fatalf("findings = (%+v, %v), want TestRacy found in the merge with its failure", findings, err)
	}
	if !slices.Contains(h.meter.recordedFor("zettel"), "race_finding:new") {
		t.Fatalf("metrics %v, want the new finding counted for Zettel", h.meter.byRepository)
	}
	if got := h.recordsFor("info", "daemon.merge.fixes", "the fixing attempt committed nothing, but every test the gate failed passed on its inputs and is a race finding the merge queue lead owns; the suites run again"); len(got) != 1 {
		t.Fatalf("records %+v, want the rerun of the suites recorded once", got)
	}
}

func TestAFixThatCommitsNothingFailsTheMergeWhileAFailureIsNoRace(t *testing.T) {
	tests := []struct {
		name  string
		units []*testrunv1.TestRunUnitEnded
	}{
		{name: "a failure no pass promoted", units: []*testrunv1.TestRunUnitEnded{unit("daemon", "d1", "boom", "!TestRacy")}},
		{name: "a failed unit with no digest", units: []*testrunv1.TestRunUnitEnded{unit("daemon", "", "boom", "!TestRacy")}},
		{name: "a failed test carrying only its unit's digest", units: []*testrunv1.TestRunUnitEnded{batchUnit("daemon", "d1", "", "boom", "!TestRacy")}},
		{name: "a failed unit naming no test", units: []*testrunv1.TestRunUnitEnded{{UnitId: "daemon:build", Suite: "daemon", InputsDigest: ptrTo("d1"),
			Verdict: &testrunv1.TestRunUnitEnded_Failed{Failed: &testrunv1.TestRunUnitFailed{ExitCode: 2}}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			landing(h, 1)
			h.runner.runs = []scriptedRun{
				{Output: "[zettel-tests] ERROR: daemon failed after 4s with exit code 1\n", Code: 1, Units: tt.units},
				{Output: "[zettel-tests] daemon: passed in 3s\n"},
			}
			h.git.fixesCommitNothing = true

			// Act
			admitted(t, h)

			// Assert
			if got := h.footer.last(); got.State != StateFailed || !strings.Contains(got.Detail, "committed nothing") {
				t.Fatalf("facts = %+v, want the merge failed for a fix that committed nothing", got)
			}
		})
	}
}

// ptrTo is a pointer to S.
func ptrTo(s string) *string { return &s }

func TestAPassingGatePromotesAnEarlierGatesFailure(t *testing.T) {
	// Arrange: another merge's gate failed TestRacy under d1.
	h := newHarness(t)
	landing(h, 1)
	ctx := context.Background()
	if err := h.db.RecordGateFailures(ctx, h.repoKey(), []deploystate.GateTestFailure{{Ref: racyRef, InputsDigest: "d1", Merge: "other-merge", GateBegunAt: time.Unix(1, 0), Failure: "boom"}}); err != nil {
		t.Fatal(err)
	}
	h.runner.runs = []scriptedRun{{Output: "[zettel-tests] daemon: passed in 3s\n", Units: []*testrunv1.TestRunUnitEnded{unit("daemon", "d1", "", "TestRacy")}}}

	// Act
	admitted(t, h)

	// Assert
	findings, err := h.db.RaceFindings(ctx, h.repoKey())
	if err != nil || len(findings) != 1 || !slices.Equal(findings[0].Merges, []string{"other-merge"}) {
		t.Fatalf("findings = (%+v, %v), want the other merge's failure found a race", findings, err)
	}
	logged := h.recordsFor("info", opRaceFinding, "a test that failed in a merge gate passed on the same inputs: its failure is a race, handed to the merge queue lead's next check")
	if len(logged) != 1 || logged[0].Context["finding"] != "daemon/TestRacy" || logged[0].Context["event"] != RaceFindingNew {
		t.Fatalf("records %+v, want the finding recorded once", logged)
	}
}

// TestAGatesFailureIsDatedByTheGatesStart covers both gates: a fix that
// deploys while a gate runs is one the gate's code lacks, so the gate's
// failure is dated before it.
func TestAGatesFailureIsDatedByTheGatesStart(t *testing.T) {
	tests := []struct {
		name    string
		harness func(t *testing.T) *harness
		repo    func(h *harness) mergestate.RepoKey
		act     func(t *testing.T, h *harness)
	}{
		{name: "a merge's gate",
			harness: func(t *testing.T) *harness {
				h := newHarness(t)
				landing(h, 1)
				h.git.fixesCommitNothing = true
				return h
			},
			repo: func(h *harness) mergestate.RepoKey { return h.repoKey() },
			act:  func(t *testing.T, h *harness) { admitted(t, h) }},
		{name: "a remediation's gate",
			harness: finishing,
			repo:    deployCheckKey,
			act: func(t *testing.T, h *harness) {
				if err := h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch); err != nil {
					t.Fatalf("FinishRemediation: %v", err)
				}
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := tt.harness(t)
			h.runner.runs = []scriptedRun{{Output: "[zettel-tests] ERROR: daemon failed after 4s with exit code 1\n", Code: 1,
				Units: []*testrunv1.TestRunUnitEnded{unit("daemon", "d1", "racy_test.go:9: lost the race", "!TestRacy")}}}
			var during time.Time
			h.runner.before = func() {
				if during.IsZero() {
					during = h.clock()
				}
			}

			// Act
			tt.act(t, h)

			// Assert
			got, err := h.db.PromoteRaces(context.Background(), tt.repo(h), []deploystate.TestPass{{Ref: racyRef, InputsDigest: "d1"}})
			if err != nil || len(got.Promoted) != 1 {
				t.Fatalf("PromoteRaces = (%+v, %v), want the gate's failure kept", got, err)
			}
			if begun := got.Promoted[0].Finding.LastSeen; during.IsZero() || !begun.Before(during) {
				t.Fatalf("the failure is dated %v, want before %v, when its gate was running", begun, during)
			}
		})
	}
}

func TestAFailureOlderThanItsRacesFixIsRecordedAsFixed(t *testing.T) {
	// Arrange: the race is found and fixed, and a gate begun before the fix's
	// deploy failed the test too.
	h := newHarness(t)
	ctx := context.Background()
	repo := deployCheckKey(h)
	foundRace(t, h)
	if err := h.db.CloseRaceFindings(ctx, repo, []deploystate.RaceFindingRef{racyRef}, time.Unix(100, 0)); err != nil {
		t.Fatal(err)
	}
	if err := h.db.RecordGateFailures(ctx, repo, []deploystate.GateTestFailure{{Ref: racyRef, InputsDigest: "d2", Merge: "merge-b", GateBegunAt: time.Unix(99, 0)}}); err != nil {
		t.Fatal(err)
	}

	// Act
	h.o.promoteRaces(ctx, repo, []deploystate.TestPass{{Ref: racyRef, InputsDigest: "d2"}}, nil)

	// Assert
	fixed := h.recordsFor("info", opRaceFinding, "a test that failed in a merge gate begun before its race's fix deployed passed on the same inputs: the race stays fixed")
	handed := h.recordsFor("info", opRaceFinding, "a test that failed in a merge gate passed on the same inputs: its failure is a race, handed to the merge queue lead's next check")
	if len(fixed) != 1 || fixed[0].Context["event"] != RaceFindingRecurred || fixed[0].Context["fixed_at"] == nil || len(handed) != 0 {
		t.Fatalf("records fixed %+v, handed %+v; want the race recorded as staying fixed", fixed, handed)
	}
}

func TestAGatesUnreadableResultsAreRecordedByWhyTheyCannotBeRead(t *testing.T) {
	tests := []struct {
		name    string
		path    func(t *testing.T) string
		level   string
		message string
	}{
		{name: "a script that wrote no results proves nothing, at INFO",
			path:  func(t *testing.T) string { return filepath.Join(t.TempDir(), "gone") },
			level: "info", message: "the gate's script wrote no test results; its failures are no race candidates and its passes promote none"},
		{name: "results that do not decode are an ERROR",
			path: func(t *testing.T) string {
				path := filepath.Join(t.TempDir(), "bad")
				if err := os.WriteFile(path, []byte{0xff, 0xff, 0xff, 0xff, 0x0f}, 0o644); err != nil {
					t.Fatal(err)
				}
				return path
			},
			level: "error", message: "could not read the gate's test results; its failures are no race candidates and its passes promote none"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)

			// Act
			h.o.observeGateRaces(context.Background(), h.repoKey(), "m", tt.path(t), "/archive", time.Unix(1, 0))

			// Assert
			logged := h.recordsFor(tt.level, opRaceFinding, tt.message)
			if len(logged) != 1 || logged[0].Context["merge"] != "m" {
				t.Fatalf("records %+v, want one %s record naming the merge", logged, tt.level)
			}
		})
	}
}

func TestAWorkspacesRunPromotesItsRepositorysCandidates(t *testing.T) {
	const (
		unresolved   = "could not resolve the repository of a workspace's test run; its passes promote no race candidate"
		unresolvedAt = "a workspace's test run was read for races as the daemon exited; its passes promote no race candidate"
		unpromoted   = "could not promote the gate failures the run's passes match; they wait for the next pass"
		unpromotedAt = "the daemon exited while the run's passes promoted the gate failures they match; they wait for the next pass"
	)
	tests := []struct {
		name         string
		commonDirErr error
		promoteErr   error
		// exited ends the observation's context, as the daemon's exit does.
		exited       bool
		wantFindings int
		wantLevel    string
		wantMessage  string
	}{
		{name: "a pass on the failure's digest is a race", wantFindings: 1},
		{name: "a repository that cannot be resolved promotes nothing, at ERROR", commonDirErr: errors.New("not a repository"),
			wantLevel: "error", wantMessage: unresolved},
		{name: "a lookup the daemon's exit cut promotes nothing, at INFO", commonDirErr: fmt.Errorf("git rev-parse was cancelled: %w", context.Canceled), exited: true,
			wantLevel: "info", wantMessage: unresolvedAt},
		{name: "a cancellation the observation's context did not make is a failure, at ERROR", commonDirErr: fmt.Errorf("git rev-parse was cancelled: %w", context.Canceled),
			wantLevel: "error", wantMessage: unresolved},
		{name: "a promotion that fails promotes nothing, at ERROR", promoteErr: errors.New("database is locked"),
			wantLevel: "error", wantMessage: unpromoted},
		{name: "a promotion the daemon's exit cut promotes nothing, at INFO", promoteErr: fmt.Errorf("wsm: promote: %w", context.Canceled), exited: true,
			wantLevel: "info", wantMessage: unpromotedAt},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			repo := mergestate.RepoKey(h.targetD + "/.git")
			if err := h.db.RecordGateFailures(context.Background(), repo, []deploystate.GateTestFailure{{Ref: racyRef, InputsDigest: "d1", Merge: "m", GateBegunAt: time.Unix(1, 0)}}); err != nil {
				t.Fatal(err)
			}
			h.git.commonDirErr = tt.commonDirErr
			h.db.promoteRacesErr = tt.promoteErr
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.exited {
				cancel()
			}

			// Act
			h.o.ObserveTestRun(ctx, h.targetD, "ws-a", []*testrunv1.TestRunUnitEnded{unit("daemon", "d1", "", "TestRacy")})

			// Assert
			findings, err := h.db.RaceFindings(context.Background(), repo)
			if err != nil || len(findings) != tt.wantFindings {
				t.Fatalf("findings = (%+v, %v), want %d", findings, err, tt.wantFindings)
			}
			for _, level := range []string{"info", "error"} {
				for _, message := range []string{unresolved, unresolvedAt, unpromoted, unpromotedAt} {
					want := level == tt.wantLevel && message == tt.wantMessage
					logged := h.recordsFor(level, opRaceFinding, message)
					if (len(logged) == 1) != want || want && logged[0].Context["dir"] != h.targetD {
						t.Fatalf("%s records %q = %+v, want recorded naming the run's worktree: %v", level, message, logged, want)
					}
				}
			}
		})
	}
}

func TestATargetedRerunOfAGatesBatchedTestProvesItsRace(t *testing.T) {
	// Arrange: the gate ran the file in a batch of many files and failed the
	// test; the remediation reran that one test alone, so its batch's digest
	// differs, and the file's own does not (2026-11-25, prod-mediator-children).
	h := newHarness(t)
	ctx := context.Background()
	repo := mergestate.RepoKey(h.targetD + "/.git")
	name := "test/engine/session.test.ts > the retry label > never gives a start longer than the init bound"
	events := writeEvents(t, batchUnit("shim", "batch-of-28", "session-file", "boom", "!"+name))
	h.o.observeGateRaces(ctx, repo, "prod-mediator-children", events, "/archive", time.Unix(1, 0))

	// Act
	h.o.ObserveTestRun(ctx, h.targetD, "ws-a", []*testrunv1.TestRunUnitEnded{batchUnit("shim", "batch-of-1", "session-file", "", name)})

	// Assert
	findings, err := h.db.RaceFindings(ctx, repo)
	if err != nil || len(findings) != 1 || findings[0].Ref.Test != name || !slices.Equal(findings[0].Merges, []string{"prod-mediator-children"}) {
		t.Fatalf("findings = (%+v, %v), want the batched test's race found from its targeted rerun", findings, err)
	}
}

func TestAPassMatchingNoCandidateOfItsTestIsRecordedOnlyForAWorkspacesRun(t *testing.T) {
	const message = "a workspace's run passed a test that failed in a merge gate, but on other inputs than every failure of it: no race is proven"
	tests := []struct {
		name    string
		observe func(h *harness, repo mergestate.RepoKey, t *testing.T)
		want    bool
	}{
		{name: "a workspace's pass on other inputs is recorded with the candidates' digests and merges", want: true,
			observe: func(h *harness, _ mergestate.RepoKey, _ *testing.T) {
				h.o.ObserveTestRun(context.Background(), h.targetD, "ws-a", []*testrunv1.TestRunUnitEnded{unit("daemon", "d2", "", "TestRacy")})
			}},
		{name: "a gate's pass on other inputs is the course of a fix and is not",
			observe: func(h *harness, repo mergestate.RepoKey, t *testing.T) {
				h.o.observeGateRaces(context.Background(), repo, "next", writeEvents(t, unit("daemon", "d2", "", "TestRacy")), "/archive", time.Unix(2, 0))
			}},
		{name: "a workspace's pass of a test with no candidate is not",
			observe: func(h *harness, _ mergestate.RepoKey, _ *testing.T) {
				h.o.ObserveTestRun(context.Background(), h.targetD, "ws-a", []*testrunv1.TestRunUnitEnded{unit("daemon", "d2", "", "TestCalm")})
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			repo := mergestate.RepoKey(h.targetD + "/.git")
			if err := h.db.RecordGateFailures(context.Background(), repo, []deploystate.GateTestFailure{{Ref: racyRef, InputsDigest: "d1", Merge: "m", GateBegunAt: time.Unix(1, 0)}}); err != nil {
				t.Fatal(err)
			}

			// Act
			tt.observe(h, repo, t)

			// Assert
			logged := h.recordsFor("info", opRaceFinding, message)
			if !tt.want {
				if len(logged) != 0 {
					t.Fatalf("records %+v, want none", logged)
				}
				return
			}
			if len(logged) != 1 {
				t.Fatalf("records %+v, want the unmatched pass recorded once", logged)
			}
			c := logged[0].Context
			if c["test"] != "daemon/TestRacy" || c["inputs_digest"] != "d2" || c["candidate_digests"] != "d1" || c["merges"] != "m" || c["run_workspace"] != "ws-a" || c["repo"] != string(repo) {
				t.Fatalf("record context %v, want the test, its digest, the candidates' digests and merges, the workspace and the repository", c)
			}
		})
	}
}

// foundRace records racyRef as a race finding of the checked repository.
func foundRace(t *testing.T, h *harness) {
	t.Helper()
	ctx := context.Background()
	if err := h.db.RecordGateFailures(ctx, deployCheckKey(h), []deploystate.GateTestFailure{{Ref: racyRef, InputsDigest: "d1", Merge: "merge-a", GateBegunAt: time.Unix(1, 0), Failure: "racy_test.go:9: lost the race", Artifacts: "/archive/a"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.PromoteRaces(ctx, deployCheckKey(h), []deploystate.TestPass{{Ref: racyRef, InputsDigest: "d1"}}); err != nil {
		t.Fatal(err)
	}
}

func TestAnOpenRaceFindingIsPutToTheLeadWhateverTheWindowHolds(t *testing.T) {
	// Arrange: a quiet window, and an open race.
	h := checked(t)
	owe(t, h)
	foundRace(t, h)

	// Act
	h.o.Check(context.Background())

	// Assert
	if owedCheck(t, h) == nil {
		t.Fatal("the check was released, want it held for the lead")
	}
	var races string
	for _, values := range h.briefValues {
		if told, ok := values["race_findings"]; ok {
			races = told
		}
	}
	if !strings.Contains(races, "suite `daemon`, test `TestRacy`") || !strings.Contains(races, "merge-a") || !strings.Contains(races, "lost the race") || !strings.Contains(races, "/archive/a") {
		t.Fatalf("race_findings = %q, want the open race with its merge, failure and artifacts", races)
	}
}

func TestADispatchNamingARaceFindingTakesItOn(t *testing.T) {
	// Arrange
	h := checked(t)
	owe(t, h)
	withLead(t, h)
	foundRace(t, h)

	// Act
	err := dispatched(h, Decision{Problems: []DeployProblem{{Statement: "TestRacy races", Evidence: []string{"lost the race"}, RaceFindings: []deploystate.RaceFindingRef{racyRef}}}})

	// Assert
	findings, readErr := h.db.RaceFindings(context.Background(), deployCheckKey(h))
	if err != nil || readErr != nil || len(findings) != 1 || findings[0].Open() {
		t.Fatalf("dispatch = %v, findings (%+v, %v); want the race taken on", err, findings, readErr)
	}
	if got := RenderRaceFindings(findings); !strings.Contains(got, "At work") || strings.Contains(got, "Open,") {
		t.Fatalf("the next brief's races = %q, want it at work and not open", got)
	}
}

func TestAnApprovalNamingARaceFindingClosesIt(t *testing.T) {
	refused := errors.New("the store is gone")
	tests := []struct {
		name     string
		closeErr error
		wantOpen bool
		level    string
		message  string
	}{
		{name: "the deploy fixed it", level: "info", message: "closed the race findings the approved deploy fixed"},
		{name: "it could not be closed", closeErr: refused, wantOpen: true, level: "error",
			message: "the race findings the deploy fixed could not be closed; the approval is not recorded and the queue stays held"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := checked(t)
			owe(t, h)
			withLead(t, h)
			foundRace(t, h)
			h.db.closeRacesErr = tt.closeErr

			// Act
			err := decideTold(h, Decision{Kind: DeployCheckApprove, Summary: "this deploy fixed it",
				Problems: []DeployProblem{{Statement: "TestRacy raced", Evidence: []string{"lost the race"}, RaceFindings: []deploystate.RaceFindingRef{racyRef}}}})

			// Assert
			findings, readErr := h.db.RaceFindings(context.Background(), deployCheckKey(h))
			if !errors.Is(err, tt.closeErr) || readErr != nil || len(findings) != 1 || findings[0].Open() != tt.wantOpen || (findings[0].FixedAt == nil) != tt.wantOpen {
				t.Fatalf("approve = %v, findings (%+v, %v); want open %v", err, findings, readErr, tt.wantOpen)
			}
			if held := owedCheck(t, h) != nil; held != tt.wantOpen {
				t.Fatalf("the check stands: %v, want %v", held, tt.wantOpen)
			}
			if got := h.recordsFor(tt.level, opRaceFinding, tt.message); len(got) != 1 || got[0].Context["race_findings"] != racyRef.String() {
				t.Fatalf("records %+v, want one naming the finding", got)
			}
		})
	}
}

func TestADecisionNamingAnUnknownRaceFindingIsRefused(t *testing.T) {
	// Arrange
	h := checked(t)
	owe(t, h)
	withLead(t, h)
	unknown := deploystate.RaceFindingRef{Suite: "daemon", Test: "TestNobodySaw"}

	// Act
	err := dispatched(h, Decision{Problems: []DeployProblem{{Statement: "s", Evidence: []string{"e"}, RaceFindings: []deploystate.RaceFindingRef{unknown}}}})

	// Assert
	refused, ok := Refused(err)
	if !ok || refused.Arm != ArmUnknownRaceFinding {
		t.Fatalf("DecideDeployCheck = %v, want unknown_race_finding", err)
	}
	finding, _ := refused.Fields["finding"].(*zettelv1.QueueRaceFindingRef)
	if finding.GetSuite() != "daemon" || finding.GetTest() != "TestNobodySaw" {
		t.Fatalf("refusal fields %+v, want the unknown finding named", refused.Fields)
	}
	if m := owedCheck(t, h); m == nil || m.Dispatched {
		t.Fatalf("check %+v, want it owed and nothing dispatched", m)
	}
	if got := h.recordsFor("info", opDeployCheck, "refused a decision naming a race finding the repository does not hold"); len(got) != 1 {
		t.Fatalf("records %+v, want the refusal recorded once", got)
	}
}

func TestARemediationsDeployMarksItsRaceFindingsFixed(t *testing.T) {
	// Arrange
	h := finishing(t)
	ctx := context.Background()
	foundRace(t, h)
	if err := h.db.TakeOnRaceFindings(ctx, deployCheckKey(h), []deploystate.RaceFindingRef{racyRef}, deployStarted); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.BeginRemediationFinish(ctx, deploystate.RemediationFinish{Workspace: "ws-fixer", Repo: deployCheckKey(h), StartedAt: deployStarted}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.AdvanceRemediationFinish(ctx, "ws-fixer", deploystate.RemediationGating, deploystate.RemediationLanding, deployStarted); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.RecordRemediationLanded(ctx, "ws-fixer", tipAfter, nil, deployStarted); err != nil {
		t.Fatal(err)
	}
	coverLandings(t, h)

	// Act
	err := h.o.OweDeployChecks(ctx, deployStarted.Add(time.Minute))

	// Assert
	findings, readErr := h.db.RaceFindings(ctx, deployCheckKey(h))
	if err != nil || readErr != nil || len(findings) != 1 || findings[0].FixedAt == nil {
		t.Fatalf("OweDeployChecks = %v, findings (%+v, %v); want the race fixed", err, findings, readErr)
	}
}

func TestRenderRaceFindings(t *testing.T) {
	at := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	long := strings.Repeat("x", raceFailureBytes) + "THE END"
	tests := []struct {
		name     string
		findings []deploystate.RaceFinding
		want     []string
		wantNot  []string
	}{
		{name: "none", want: []string{"None:"}},
		{name: "an open race names its merges, failure and artifacts",
			findings: []deploystate.RaceFinding{{Ref: racyRef, LastSeen: at, Recurrences: 2, Merges: []string{"a", "b"}, Failure: "lost", Artifacts: "/x"}},
			want:     []string{"Open, each yours to dispatch, or to close on an approval when this deploy fixed it:", "- suite `daemon`, test `TestRacy`: failed in 2 merge gate(s), last at 2026-11-25T12:00:00Z, in a, b", "Artifacts: `/x`.", "  > lost"}},
		{name: "a test name holding a slash renders apart from its suite",
			findings: []deploystate.RaceFinding{{Ref: deploystate.RaceFindingRef{Suite: "daemon", Test: "integration.TestFoo/case"}, LastSeen: at, Recurrences: 1, Failure: "lost"}},
			want:     []string{"- suite `daemon`, test `integration.TestFoo/case`: failed in 1 merge gate(s)"}, wantNot: []string{"src/daemon/integration"}},
		{name: "a reopened race says its fixes did not end it",
			findings: []deploystate.RaceFinding{{Ref: racyRef, LastSeen: at, Recurrences: 3, Fixes: 1, Failure: "lost"}},
			want:     []string{"it came back after 1 deployed fix(es)"}},
		{name: "a long failure is quoted from its end",
			findings: []deploystate.RaceFinding{{Ref: racyRef, LastSeen: at, Recurrences: 1, Failure: long}},
			want:     []string{"> ...", "THE END"}, wantNot: []string{strings.Repeat("x", raceFailureBytes)}},
		{name: "a race taken on is at work",
			findings: []deploystate.RaceFinding{{Ref: racyRef, TakenOnAt: &at, Recurrences: 1}},
			want:     []string{"At work, taken on by your earlier dispatch; never dispatch one again:", "- suite `daemon`, test `TestRacy`: taken on at 2026-11-25T12:00:00Z"}, wantNot: []string{"Open,"}},
		{name: "a fixed race is not listed",
			findings: []deploystate.RaceFinding{{Ref: racyRef, TakenOnAt: &at, FixedAt: &at, Recurrences: 1}},
			want:     []string{"None:"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := RenderRaceFindings(tt.findings)

			// Assert
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Fatalf("RenderRaceFindings = %q, want it to hold %q", got, w)
				}
			}
			for _, w := range tt.wantNot {
				if strings.Contains(got, w) {
					t.Fatalf("RenderRaceFindings = %q, want it without %q", got, w)
				}
			}
		})
	}
}

func TestRenderProblemsNamesTheRacesAProblemIs(t *testing.T) {
	// Act
	got := renderProblems([]DeployProblem{{Statement: "TestRacy races", Evidence: []string{"lost"}, RaceFindings: []deploystate.RaceFindingRef{racyRef}}})

	// Assert
	if !strings.Contains(got, "1. TestRacy races\n   race suite `daemon`, test `TestRacy`: fix it at its source, never by loosening a bound, a retry or a sleep\n   > lost") {
		t.Fatalf("renderProblems = %q, want the race named between the statement and its evidence", got)
	}
}

// TestBothBriefsNameARaceFindingAlike pins that the lead's brief and the
// fixer's dispatch brief render a finding in one shape, so a site that
// hand-rolls its own rendering fails here.
func TestBothBriefsNameARaceFindingAlike(t *testing.T) {
	at := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		ref  deploystate.RaceFindingRef
		want string
	}{
		{name: "a plain test name", ref: racyRef, want: "suite `daemon`, test `TestRacy`"},
		{name: "a test name holding a slash", ref: deploystate.RaceFindingRef{Suite: "daemon", Test: "integration.TestFoo/case"}, want: "suite `daemon`, test `integration.TestFoo/case`"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			briefs := map[string]string{
				"the lead's brief":   RenderRaceFindings([]deploystate.RaceFinding{{Ref: tt.ref, LastSeen: at, Recurrences: 1, Failure: "lost"}}),
				"the dispatch brief": renderProblems([]DeployProblem{{Statement: "it races", RaceFindings: []deploystate.RaceFindingRef{tt.ref}}}),
			}

			// Assert
			for brief, got := range briefs {
				if !strings.Contains(got, tt.want) {
					t.Fatalf("%s = %q, want the finding named %q", brief, got, tt.want)
				}
			}
		})
	}
}

// failedResult is a failed test's result under digest d1, with its own TEXT ("" for
// none) and whether it was CUT OFF.
func failedResult(name, text string, cutOff bool) *testrunv1.TestRunTestResult {
	digest := "d1"
	failed := &testrunv1.TestRunTestFailed{}
	if text != "" {
		failed.Failure = &testrunv1.TestRunTestFailed_Text{Text: &testrunv1.TestRunTestFailureText{Text: text}}
	}
	if cutOff {
		failed.Ending = &testrunv1.TestRunTestFailed_CutOff{CutOff: &testrunv1.TestRunTestFailureCutOff{}}
	}
	return &testrunv1.TestRunTestResult{Name: name, InputsDigest: &digest, Outcome: &testrunv1.TestRunTestResult_Failed{Failed: failed}}
}

func TestTestOutcomesReadsEachFailedTestsOwnFailure(t *testing.T) {
	passedResult := func(name string) *testrunv1.TestRunTestResult {
		digest := "d1"
		return &testrunv1.TestRunTestResult{Name: name, InputsDigest: &digest, Outcome: &testrunv1.TestRunTestResult_Passed{Passed: &testrunv1.TestRunTestPassed{}}}
	}
	tests := []struct {
		name       string
		results    []*testrunv1.TestRunTestResult
		wantFailed []string
		wantPassed []string
	}{
		{name: "two failures keep their own texts",
			results:    []*testrunv1.TestRunTestResult{failedResult("TestA", "a broke", false), failedResult("TestB", "b broke", false)},
			wantFailed: []string{"TestA:a broke", "TestB:b broke"}},
		{name: "a Go test whose subtests say why has the first of their texts",
			results:    []*testrunv1.TestRunTestResult{failedResult("TestA", "", false), failedResult("TestA/x", "x broke", false), failedResult("TestA/y", "y broke", false)},
			wantFailed: []string{"TestA:x broke"}},
		{name: "a failure with no text of its own has its unit's tail",
			results:    []*testrunv1.TestRunTestResult{failedResult("TestA", "", false)},
			wantFailed: []string{"TestA:tail"}},
		{name: "a test cut off is neither failed nor passed",
			results: []*testrunv1.TestRunTestResult{failedResult("TestA", "killed", true)}},
		{name: "a test with a case cut off is no pass for another case's",
			results: []*testrunv1.TestRunTestResult{failedResult("TestA/x", "killed", true), passedResult("TestA/y")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			u := &testrunv1.TestRunUnitEnded{Suite: "daemon", Tests: tt.results,
				Verdict: &testrunv1.TestRunUnitEnded_Failed{Failed: &testrunv1.TestRunUnitFailed{OutputTail: "tail"}}}

			// Act
			failed, passed := TestOutcomes([]*testrunv1.TestRunUnitEnded{u})

			// Assert
			var gotFailed, gotPassed []string
			for _, f := range failed {
				gotFailed = append(gotFailed, f.ref.Test+":"+f.failure)
			}
			for _, p := range passed {
				gotPassed = append(gotPassed, p.Ref.Test)
			}
			if !slices.Equal(gotFailed, tt.wantFailed) || !slices.Equal(gotPassed, tt.wantPassed) {
				t.Fatalf("failed %v passed %v, want %v and %v", gotFailed, gotPassed, tt.wantFailed, tt.wantPassed)
			}
		})
	}
}
