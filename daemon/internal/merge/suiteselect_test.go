package merge

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/internal/state/mergestate"
	testrunv1 "zettel/proto/testrun/v1"

	"zettel/daemon/internal/scriptrunner"
)

// dropSuite, renameSuite and the edit beside them in the table below change
// the tested tree's answer as a branch that changed its roster would.
func dropSuite(a *testrunv1.SuiteSelection) {
	a.Suites = slices.DeleteFunc(a.Suites, func(s string) bool { return s == "shim" })
	a.Roster = slices.DeleteFunc(a.Roster, func(s *testrunv1.SuiteSelectionSuite) bool { return s.GetName() == "shim" })
}

func renameSuite(a *testrunv1.SuiteSelection) {
	a.Suites[slices.Index(a.Suites, "shim")] = "shim-next"
	for _, s := range a.Roster {
		if s.GetName() == "shim" {
			s.Name = "shim-next"
		}
	}
}

func addSuite(a *testrunv1.SuiteSelection) {
	a.Suites = append(a.Suites, "brand-new")
	a.Roster = append(a.Roster, &testrunv1.SuiteSelectionSuite{Name: "brand-new", Kind: testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_SCRIPT})
}

// selectedGate runs the gate of a branch changing the shim.
func selectedGate(t *testing.T, h *harness) (*run, gateVerdict, error) {
	t.Helper()
	r := phasedGateRun(t, h, shimChange)
	round := r.openTestsRound(context.Background())
	verdict, err := r.gatePhases(context.Background(), round, "tip", "head", func(int) error { return nil })
	return r, verdict, err
}

func TestAGateRunsTheSuitesTheTestedTreesRosterNames(t *testing.T) {
	tests := []struct {
		name   string
		roster func(*testrunv1.SuiteSelection)
		holds  string
		lacks  string
	}{
		{name: "a branch that removes a suite", roster: dropSuite, holds: "sidecar", lacks: "shim"},
		{name: "a branch that renames a suite", roster: renameSuite, holds: "shim-next", lacks: "shim"},
		{name: "a branch that adds a suite", roster: addSuite, holds: "brand-new"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.selector.roster = tt.roster
			h.gatePasses("repo-scans", "shellcheck")
			h.gatePasses("sidecar")

			// Act
			_, verdict, err := selectedGate(t, h)

			// Assert
			if err != nil || !verdict.result.Passed {
				t.Fatalf("gate = %+v, %v; want a pass", verdict, err)
			}
			var named []string
			for _, phase := range h.suitesOf() {
				named = append(named, strings.Split(phase, ",")...)
			}
			if !slices.Contains(named, tt.holds) || tt.lacks != "" && slices.Contains(named, tt.lacks) {
				t.Fatalf("the runner was handed %v, want %q and not %q", named, tt.holds, tt.lacks)
			}
		})
	}
}

func TestTheGateAsksTheTestedTreeWhatItsChangeSelects(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.gatePasses("repo-scans", "shellcheck")
	h.gatePasses("shim")

	// Act
	r, _, err := selectedGate(t, h)

	// Assert
	if err != nil {
		t.Fatalf("gate: %v", err)
	}
	if len(h.selector.requests) != 1 || !slices.Equal(h.selector.requests[0].GetChangedPaths().GetPaths(), shimChange) {
		t.Fatalf("queries = %v, want one naming %v", h.selector.requests, shimChange)
	}
	argv, opts := h.selector.argv[0], h.selector.opts[0]
	if argv[0] != "bash" || argv[1] != h.script || opts.Timeout != selectionTimeout || !slices.Equal(opts.Env, h.o.deps.GateEnv) || h.gateTrees[0] != r.subject.dir {
		t.Fatalf("query %v with %+v in %v, want the tree's script under the gate's environment and the query's bound", argv, opts, h.gateTrees)
	}
}

func TestAGateWhoseChangedPathsCannotBeReadAsksForEverySuite(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.git.changedErr = errors.New("no such revision")
	h.gatePasses("repo-scans", "shellcheck")
	h.gatePasses("shim")

	// Act
	_, _, err := selectedGate(t, h)

	// Assert
	if err != nil || len(h.selector.requests) != 1 || !strings.Contains(h.selector.requests[0].GetEverySuite().GetReason(), "could not be read") {
		t.Fatalf("queries = %v, %v; want one for every suite, saying why", h.selector.requests, err)
	}
}

func TestASelectionThatCannotBeReadFailsTheGate(t *testing.T) {
	tests := []struct {
		name   string
		script func(f *fakeSelector)
		// want is a part of the gate's broken line.
		want string
	}{
		{name: "past its bound", script: func(f *fakeSelector) { f.run = &scriptrunner.Run{ExitCode: -1, TimedOut: true} }, want: "ran past its"},
		{name: "no answer file", script: func(f *fakeSelector) { f.run = &scriptrunner.Run{} }, want: "no answer"},
		{name: "an answer that does not decode", script: func(f *fakeSelector) { f.answer = []byte{0xff} }, want: "decode the answer"},
		{name: "an answer with no roster", script: func(f *fakeSelector) { f.answer = []byte{} }, want: "no reason or no roster"},
		{name: "a suite the roster lacks", script: func(f *fakeSelector) {
			f.roster = func(a *testrunv1.SuiteSelection) { a.Suites = append(a.Suites, "ghost") }
		}, want: `selects "ghost"`},
		{name: "a script that cannot be found", script: func(f *fakeSelector) { f.run = &scriptrunner.Run{ExitCode: 127} }, want: "exit 127"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			tt.script(h.selector)

			// Act
			_, verdict, err := selectedGate(t, h)

			// Assert
			if err != nil || !strings.Contains(verdict.broken, tt.want) || verdict.result.Passed {
				t.Fatalf("gate = %+v, %v; want a broken gate naming %q", verdict, err, tt.want)
			}
			if len(h.runner.argv) != 0 {
				t.Fatalf("suites ran with no selection: %v", h.runner.argv)
			}
			if _, ok := h.recordFor("error", opSuiteSelection); !ok && tt.want != "exit 127" {
				t.Fatalf("no ERROR record of the unread selection: %+v", h.logs.Records())
			}
		})
	}
}

// A script that exits non-zero answering is classified as its run would be: a
// runner the branch's source does not compile is a failed gate, whose output
// is the log the fixing attempt reads.
func TestASelectionWhoseRunnerDoesNotCompileFailsTheGateForAFix(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.selector.run = &scriptrunner.Run{ExitCode: 1, Output: "[zettel-tests] ERROR: the test runner does not compile\n"}

	// Act
	r, verdict, err := selectedGate(t, h)

	// Assert
	if err != nil || verdict.broken != "" || verdict.result.Passed || verdict.result.ExitCode != 1 {
		t.Fatalf("gate = %+v, %v; want a failed gate", verdict, err)
	}
	body, err := os.ReadFile(verdict.result.ArchivePath)
	if err != nil || !strings.Contains(string(body), "does not compile") {
		t.Fatalf("the gate's log holds %q, %v; want the query's output", body, err)
	}
	if !r.testsFailed || len(h.runner.argv) != 0 {
		t.Fatalf("testsFailed=%v runs=%v, want a failed gate that ran no suite", r.testsFailed, h.runner.argv)
	}
	if _, ok := h.recordFor("error", opSuiteSelection); !ok {
		t.Fatalf("no ERROR record of the unanswered selection")
	}
}

func TestASelectionTheHostCannotRunHoldsTheQueue(t *testing.T) {
	tests := []struct {
		name   string
		script func(f *fakeSelector)
	}{
		{name: "the runner cannot be built", script: func(f *fakeSelector) { f.run = &scriptrunner.Run{ExitCode: gateRunnerUnavailable} }},
		{name: "the script cannot be started", script: func(f *fakeSelector) { f.err = errors.New("fork: resource unavailable") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			c := newChain(t)
			tt.script(c.h.selector)
			enqueue(t, c.h)

			// Act
			err := <-admitAsync(c.h, context.Background())

			// Assert
			if err != nil {
				t.Fatalf("pumpOnce: %v", err)
			}
			c.h.db.mu.Lock()
			pause := c.h.db.pauses[c.h.repoKey()]
			c.h.db.mu.Unlock()
			if pause == nil || pause.By.Kind != mergestate.MergeQueuePauserHost {
				t.Fatalf("pause = %+v, want the host's", pause)
			}
			if _, ok := c.h.recordFor("error", opSuiteSelection); !ok {
				t.Fatalf("no ERROR record of the unread selection")
			}
		})
	}
}

// A landing whose tree cannot say whether the change tests the daemon is never
// landed unchecked.
func TestAHandoverWhoseSelectionCannotBeReadCannotRun(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.git.changed = []string{daemonChange}
	h.selector.run = &scriptrunner.Run{ExitCode: 1, Output: "does not compile"}

	// Act
	_, err := h.o.checkHandover(context.Background(), h.o.deps.Log.Global(), "lease", h.sourceD, "tip", "head", h.script, "ws-one")

	// Assert
	if err == nil || !strings.Contains(err.Error(), "the handover check could not run") || len(h.handover.asked()) != 0 {
		t.Fatalf("checkHandover = %v with %d checks, want it unable to run", err, len(h.handover.asked()))
	}
}

func TestARemediationWhoseSelectionCannotBeReadRunsNoGate(t *testing.T) {
	// Arrange
	h := finishing(t)
	h.selector.run = &scriptrunner.Run{ExitCode: -1, TimedOut: true}

	// Act
	err := h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch)

	// Assert
	if err != nil {
		t.Fatalf("FinishRemediation: %v", err)
	}
	if _, ok := h.recordFor("error", opSuiteSelection); !ok {
		t.Fatalf("no ERROR record of the unread selection: %+v", h.logs.Records())
	}
	if len(h.runner.argv) != 0 || h.rollout.fired != 0 {
		t.Fatalf("runs %v, rollouts %d; want no gate and nothing landed", h.runner.argv, h.rollout.fired)
	}
}

// The remediation's card lists what a full run of the tested tree runs.
func TestTheRemediationGateAsksTheTestedTreeForEverySuite(t *testing.T) {
	// Arrange
	h := finishing(t)

	// Act
	_ = h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch)

	// Assert
	if len(h.selector.requests) == 0 || h.selector.requests[0].GetEverySuite().GetReason() == "" {
		t.Fatalf("queries = %v, want one for every suite", h.selector.requests)
	}
}

// Failing tests are read, and ordered, by the tested tree's roster: a suite
// only that tree has reads as its kind says.
func TestFailingTestsAreReadByTheTestedTreesRoster(t *testing.T) {
	// Arrange
	roster := treeRoster{
		{Name: "brand-new", Path: "bin/test-new.sh", Kind: testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_SCRIPT},
		{Name: "daemon", Path: "daemon", Kind: testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_GO},
	}
	out := failedUnit("daemon:internal/merge#00", "daemon", "--- FAIL: TestA (0.01s)") + failedUnit("brand-new:all", "brand-new", "FAIL: case one")

	// Act
	found, err := readFailingTests(out, nil, testWorktree, func() (treeRoster, error) { return roster, nil })

	// Assert
	if err != nil || len(found.suites) != 2 || found.suites[0].name != "brand-new" || len(found.suites[0].groups) != 1 {
		t.Fatalf("found = %+v, %v; want brand-new first, its harness cases named", found.suites, err)
	}
}

func TestFailingTestsAskForTheRosterOnlyWhenTheOutputNamesASuite(t *testing.T) {
	broken := errors.New("the tree cannot answer")
	tests := []struct {
		name   string
		output string
		want   error
	}{
		{name: "a failed unit", output: failedUnit("daemon:internal/merge#00", "daemon"), want: broken},
		{name: "a runner that did not compile", output: "[zettel-tests] ERROR: the test runner does not compile\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, err := readFailingTests(tt.output, nil, testWorktree, func() (treeRoster, error) { return nil, broken })

			// Assert
			if !errors.Is(err, tt.want) {
				t.Fatalf("readFailingTests = %v, want %v", err, tt.want)
			}
		})
	}
}

// A caller with no gate of its own reads an unanswered query as an error.
func TestAnsweredSelectionTurnsAnUnansweredQueryIntoAnError(t *testing.T) {
	tests := []struct {
		name string
		run  *scriptrunner.Run
		// want is a part of the error, empty for an answered query.
		want string
	}{
		{name: "an answered query"},
		{name: "a script that exited non-zero", run: &scriptrunner.Run{ExitCode: 1, Output: "does not compile"}, want: "exited 1: does not compile"},
		{name: "a query past its bound", run: &scriptrunner.Run{ExitCode: -1, TimedOut: true}, want: "ran past its"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.selector.run = tt.run

			// Act
			selection, err := h.o.answeredSelection(context.Background(), h.o.deps.Log.Global(), h.sourceD, h.script, "ws-one", everySuiteRequest("a test asks"))

			// Assert
			if tt.want == "" {
				if err != nil || !selection.Full || len(selection.Suites) == 0 {
					t.Fatalf("selection = %+v, %v; want the full set", selection, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) || len(selection.Suites) != 0 {
				t.Fatalf("selection = %+v, %v; want an error naming %q", selection, err, tt.want)
			}
		})
	}
}
