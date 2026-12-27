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
	"zettel/testrun/gatesuites"

	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/promptstate"
	testrunv1 "zettel/proto/testrun/v1"

	"zettel/daemon/internal/testcases"
	"zettel/shared/dlog"
)

// testWorktree is the worktree a test gate run tested, which every
// invocation in these tests is spelled against.
const testWorktree = "/wt"

// failedUnit is the runner's account of one failed unit: its output block and
// its FAILED verdict.
func failedUnit(unit, suite string, lines ...string) string {
	out := "[zettel-tests] unit " + unit + " [" + suite + "] output:\n"
	for _, line := range lines {
		out += line + "\n"
	}
	return out + "[zettel-tests] ERROR: unit " + unit + " [" + suite + "] FAILED with exit code 1 after 2.000s\n"
}

// realRoster is this tree's own roster, as its runner states it.
func realRoster(t *testing.T) treeRoster {
	t.Helper()
	answer, err := gatesuites.Answer(everySuiteRequest("the test reads the roster"))
	if err != nil {
		t.Fatalf("read the roster: %v", err)
	}
	return answer.GetRoster()
}

// readFailing reads a run's failing tests against this tree's own roster.
func readFailing(t *testing.T, output, worktree string) failingTests {
	t.Helper()
	return readFailingRan(t, output, worktree)
}

// readFailingRan is readFailing for a run that wrote RAN as its typed results.
func readFailingRan(t *testing.T, output, worktree string, ran ...*testrunv1.TestRunUnitEnded) failingTests {
	t.Helper()
	roster := realRoster(t)
	found, err := readFailingTests(output, ran, worktree, func() (treeRoster, error) { return roster, nil })
	if err != nil {
		t.Fatalf("read the failing tests: %v", err)
	}
	return found
}

// vitestRan is the typed result of a vitest unit whose tests NAMES, each
// "<file> > <full name>", failed.
func vitestRan(unitID, suite string, names ...string) *testrunv1.TestRunUnitEnded {
	u := &testrunv1.TestRunUnitEnded{UnitId: unitID, Suite: suite}
	for _, name := range names {
		u.Tests = append(u.Tests, &testrunv1.TestRunTestResult{Name: name,
			Outcome: &testrunv1.TestRunTestResult_Failed{Failed: &testrunv1.TestRunTestFailed{}}})
	}
	return u
}

// suiteOf answers the named suite's failing tests, failing the test when the
// run named none for it.
func suiteOf(t *testing.T, found failingTests, name string) *failingSuite {
	t.Helper()
	for _, s := range found.suites {
		if s.name == name {
			return s
		}
	}
	t.Fatalf("no failing tests read for %s; read %+v", name, found.suites)
	return nil
}

func TestReadFailingTestsNamesAGoUnitsFailingTests(t *testing.T) {
	// Arrange.
	out := failedUnit("daemon:internal/merge#00", "daemon", "=== RUN   TestA", "--- FAIL: TestA (0.01s)", "--- PASS: TestB (0.00s)", "FAIL")

	// Act.
	s := suiteOf(t, readFailing(t, out, testWorktree), "daemon")

	// Assert.
	if len(s.groups) != 1 || !slices.Equal(s.groups[0].shown, []string{"TestA"}) {
		t.Fatalf("groups = %+v, want TestA alone", s.groups)
	}
}

func TestReadFailingTestsRunsAGoPackageFromItsModule(t *testing.T) {
	// Arrange.
	out := failedUnit("daemon:internal/merge#00", "daemon", "--- FAIL: TestA (0.01s)")

	// Act.
	s := suiteOf(t, readFailing(t, out, testWorktree), "daemon")

	// Assert.
	want := TestRunCommand + " -go '/wt/src/daemon/internal/merge=TestA'"
	if got := s.groups[0].command(testWorktree); got != want {
		t.Fatalf("command = %q, want %q", got, want)
	}
}

func TestReadFailingTestsRunsAnIntegrationPackageUnderItsTags(t *testing.T) {
	// Arrange.
	out := failedUnit("daemon:integration[integration]#03", "daemon", "--- FAIL: TestMergeLands (3.10s)")

	// Act.
	s := suiteOf(t, readFailing(t, out, testWorktree), "daemon")

	// Assert.
	if got := s.groups[0].command(testWorktree); got != TestRunCommand+" -go '/wt/src/daemon/integration=TestMergeLands'" {
		t.Fatalf("command = %q, want the integration package by its directory (the runner knows its tags)", got)
	}
}

func TestReadFailingTestsRunsJustTheFailingSubtest(t *testing.T) {
	// Arrange.
	out := failedUnit("daemon:internal/merge#00", "daemon", "    --- FAIL: TestA/one_case (0.00s)", "--- FAIL: TestA (0.00s)")

	// Act.
	s := suiteOf(t, readFailing(t, out, testWorktree), "daemon")

	// Assert.
	if !slices.Equal(s.groups[0].shown, []string{"TestA/one_case", "TestA"}) || !strings.HasSuffix(s.groups[0].command(testWorktree), "=TestA/one_case'") {
		t.Fatalf("group = %+v (%s), want the subtest listed and run alone by its path", s.groups[0], s.groups[0].command(testWorktree))
	}
}

func TestReadFailingTestsEscapesACommaInAFailingSubtestsName(t *testing.T) {
	// Arrange.
	const subtest = "TestERTDriver/a_passing_chunk_times_every_file_it_ran,_the_helpers_included"
	out := failedUnit("daemon:internal/merge#00", "daemon", "    --- FAIL: "+subtest+" (0.00s)", "--- FAIL: TestERTDriver (0.00s)")

	// Act.
	s := suiteOf(t, readFailing(t, out, testWorktree), "daemon")

	// Assert.
	command := s.groups[0].command(testWorktree)
	if !strings.HasSuffix(command, `=TestERTDriver/a_passing_chunk_times_every_file_it_ran\,_the_helpers_included'`) {
		t.Fatalf("command = %q, want the subtest's comma escaped", command)
	}
	_, list, _ := strings.Cut(strings.TrimSuffix(command, "'"), "=")
	if names, err := testcases.SplitNames(list); err != nil || !slices.Equal(names, []string{subtest}) {
		t.Fatalf("SplitNames(%q) = %q, %v; want the failing subtest's path alone", list, names, err)
	}
}

func TestReadFailingTestsRunsTheCrossSystemSuiteFromItsDirectory(t *testing.T) {
	// Arrange.
	out := failedUnit("e2e:.#02", "e2e", "--- FAIL: TestWebappLayerSurfaces (31.32s)")

	// Act.
	s := suiteOf(t, readFailing(t, out, testWorktree), "e2e")

	// Assert.
	if got := s.groups[0].command(testWorktree); got != TestRunCommand+" -go '/wt/tests/e2e=TestWebappLayerSurfaces'" {
		t.Fatalf("command = %q, want the e2e package by its directory", got)
	}
}

func TestReadFailingTestsLeavesABuildUnitUnnamed(t *testing.T) {
	// Arrange.
	out := failedUnit("daemon:internal/merge:build", "daemon", "internal/merge/x.go:3:1: syntax error")

	// Act.
	s := suiteOf(t, readFailing(t, out, testWorktree), "daemon")

	// Assert.
	if len(s.groups) != 0 || !slices.Equal(s.unnamed, []string{"daemon:internal/merge:build"}) {
		t.Fatalf("suite = %+v, want the build unit unnamed", s)
	}
}

func TestReadFailingTestsLeavesAGoChunkWithNoFailLineUnnamed(t *testing.T) {
	// Arrange: a chunk that timed out prints no --- FAIL line.
	out := failedUnit("daemon:integration[integration]#01", "daemon", "panic: test timed out after 10m0s")

	// Act.
	s := suiteOf(t, readFailing(t, out, testWorktree), "daemon")

	// Assert.
	if !slices.Equal(s.unnamed, []string{"daemon:integration[integration]#01"}) {
		t.Fatalf("unnamed = %v, want the timed-out chunk", s.unnamed)
	}
}

func TestReadFailingTestsNamesAnERTTestWithItsFile(t *testing.T) {
	// Arrange.
	out := failedUnit("ert#00", "ert",
		"Test zettel-workspace-test-wire-verbs-merge-queue-action-arms-pinned condition:",
		"   FAILED  205/517  zettel-workspace-test-wire-verbs-merge-queue-action-arms-pinned (0.007587 sec) at test-wire-verbs.el:1537",
		"1 unexpected results:",
		"   FAILED  zettel-workspace-test-wire-verbs-merge-queue-action-arms-pinned")

	// Act.
	s := suiteOf(t, readFailing(t, out, testWorktree), "ert")

	// Assert.
	if !slices.Equal(s.groups[0].shown, []string{"test-wire-verbs.el: zettel-workspace-test-wire-verbs-merge-queue-action-arms-pinned"}) {
		t.Fatalf("tests = %v, want the test named with its file", s.groups[0].shown)
	}
}

func TestReadFailingTestsRunsERTTestsByNameInTheirFile(t *testing.T) {
	// Arrange.
	out := failedUnit("ert#00", "ert", "   FAILED  1/2  zettel-workspace-a (0.1 sec) at test-core.el:12")

	// Act.
	s := suiteOf(t, readFailing(t, out, testWorktree), "ert")

	// Assert.
	want := TestRunCommand + " -ert '/wt/src/emacs/lisp/test-core.el=zettel-workspace-a'"
	if got := s.groups[0].command(testWorktree); got != want {
		t.Fatalf("command = %q, want %q", got, want)
	}
}

func TestReadFailingTestsLeavesAnERTUnitWithNoLocatedFailureUnnamed(t *testing.T) {
	// Arrange: the chunk broke before any test reported.
	out := failedUnit("ert#01", "ert", "Error running tests")

	// Act.
	s := suiteOf(t, readFailing(t, out, testWorktree), "ert")

	// Assert.
	if !slices.Equal(s.unnamed, []string{"ert#01"}) {
		t.Fatalf("unnamed = %v, want the broken chunk", s.unnamed)
	}
}

func TestReadFailingTestsNamesAVitestTestByItsFullName(t *testing.T) {
	// Arrange.
	out := failedUnit("webapp#00", "webapp", " FAIL  test/link.test.ts > links > opens a file")

	// Act.
	s := suiteOf(t, readFailingRan(t, out, testWorktree, vitestRan("webapp#00", "webapp", "test/link.test.ts > links > opens a file")), "webapp")

	// Assert.
	if !slices.Equal(s.groups[0].shown, []string{"test/link.test.ts: links opens a file"}) {
		t.Fatalf("tests = %v, want the file and full name", s.groups[0].shown)
	}
}

func TestReadFailingTestsRunsAVitestTestByItsFullName(t *testing.T) {
	// Arrange.
	out := failedUnit("webapp#00", "webapp", " FAIL  test/link.test.ts > links > opens a (file)")

	// Act.
	s := suiteOf(t, readFailingRan(t, out, testWorktree, vitestRan("webapp#00", "webapp", "test/link.test.ts > links > opens a (file)")), "webapp")

	// Assert.
	want := TestRunCommand + ` -vitest '/wt/src/webapp/test/link.test.ts=links opens a (file)'`
	if got := s.groups[0].command(testWorktree); got != want {
		t.Fatalf("command = %q, want %q", got, want)
	}
}

func TestReadFailingTestsRunsAnIntegrationVitestFileByItsPath(t *testing.T) {
	// Arrange.
	out := failedUnit("webapp[integration]#00", "webapp", " FAIL  test/integration/sidebar.integration.test.ts > arm coverage > covers every roster status arm")

	// Act.
	s := suiteOf(t, readFailingRan(t, out, testWorktree, vitestRan("webapp[integration]#00", "webapp", "test/integration/sidebar.integration.test.ts > arm coverage > covers every roster status arm")), "webapp")

	// Assert.
	if got := s.groups[0].command(testWorktree); got != TestRunCommand+` -vitest '/wt/src/webapp/test/integration/sidebar.integration.test.ts=arm coverage covers every roster status arm'` {
		t.Fatalf("command = %q, want the integration file by its path (the runner knows its config)", got)
	}
}

func TestReadFailingTestsRunsAVitestFileThatFailedWholeWithNoPattern(t *testing.T) {
	// Arrange.
	out := failedUnit("shim#00", "shim", " FAIL  test/engine/session.test.ts [ test/engine/session.test.ts ]")

	// Act.
	s := suiteOf(t, readFailing(t, out, testWorktree), "shim")

	// Assert.
	if got := s.groups[0].command(testWorktree); got != TestRunCommand+" -vitest '/wt/src/shim/claude/test/engine/session.test.ts'" {
		t.Fatalf("command = %q, want the whole file run", got)
	}
}

func TestReadFailingTestsReadsAColoredVitestLine(t *testing.T) {
	// Arrange.
	out := failedUnit("webapp#00", "webapp", "\x1b[31m FAIL \x1b[39m test/a.test.ts > b")

	// Act.
	s := suiteOf(t, readFailing(t, out, testWorktree), "webapp")

	// Assert.
	if !slices.Equal(s.groups[0].shown, []string{"test/a.test.ts: the whole file failed"}) {
		t.Fatalf("tests = %v, want the colored line read", s.groups[0].shown)
	}
}

// multiLineName is a failing test whose title spans lines, as its results
// name it, and its reporter lines.
const multiLineName = "test/bar.test.ts > the cells > leaves .a,\n.b to the group"

var multiLineReport = []string{" FAIL  test/bar.test.ts > the cells > leaves .a,", ".b to the group"}

func TestReadFailingTestsRunsAMultiLineVitestTitleByItsWholeName(t *testing.T) {
	// Arrange.
	out := failedUnit("webapp#00", "webapp", multiLineReport...)

	// Act.
	found := readFailingRan(t, out, testWorktree, vitestRan("webapp#00", "webapp", multiLineName))

	// Assert.
	got := found.cases()
	want := testcases.VitestFile("src/webapp/test/bar.test.ts", "the cells leaves .a,\n.b to the group")
	if len(got) != 1 || testcases.Key(got[0]) != testcases.Key(want) {
		t.Fatalf("cases = %v, want %v", got, want)
	}
	command := TestRunCommand + " -vitest '/wt/src/webapp/test/bar.test.ts=the cells leaves .a,\n.b to the group'"
	if g := suiteOf(t, found, "webapp").groups[0]; g.command(testWorktree) != command {
		t.Fatalf("command = %q, want %q", g.command(testWorktree), command)
	}
}

func TestReadFailingTestsListsAMultiLineVitestTitleOnOneLine(t *testing.T) {
	// Arrange.
	out := failedUnit("webapp#00", "webapp", multiLineReport...)

	// Act.
	s := suiteOf(t, readFailingRan(t, out, testWorktree, vitestRan("webapp#00", "webapp", multiLineName)), "webapp")

	// Assert.
	if want := []string{`test/bar.test.ts: the cells leaves .a,\n.b to the group`}; !slices.Equal(s.groups[0].shown, want) {
		t.Fatalf("shown = %q, want %q", s.groups[0].shown, want)
	}
}

func TestReadFailingTestsTakesVitestNamesFromTheResults(t *testing.T) {
	passed := vitestRan("webapp#00", "webapp", "test/a.test.ts > fails")
	passed.Tests = append(passed.Tests, &testrunv1.TestRunTestResult{Name: "test/a.test.ts > passes",
		Outcome: &testrunv1.TestRunTestResult_Passed{Passed: &testrunv1.TestRunTestPassed{}}})
	tests := []struct {
		name    string
		lines   []string
		ran     []*testrunv1.TestRunUnitEnded
		shown   []string
		widened []string
	}{
		{name: "a failed result with no reporter line is named",
			ran:   []*testrunv1.TestRunUnitEnded{vitestRan("webapp#00", "webapp", "test/a.test.ts > fails")},
			shown: []string{"test/a.test.ts: fails"}},
		{name: "a passed result is not named",
			lines: []string{" FAIL  test/a.test.ts > fails"}, ran: []*testrunv1.TestRunUnitEnded{passed},
			shown: []string{"test/a.test.ts: fails"}},
		{name: "a run that wrote no results runs the whole file, never the line's name",
			lines:   []string{" FAIL  test/a.test.ts > the cells > leaves .a,", ".b to the group"},
			shown:   []string{"test/a.test.ts: the whole file failed"},
			widened: []string{"src/webapp/test/a.test.ts"}},
		{name: "a failure line no failed result accounts for runs the whole file",
			lines: []string{" FAIL  test/a.test.ts > fails", " FAIL  test/a.test.ts > a hook's block", " FAIL  test/a.test.ts > another block"},
			ran:   []*testrunv1.TestRunUnitEnded{vitestRan("webapp#00", "webapp", "test/a.test.ts > fails")},
			shown: []string{"test/a.test.ts: the whole file failed"}, widened: []string{"src/webapp/test/a.test.ts"}},
		{name: "another unit's results account for nothing",
			lines: []string{" FAIL  test/a.test.ts > fails"},
			ran:   []*testrunv1.TestRunUnitEnded{vitestRan("webapp#01", "webapp", "test/a.test.ts > fails")},
			shown: []string{"test/a.test.ts: the whole file failed"}, widened: []string{"src/webapp/test/a.test.ts"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			out := failedUnit("webapp#00", "webapp", tt.lines...)

			// Act
			found := readFailingRan(t, out, testWorktree, tt.ran...)

			// Assert
			s := suiteOf(t, found, "webapp")
			if len(s.groups) != 1 || !slices.Equal(s.groups[0].shown, tt.shown) || !slices.Equal(found.widened, tt.widened) {
				t.Fatalf("groups %+v widened %v, want %v and %v", s.groups, found.widened, tt.shown, tt.widened)
			}
		})
	}
}

func TestReadFailingTestsRefusesAVitestResultNamingNoFile(t *testing.T) {
	// Arrange.
	roster := realRoster(t)
	out := failedUnit("webapp#00", "webapp")

	// Act.
	_, err := readFailingTests(out, []*testrunv1.TestRunUnitEnded{vitestRan("webapp#00", "webapp", "fails")}, testWorktree,
		func() (treeRoster, error) { return roster, nil })

	// Assert.
	if err == nil || !strings.Contains(err.Error(), `"fails"`) {
		t.Fatalf("err = %v, want the unreadable name refused", err)
	}
}

func TestWriteFailingTestsReadsTheNamesFromTheEventsBesideTheArchive(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	r := failingTestsRun(t, h)
	archive := writeArchive(t, failedUnit("webapp#00", "webapp", multiLineReport...))
	if err := writeRunEvents([]string{"env", testEventsFileEnv + "=" + eventsOf(archive)},
		[]*testrunv1.TestRunUnitEnded{vitestRan("webapp#00", "webapp", multiLineName)}); err != nil {
		t.Fatal(err)
	}

	// Act.
	body, err := r.writeFailingTests(context.Background(), archive, realRoster(t))

	// Assert.
	if err != nil || !strings.Contains(body, "=the cells leaves .a,\n.b to the group'") {
		t.Fatalf("err %v, body %q: want the whole multi-line name", err, body)
	}
}

func TestWriteFailingTestsRecordsAGateThatWroteNoResults(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	r := failingTestsRun(t, h)
	archive := writeArchive(t, failedUnit("webapp#00", "webapp", multiLineReport...))

	// Act.
	body, err := r.writeFailingTests(context.Background(), archive, realRoster(t))

	// Assert.
	if err != nil || !strings.Contains(body, "- test/bar.test.ts: the whole file failed") {
		t.Fatalf("err %v, body %q: want the whole file", err, body)
	}
	rec, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "info", Operation: "daemon.merge.fixes"})
	if !ok || rec.Context["events"] != eventsOf(archive) {
		t.Fatalf("records = %v; want the missing results recorded", h.logs.Records())
	}
}

func TestWriteFailingTestsFailsLoudlyOnUnreadableResults(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	r := failingTestsRun(t, h)
	archive := writeArchive(t, "")
	if err := os.WriteFile(eventsOf(archive), []byte{0xff, 0xff, 0xff, 0xff, 0x0f}, 0o644); err != nil {
		t.Fatal(err)
	}

	// Act.
	_, err := r.writeFailingTests(context.Background(), archive, realRoster(t))

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "read the run's events") {
		t.Fatalf("err = %v, want the unreadable results named", err)
	}
	if _, statErr := os.Stat(filepath.Join(h.sourceD, FailingTestsFile)); !os.IsNotExist(statErr) {
		t.Fatalf("the failing tests file stands (%v), want nothing written", statErr)
	}
	rec, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.merge.fixes"})
	if !ok || rec.Context["events"] != eventsOf(archive) || rec.Context["cause"] == nil {
		t.Fatalf("records = %v; want the read's failure logged", h.logs.Records())
	}
}

func TestReadFailingTestsLeavesTheTypecheckUnitUnnamed(t *testing.T) {
	// Arrange.
	out := failedUnit("webapp:typecheck", "webapp", "src/a.ts(3,1): error TS2304: Cannot find name 'x'.")

	// Act.
	s := suiteOf(t, readFailing(t, out, testWorktree), "webapp")

	// Assert.
	if !slices.Equal(s.unnamed, []string{"webapp:typecheck"}) {
		t.Fatalf("unnamed = %v, want the typecheck unit", s.unnamed)
	}
}

func TestReadFailingTestsNamesAHarnessesFailedCases(t *testing.T) {
	tests := []struct {
		name string
		line string
		want string
	}{
		{name: "the dash form", line: "FAIL - scan: every test entry point routes through tools/test/background.sh", want: "scan: every test entry point routes through tools/test/background.sh"},
		{name: "the colon form", line: "  FAIL: the lock is released", want: "the lock is released"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			out := failedUnit("background-harness", "background-harness", "ok   - a pass", tt.line)

			// Act.
			s := suiteOf(t, readFailing(t, out, testWorktree), "background-harness")

			// Assert.
			if !slices.Equal(s.groups[0].shown, []string{tt.want}) || s.groups[0].command(testWorktree) != TestRunCommand+" -harness '/wt/tools/test/test-background.sh'" {
				t.Fatalf("group = %+v, want %q run through its harness", s.groups[0], tt.want)
			}
		})
	}
}

func TestReadFailingTestsChecksTheSourcesThatFailedAlone(t *testing.T) {
	tests := []struct {
		suite, unit string
		lines       []string
		shown       []string
		command     string
	}{
		{suite: "byte-compile", unit: "byte-compile/lisp/core.el#00",
			lines:   []string{"=== lisp/core.el", "core.el:3:1: Warning: unused", "FAIL: lisp/core.el", "FAIL: emacs/init.el"},
			shown:   []string{"lisp/core.el", "emacs/init.el"},
			command: " -harness '/wt/tools/lint/byte-compile.sh=lisp/core.el,emacs/init.el'"},
		{suite: "shellcheck", unit: "shellcheck/bin/a.sh#00",
			lines:   []string{"bin/a.sh:2:1: warning: unused. [SC2034]", "FAIL: bin/a.sh"},
			shown:   []string{"bin/a.sh"},
			command: " -harness '/wt/tools/lint/shellcheck.sh=bin/a.sh'"},
	}
	for _, tt := range tests {
		t.Run(tt.suite, func(t *testing.T) {
			// Arrange.
			out := failedUnit(tt.unit, tt.suite, tt.lines...)

			// Act.
			s := suiteOf(t, readFailing(t, out, testWorktree), tt.suite)

			// Assert.
			if len(s.groups) != 1 || !slices.Equal(s.groups[0].shown, tt.shown) {
				t.Fatalf("groups = %+v, want %v", s.groups, tt.shown)
			}
			if got := s.groups[0].command(testWorktree); got != TestRunCommand+tt.command {
				t.Fatalf("command = %q, want those sources checked alone", got)
			}
		})
	}
}

func TestReadFailingTestsRunsARepositoryHarnessFromTheRepositoryRoot(t *testing.T) {
	// Arrange.
	out := failedUnit("precommit-harness", "precommit-harness", "  FAIL: the hook refuses")

	// Act.
	s := suiteOf(t, readFailing(t, out, testWorktree), "precommit-harness")

	// Assert.
	if got := s.groups[0].command(testWorktree); got != TestRunCommand+" -harness '/wt/.githooks/test-pre-commit.sh'" {
		t.Fatalf("command = %q, want the hook's harness at the repository root", got)
	}
}

func TestReadFailingTestsLeavesAUnitThatNeverStartedUnnamed(t *testing.T) {
	// Arrange.
	out := "[zettel-tests] ERROR: unit store:vet (store) could not start: exec: go: not found\n"

	// Act.
	s := suiteOf(t, readFailing(t, out, testWorktree), "store")

	// Assert.
	if !slices.Equal(s.unnamed, []string{"store:vet"}) {
		t.Fatalf("unnamed = %v, want the unit that never started", s.unnamed)
	}
}

func TestReadFailingTestsNamesAUnitThatNeverStartedOnce(t *testing.T) {
	// Arrange: what the runner prints of such a unit, in order.
	out := "[zettel-tests] ERROR: unit store:vet (store) could not start: exec: go: not found\n" +
		"[zettel-tests] ERROR: unit store:vet (store) could not be waited on: exec: go: not found\n" +
		"[zettel-tests] unit store:vet [store] output:\n" +
		"[zettel-tests] ERROR: unit store:vet [store] FAILED with exit code -1 after 0.000s\n"

	// Act.
	s := suiteOf(t, readFailing(t, out, testWorktree), "store")

	// Assert.
	if !slices.Equal(s.unnamed, []string{"store:vet"}) {
		t.Fatalf("unnamed = %v, want the unit once", s.unnamed)
	}
}

func TestReadFailingTestsClosesTheBlockOfAUnitStoppedWithItsRun(t *testing.T) {
	// Arrange: a unit stopped with the run, then another suite's failed unit.
	out := "[zettel-tests] unit daemon:x#00 [daemon] output:\n=== RUN   TestCut\n" +
		"[zettel-tests] unit daemon:x#00 (daemon) was stopped with the run, so it has no verdict\n" +
		failedUnit("store:.#00", "store", "--- FAIL: TestAfterTheCut (0.1s)")

	// Act.
	found := readFailing(t, out, testWorktree)

	// Assert.
	if len(found.suites) != 1 {
		t.Fatalf("suites = %+v, want store alone: a stopped unit did not fail", found.suites)
	}
	if s := suiteOf(t, found, "store"); len(s.groups) != 1 || !slices.Equal(s.groups[0].shown, []string{"TestAfterTheCut"}) {
		t.Fatalf("store = %+v, want TestAfterTheCut", s)
	}
}

func TestReadFailingTestsLeavesASuiteThatFailedWithNoUnitUnnamed(t *testing.T) {
	// Arrange.
	out := "[zettel-tests] ERROR: sidecar failed after 1s with exit code 2\n"

	// Act.
	s := suiteOf(t, readFailing(t, out, testWorktree), "sidecar")

	// Assert.
	if !slices.Equal(s.unnamed, []string{"sidecar"}) {
		t.Fatalf("unnamed = %v, want the suite itself", s.unnamed)
	}
}

func TestReadFailingTestsIgnoresAUnitNotRunForItsDependency(t *testing.T) {
	// Arrange.
	out := "[zettel-tests] ERROR: unit daemon:internal/merge#00 [daemon] NOT RUN: its dependency daemon:internal/merge:build did not pass\n"

	// Act.
	found := readFailing(t, out, testWorktree)

	// Assert.
	if len(found.suites) != 0 {
		t.Fatalf("suites = %+v, want none: the dependency's failure is the one to read", found.suites)
	}
}

func TestReadFailingTestsIgnoresAPassingUnit(t *testing.T) {
	// Arrange.
	out := "[zettel-tests] unit daemon:x#00 [daemon] output:\n--- FAIL: TestFlakyButRetried (0.0s)\n[zettel-tests] unit daemon:x#00 [daemon] ok, 1.000s wall, 1.000s cpu\n"

	// Act.
	found := readFailing(t, out, testWorktree)

	// Assert.
	if len(found.suites) != 0 {
		t.Fatalf("suites = %+v, want none from a unit that passed", found.suites)
	}
}

func TestReadFailingTestsOrdersSuitesAsTheRoster(t *testing.T) {
	// Arrange.
	out := failedUnit("e2e:.#00", "e2e", "--- FAIL: TestE (1s)") + failedUnit("ert#00", "ert", "   FAILED  1/1  a (0.1 sec) at test-a.el:1")

	// Act.
	found := readFailing(t, out, testWorktree)

	// Assert.
	if len(found.suites) != 2 || found.suites[0].name != "ert" || found.suites[1].name != "e2e" {
		t.Fatalf("suites in order %v, want ert then e2e", found.suites)
	}
}

func TestRenderSaysWhenNoSuiteCouldBeAttributed(t *testing.T) {
	// Act.
	text := failingTests{}.render(gateFailingIntro, "/state/merge-logs/l-tests-1.log")

	// Assert.
	if !strings.Contains(text, "No failing test could be attributed to a suite: read the archive.") {
		t.Fatalf("text = %q, want the archive pointed to", text)
	}
}

func TestRenderPointsAnUnnamedUnitToItsBlockInTheArchive(t *testing.T) {
	// Arrange.
	found := failingTests{suites: []*failingSuite{{name: "daemon", unnamed: []string{"daemon:vet"}}}}

	// Act.
	text := found.render(gateFailingIntro, "/logs/x.log")

	// Assert.
	if !strings.Contains(text, "the tests of daemon:vet could not be named") || !strings.Contains(text, "grep -n 'daemon:vet' /logs/x.log") {
		t.Fatalf("text = %q, want the unnamed unit and where to read it", text)
	}
}

func TestRenderSaysAnUnnamedUnitsFailureIsNeverARace(t *testing.T) {
	// Arrange.
	found := failingTests{suites: []*failingSuite{{name: "webapp", unnamed: []string{"webapp/sidebar.2#00"}}}}

	// Act.
	text := found.render(gateFailingIntro, "/logs/x.log")

	// Assert.
	for _, want := range []string{"an unhandled error", "its failure is never a race, even when it passes on a rerun, so it must be fixed"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text = %q, want %q", text, want)
		}
	}
}

func TestRenderListsEachGroupsCommandAndTests(t *testing.T) {
	// Arrange.
	selections := func(names []string) []*testrunv1.TestSelection {
		return []*testrunv1.TestSelection{testcases.GoPackage("p", names)}
	}
	found := failingTests{worktree: "/", suites: []*failingSuite{{name: "daemon", groups: []*failingGroup{{selections: selections, names: []string{"TestA", "TestB"}, shown: []string{"TestA", "TestB"}}}}}}

	// Act.
	text := found.render(gateFailingIntro, "/logs/x.log")

	// Assert.
	if !strings.Contains(text, "suite daemon:\n\nrun: "+TestRunCommand+" -go '/p=TestA,TestB'\n- TestA\n- TestB\n") {
		t.Fatalf("text = %q, want the group's command then its tests", text)
	}
}

func TestRenderWritesNoMarkdownHeading(t *testing.T) {
	selections := func(names []string) []*testrunv1.TestSelection {
		return []*testrunv1.TestSelection{testcases.GoPackage("p", names)}
	}
	tests := []struct {
		name  string
		found failingTests
	}{
		{name: "a run with a failing group", found: failingTests{suites: []*failingSuite{{name: "daemon", groups: []*failingGroup{{selections: selections, names: []string{"TestA"}, shown: []string{"TestA"}}}}}}},
		{name: "a run with a unit whose tests could not be named", found: failingTests{suites: []*failingSuite{{name: "daemon", unnamed: []string{"daemon:vet"}}}}},
		{name: "a run with no failure attributed to a suite", found: failingTests{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			text := tt.found.render(gateFailingIntro, "/logs/x.log")

			// Assert: the brief carries the text inline, and the feed draws
			// a line that opens with `#` as a heading.
			for _, line := range strings.Split(text, "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), "#") {
					t.Fatalf("line %q opens with #, want plain text; whole text %q", line, text)
				}
			}
			if !strings.HasPrefix(text, "The failing tests of the merge queue's last test gate run.\nThe whole run is archived at /logs/x.log.\n") {
				t.Fatalf("text = %q, want it to open by naming the run and its archive", text)
			}
		})
	}
}

// failingTestsRun is a run whose worktree is the harness's source directory,
// landing under a config whose tests are Zettel's suites.
func failingTestsRun(t *testing.T, h *harness) *run {
	t.Helper()
	r := ledgeredRun(t, h)
	r.subject = subject{dir: h.sourceD, branch: "feature", targetDir: h.targetD}
	r.target = deployTarget{cfg: localMergeConfig()}
	return r
}

func TestWriteFailingTestsReadsOnlyTheFailingGatesOutput(t *testing.T) {
	// Arrange: the run's log holds a cut gate's failure before this gate's.
	h := newHarness(t)
	r := failingTestsRun(t, h)
	earlier := failedUnit("daemon:internal/merge#00", "daemon", "--- FAIL: TestStale (0.01s)")
	archive := writeArchive(t, earlier+failedUnit("daemon:internal/merge#00", "daemon", "--- FAIL: TestA (0.01s)"))
	r.setGateLog(int64(len(earlier)), int64(len(earlier)))

	// Act.
	body, err := r.writeFailingTests(context.Background(), archive, realRoster(t))

	// Assert.
	if err != nil || !strings.Contains(body, "- TestA") || strings.Contains(body, "TestStale") {
		t.Fatalf("err %v, body %q: want this gate's failure alone", err, body)
	}
}

// writeArchive writes a failing run's archive and answers its path.
func writeArchive(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tests-1.log")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("writing the archive: %v", err)
	}
	return path
}

func TestWriteFailingTestsWritesTheFileAtTheWorktreesRoot(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	r := failingTestsRun(t, h)
	archive := writeArchive(t, failedUnit("daemon:internal/merge#00", "daemon", "--- FAIL: TestA (0.01s)"))

	// Act.
	_, err := r.writeFailingTests(context.Background(), archive, realRoster(t))

	// Assert.
	body, readErr := os.ReadFile(filepath.Join(h.sourceD, FailingTestsFile))
	if err != nil || readErr != nil || !strings.Contains(string(body), "- TestA") {
		t.Fatalf("err %v, read %v, body %q: want TestA written at the worktree's root", err, readErr, body)
	}
}

func TestWriteFailingTestsAnswersTheBodyItWrote(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	r := failingTestsRun(t, h)
	archive := writeArchive(t, failedUnit("daemon:internal/merge#00", "daemon", "--- FAIL: TestA (0.01s)"))

	// Act.
	answered, err := r.writeFailingTests(context.Background(), archive, realRoster(t))

	// Assert.
	written, readErr := os.ReadFile(filepath.Join(h.sourceD, FailingTestsFile))
	if err != nil || readErr != nil || answered != string(written) {
		t.Fatalf("err %v, read %v: answered %q, wrote %q, want the same body", err, readErr, answered, written)
	}
}

func TestWriteFailingTestsExcludesTheFileFromCommits(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	r := failingTestsRun(t, h)
	archive := writeArchive(t, "")

	// Act.
	_, err := r.writeFailingTests(context.Background(), archive, realRoster(t))

	// Assert.
	body, readErr := os.ReadFile(filepath.Join(string(h.repoKey()), "info", "exclude"))
	if err != nil || readErr != nil || !strings.Contains(string(body), "/"+FailingTestsFile+"\n") {
		t.Fatalf("err %v, read %v, exclude %q: want the file excluded", err, readErr, body)
	}
}

func TestWriteFailingTestsExcludesTheFileOnce(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	r := failingTestsRun(t, h)
	archive := writeArchive(t, "")

	// Act.
	for range 2 {
		if _, err := r.writeFailingTests(context.Background(), archive, realRoster(t)); err != nil {
			t.Fatalf("writeFailingTests: %v", err)
		}
	}

	// Assert.
	body, _ := os.ReadFile(filepath.Join(string(h.repoKey()), "info", "exclude"))
	if got := strings.Count(string(body), "/"+FailingTestsFile); got != 1 {
		t.Fatalf("exclude lists the file %d times, want once: %q", got, body)
	}
}

func TestWriteFailingTestsKeepsTheExcludesOwnLines(t *testing.T) {
	// Arrange: the repository's exclude, in its common git directory, whose
	// last line has no newline.
	h := newHarness(t)
	r := failingTestsRun(t, h)
	exclude := filepath.Join(string(h.repoKey()), "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(exclude), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exclude, []byte("*.swp"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act.
	_, err := r.writeFailingTests(context.Background(), writeArchive(t, ""), realRoster(t))

	// Assert.
	body, _ := os.ReadFile(exclude)
	if err != nil || string(body) != "*.swp\n/"+FailingTestsFile+"\n" {
		t.Fatalf("err %v, exclude %q: want the owner's line kept and ours on its own", err, body)
	}
}

func TestWriteFailingTestsFailsLoudlyOnAMissingArchive(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	r := failingTestsRun(t, h)

	// Act.
	_, err := r.writeFailingTests(context.Background(), filepath.Join(t.TempDir(), "gone.log"), realRoster(t))

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "gone.log") {
		t.Fatalf("err = %v, want the missing archive named", err)
	}
}

// fixingBriefValues answers the values the first fixing brief was spliced
// with, failing the test when no fixing brief was composed.
func fixingBriefValues(t *testing.T, h *harness) map[string]string {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, values := range h.briefValues {
		if _, ok := values["failing_tests"]; ok {
			return values
		}
	}
	t.Fatal("no fixing brief was composed")
	return nil
}

func TestAFixingAttemptsBriefNamesTheFailingTestsFile(t *testing.T) {
	// Arrange: one failing gate, then a pass.
	h := newHarness(t)
	landing(h, 1)
	h.runner.runs = nil
	h.gateFails("daemon")
	h.gatePasses("daemon")

	// Act.
	admitted(t, h)

	// Assert.
	if got := fixingBriefValues(t, h)["failing_tests_file"]; got != filepath.Join(h.sourceD, FailingTestsFile) {
		t.Fatalf("failing_tests_file = %q, want the worktree's file", got)
	}
}

func TestAFixingAttemptsBriefCarriesTheFailingTestCasesInline(t *testing.T) {
	// Arrange: one gate failing in one named test, then a pass.
	h := newHarness(t)
	landing(h, 1)
	h.runner.runs = []scriptedRun{{
		Output: failedUnit("daemon:internal/merge#00", "daemon", "--- FAIL: TestInline (0.01s)") +
			"[zettel-tests] ERROR: daemon failed after 4s with exit code 1\n",
		Code: 1,
	}}
	h.gatePasses("daemon")

	// Act.
	admitted(t, h)

	// Assert.
	got := fixingBriefValues(t, h)["failing_tests"]
	written, err := os.ReadFile(filepath.Join(h.sourceD, FailingTestsFile))
	if err != nil || got != string(written) || !strings.Contains(got, "- TestInline") || !strings.Contains(got, TestRunCommand+" -go '"+filepath.Join(h.sourceD, "src", "daemon", "internal", "merge")+"=TestInline'") {
		t.Fatalf("err %v: brief carries %q, file holds %q, want the file's body naming TestInline and its targeted run", err, got, written)
	}
}

func TestAResumedFixingAttemptsBriefCarriesTheFailingTestCasesInline(t *testing.T) {
	// Arrange: a fixing turn no store knows, so the resume submits its brief.
	h := newHarness(t)
	interruptedAt(t, h, atFix(t))
	landsAfterResume(h)

	// Act.
	resume(t, h)

	// Assert.
	if got := fixingBriefValues(t, h)["failing_tests"]; got != resumedFailingTests {
		t.Fatalf("failing_tests = %q, want the resumed attempt's failing test named", got)
	}
}

// TestAResumedFixingAttemptAsksItsTreeNothing pins the resume on the record:
// the tree of a merge a newer daemon took over may not know the suite
// selection (2026-12-25), and one a cut turn left half edited may not compile.
func TestAResumedFixingAttemptAsksItsTreeNothing(t *testing.T) {
	completed, orphaned := promptstate.CloseCompleted, promptstate.CloseOrphaned
	cases := []struct {
		name string
		// turn stands the fixing turn in the store; nil leaves it unknown.
		turn *promptstate.TurnClose
		// briefed is that the attempt's brief is sent (again).
		briefed bool
	}{
		{name: "its turn ended", turn: &completed},
		{name: "its turn was cut and is prompted again", turn: &orphaned, briefed: true},
		{name: "its turn never reached the session", briefed: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the archive is gone too, so nothing can be read again.
			h := newHarness(t)
			interruptedAt(t, h, func(d *progressDoc) {
				atFix(t)(d)
				d.FailingArchive = filepath.Join(t.TempDir(), "gone.log")
			})
			if tc.turn != nil {
				recordTurn(h, tc.turn)
			}
			landsAfterResume(h)

			// Act.
			resume(t, h)

			// Assert.
			if facts := h.footer.last(); facts.State != StateMerged {
				t.Fatalf("facts = %+v, want the resumed merge landed", facts)
			}
			for _, request := range h.selector.requests {
				if request.GetEverySuite() != nil {
					t.Fatalf("requests = %v, want no roster asked of the tree", h.selector.requests)
				}
			}
			if got := h.queue.countOrigin(fixOrigin) > 0; got != tc.briefed {
				t.Fatalf("a fixing brief was sent = %v, want %v", got, tc.briefed)
			}
		})
	}
}

func TestAProgressRecordKeepsTheFailingRunItsAttemptRepairs(t *testing.T) {
	// Arrange.
	want := failingRun{suites: []string{"daemon"}, archive: "/logs/x.log", tail: "tail", tests: "- TestA\n"}
	var doc progressDoc

	// Act.
	doc.setFailingRun(want)
	encoded, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var back progressDoc
	if err := json.Unmarshal(encoded, &back); err != nil {
		t.Fatal(err)
	}

	// Assert.
	if got := back.failingRun(); !reflect.DeepEqual(got, want) {
		t.Fatalf("failing run = %+v, want %+v", got, want)
	}
}

// A record with no failing tests is one a daemon that recorded none wrote:
// the file it put in the worktree is what its attempt was handed.
func TestAResumedFixingAttemptWithNoRecordedTestsReadsTheWorktreesFile(t *testing.T) {
	// Arrange
	h := newHarness(t)
	interruptedAt(t, h, atFixWithNoRecordedTests(t))
	if err := os.WriteFile(filepath.Join(h.sourceD, FailingTestsFile), []byte("- TestFiled\n"), 0o644); err != nil {
		t.Fatalf("writing the file: %v", err)
	}
	landsAfterResume(h)

	// Act
	resume(t, h)

	// Assert
	if got := fixingBriefValues(t, h)["failing_tests"]; got != "- TestFiled\n" {
		t.Fatalf("failing_tests = %q, want the file's body", got)
	}
}

func TestAResumedFixingAttemptWithNoFailingTestsAnywhereFailsLoudly(t *testing.T) {
	tests := []struct {
		name string
		// file is the worktree file's body, nil when there is none.
		file []byte
	}{
		{name: "no file"},
		{name: "an empty file", file: []byte{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			interruptedAt(t, h, atFixWithNoRecordedTests(t))
			if tt.file != nil {
				if err := os.WriteFile(filepath.Join(h.sourceD, FailingTestsFile), tt.file, 0o644); err != nil {
					t.Fatalf("writing the file: %v", err)
				}
			}

			// Act
			resume(t, h)

			// Assert
			if facts := h.footer.last(); facts.State != StateFailed || !strings.Contains(facts.Detail, FailingTestsFile) {
				t.Fatalf("facts = %+v, want a failure naming the failing tests file", facts)
			}
			if rec, ok := h.recordFor("error", "daemon.merge.fault"); !ok || !strings.Contains(fmt.Sprint(rec.Context["summary"]), FailingTestsFile) {
				t.Fatalf("record %+v (found %v), want the fault at ERROR naming the file", rec, ok)
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			for _, values := range h.briefValues {
				if _, ok := values["failing_tests"]; ok {
					t.Fatalf("a fixing brief was composed with no failing tests: %v", values)
				}
			}
		})
	}
}

// A RESUMED FIX ASKS THE WORKTREE'S TREE NOTHING: it has not been rebased, so
// it may be older than the daemon (2026-12-25, land-editor-stalls). The only
// queries are the gate's, over the changed paths.
func TestAResumedFixingAttemptAsksNoTreeForItsRoster(t *testing.T) {
	// Arrange
	h := newHarness(t)
	interruptedAt(t, h, atFix(t))
	landsAfterResume(h)

	// Act
	resume(t, h)

	// Assert
	for _, request := range h.selector.requests {
		if request.GetEverySuite() != nil {
			t.Fatalf("queries = %v, want none for every suite", h.selector.requests)
		}
	}
}

func TestAResumedFixingAttemptPutsItsFailingTestsBackInTheWorktree(t *testing.T) {
	// Arrange: the record holds the tests and the worktree holds no file.
	h := newHarness(t)
	interruptedAt(t, h, atFix(t))
	landsAfterResume(h)

	// Act
	resume(t, h)

	// Assert
	body, err := os.ReadFile(filepath.Join(h.sourceD, FailingTestsFile))
	if err != nil || string(body) != resumedFailingTests {
		t.Fatalf("file = %q, %v; want the recorded tests", body, err)
	}
}

func TestAResumedFixingAttemptPromptedAgainIsHandedTheSameFailingTests(t *testing.T) {
	// Arrange: the fixing turn was reconciled with no terminal.
	h := newHarness(t)
	interruptedAt(t, h, atFix(t))
	orphaned := promptstate.CloseOrphaned
	recordTurn(h, &orphaned)
	landsAfterResume(h)

	// Act
	resume(t, h)

	// Assert
	h.mu.Lock()
	defer h.mu.Unlock()
	var handed []string
	for _, values := range h.briefValues {
		if tests, ok := values["failing_tests"]; ok {
			handed = append(handed, tests)
		}
	}
	if len(handed) == 0 || handed[len(handed)-1] != resumedFailingTests {
		t.Fatalf("briefs were handed %q, want the recorded tests again", handed)
	}
}

func TestACutFixingAttemptPutsItsFailingTestsBackBeforeItIsPromptedAgain(t *testing.T) {
	// Arrange: the cut turn left the file changed, and the repeated prompt
	// stops at its brief, so only what precedes it can restore the file.
	h := newHarness(t)
	r := failingTestsRun(t, h)
	path := filepath.Join(r.subject.dir, FailingTestsFile)
	if err := os.WriteFile(path, []byte("changed by the cut turn"), 0o644); err != nil {
		t.Fatalf("writing the file: %v", err)
	}
	stopped := errors.New("no brief")
	r.o.deps.Briefs = func(string, map[string]string) (string, error) { return "", stopped }
	ctx := context.Background()

	// Act
	_, err := r.fixSettled(ctx, r.openTab(ctx, TabFixes), 1, 1, failingRun{suites: []string{"daemon"}, tests: resumedFailingTests}, "master", promptstate.CloseOrphaned, false)

	// Assert
	if !errors.Is(err, stopped) {
		t.Fatalf("err = %v, want the repeated prompt's brief refused", err)
	}
	if body, err := os.ReadFile(path); err != nil || string(body) != resumedFailingTests {
		t.Fatalf("file = %q, %v; want the attempt's failing tests", body, err)
	}
}

func TestAFixingAttemptsRecordHoldsTheFailingTestsItWasHanded(t *testing.T) {
	// Arrange: one failing gate, then a pass.
	h := newHarness(t)
	landing(h, 1)
	h.runner.runs = nil
	h.gateFails("daemon")
	h.gatePasses("daemon")

	// Act
	admitted(t, h)

	// Assert
	handed := fixingBriefValues(t, h)["failing_tests"]
	h.db.mu.Lock()
	defer h.db.mu.Unlock()
	for _, p := range h.db.progressHistory {
		var doc progressDoc
		if err := json.Unmarshal(p.Document, &doc); err != nil {
			t.Fatalf("decoding the record: %v", err)
		}
		if doc.Step == TabFixes && doc.FailingTests == handed && handed != "" {
			return
		}
	}
	t.Fatalf("no record of the fixing attempt holds its failing tests %q", handed)
}

func TestAFixingAttemptWritesTheFailingTestsBeforeItsBrief(t *testing.T) {
	// Arrange: one failing gate, then a pass.
	h := newHarness(t)
	landing(h, 1)
	h.runner.runs = nil
	h.gateFails("daemon")
	h.gatePasses("daemon")

	// Act.
	admitted(t, h)

	// Assert.
	if _, err := os.Stat(filepath.Join(h.sourceD, FailingTestsFile)); err != nil {
		t.Fatalf("the failing tests file is not in the worktree: %v", err)
	}
}

func TestRenderRunsEveryFailingTestInOneCommand(t *testing.T) {
	// Arrange.
	out := failedUnit("daemon:internal/merge#00", "daemon", "--- FAIL: TestA (0.01s)") +
		failedUnit("ert#00", "ert", "   FAILED  1/2  zettel-workspace-a (0.1 sec) at test-core.el:12")

	// Act.
	text := readFailing(t, out, testWorktree).render(gateFailingIntro, "/logs/x.log")

	// Assert.
	// In roster order: the ERT suite before the daemon's.
	want := "\nrun all: " + TestRunCommand + " -ert '/wt/src/emacs/lisp/test-core.el=zettel-workspace-a' -go '/wt/src/daemon/internal/merge=TestA'\n"
	if !strings.Contains(text, want) {
		t.Fatalf("text = %q, want the one command running every failing test: %q", text, want)
	}
}

func TestReadFailingTestsGathersAPackagesFailuresAcrossItsChunks(t *testing.T) {
	// Arrange: one package's tests failed in two chunks.
	out := failedUnit("daemon:internal/merge#00", "daemon", "--- FAIL: TestA (0.01s)") +
		failedUnit("daemon:internal/merge#01", "daemon", "--- FAIL: TestZ (0.01s)")

	// Act.
	s := suiteOf(t, readFailing(t, out, testWorktree), "daemon")

	// Assert.
	if len(s.groups) != 1 || !strings.HasSuffix(s.groups[0].command(testWorktree), "=TestA,TestZ'") {
		t.Fatalf("groups = %+v, want one command naming both chunks' failures", s.groups)
	}
}

// killedLine is the runner's line ending the output of UNIT, which it killed.
func killedLine(unit string) string {
	return "[zettel-tests] 2026-12-26T09:41:05.911-05:00 unit " + unit + " was KILLED: it hung: past its time limit of 1m33s. A unit that legitimately got slower is re-measured with -remeasure."
}

func TestReadFailingTestsNamesWhatAGoUnitCutShortWasRunning(t *testing.T) {
	const unit = "daemon:internal/merge#00"
	cut := func(names ...string) []string {
		for i, n := range names {
			names[i] = n + cutOffMark
		}
		return names
	}
	tests := []struct {
		name         string
		lines        []string
		wantShown    []string
		wantRun      string // the names the command runs
		wantCutShort bool
		wantUnnamed  bool
	}{
		{name: "a named failure and a hung test",
			lines:     []string{"=== RUN   TestA", "--- FAIL: TestA (0.00s)", "=== RUN   TestB", "--- PASS: TestB (0.00s)", "=== RUN   TestHung", "SIGQUIT: quit", killedLine(unit)},
			wantShown: append([]string{"TestA"}, cut("TestHung")...), wantRun: "TestA,TestHung", wantCutShort: true},
		{name: "a hang alone",
			lines:     []string{"=== RUN   TestB", "--- PASS: TestB (0.00s)", "=== RUN   TestHung", killedLine(unit)},
			wantShown: cut("TestHung"), wantRun: "TestHung", wantCutShort: true},
		{name: "a panic in the test, which go settles as failed",
			lines:     []string{"=== RUN   TestA", "--- FAIL: TestA (0.00s)", "panic: boom [recovered]", "goroutine 7 [running]:"},
			wantShown: []string{"TestA"}, wantRun: "TestA", wantCutShort: true},
		{name: "a panic mid-test on another goroutine, which go settles nothing for",
			lines:     []string{"=== RUN   TestA", "panic: boom", "goroutine 9 [running]:"},
			wantShown: cut("TestA"), wantRun: "TestA", wantCutShort: true},
		{name: "go's own timeout",
			lines:     []string{"=== RUN   TestA", "panic: test timed out after 10m0s", "running tests:", "\tTestA (10m0s)"},
			wantShown: cut("TestA"), wantRun: "TestA", wantCutShort: true},
		{name: "an unfinished subtest, listed with its parent and run alone",
			lines:     []string{"=== RUN   TestA", "=== RUN   TestA/one", "=== RUN   TestA/two", killedLine(unit)},
			wantShown: cut("TestA", "TestA/two"), wantRun: "TestA/two", wantCutShort: true},
		{name: "a nested subtest whose parent's sibling started is settled with it",
			lines:     []string{"=== RUN   TestA", "=== RUN   TestA/one", "=== RUN   TestA/one/x", "=== RUN   TestA/two", killedLine(unit)},
			wantShown: cut("TestA", "TestA/two"), wantRun: "TestA/two", wantCutShort: true},
		{name: "a parallel test still paused was not running",
			lines:     []string{"=== RUN   TestP", "=== PAUSE TestP", "=== RUN   TestQ", "=== PAUSE TestQ", "=== CONT  TestQ", killedLine(unit)},
			wantShown: cut("TestQ"), wantRun: "TestQ", wantCutShort: true},
		{name: "every parallel test that went on was running",
			lines:     []string{"=== RUN   TestP", "=== PAUSE TestP", "=== RUN   TestQ", "=== PAUSE TestQ", "=== CONT  TestP", "=== CONT  TestQ", killedLine(unit)},
			wantShown: cut("TestP", "TestQ"), wantRun: "TestP,TestQ", wantCutShort: true},
		{name: "a verdict after output with no newline settles its test",
			lines:     []string{"=== RUN   TestP", "=== PAUSE TestP", "=== CONT  TestP", "no newline--- PASS: TestP (0.00s)", "=== RUN   TestHung", killedLine(unit)},
			wantShown: cut("TestHung"), wantRun: "TestHung", wantCutShort: true},
		{name: "a unit killed with no test running stays unnamed",
			lines: []string{"=== RUN   TestB", "--- PASS: TestB (0.00s)", killedLine(unit)}, wantUnnamed: true},
		{name: "a finished unit is only its failures",
			lines:     []string{"=== RUN   TestA", "--- FAIL: TestA (0.01s)", "=== RUN   TestGlued", "x--- PASS: TestGlued (0.00s) y", "FAIL"},
			wantShown: []string{"TestA"}, wantRun: "TestA"},
		{name: "a finished unit that prints another unit's kill is only its failures",
			lines:     []string{"=== RUN   TestA", killedLine("hang"), "--- FAIL: TestA (0.01s)", "FAIL"},
			wantShown: []string{"TestA"}, wantRun: "TestA"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			s := suiteOf(t, readFailing(t, failedUnit(unit, "daemon", tt.lines...), testWorktree), "daemon")

			// Assert
			var shown []string
			command := ""
			for _, g := range s.groups {
				shown = append(shown, g.shown...)
				command = g.command(testWorktree)
			}
			if !slices.Equal(shown, tt.wantShown) || (tt.wantRun != "" && !strings.HasSuffix(command, "="+tt.wantRun+"'")) {
				t.Fatalf("shown %q, command %q; want %q, running %s", shown, command, tt.wantShown, tt.wantRun)
			}
			if got := slices.Equal(s.cutShort, []string{unit}); got != tt.wantCutShort {
				t.Fatalf("cut short = %q, want %v", s.cutShort, tt.wantCutShort)
			}
			if got := slices.Equal(s.unnamed, []string{unit}); got != tt.wantUnnamed {
				t.Fatalf("unnamed = %q, want %v", s.unnamed, tt.wantUnnamed)
			}
		})
	}
}

func TestAKilledUnitOfAnotherKindIsCutShortToo(t *testing.T) {
	// Arrange.
	out := failedUnit("webapp#00", "webapp", " FAIL  test/link.test.ts > links > opens a file", killedLine("webapp#00"))

	// Act.
	s := suiteOf(t, readFailing(t, out, testWorktree), "webapp")

	// Assert.
	if len(s.groups) != 1 || !slices.Equal(s.cutShort, []string{"webapp#00"}) {
		t.Fatalf("suite = %+v, want its named failure and the unit cut short", s)
	}
}

func TestACutOffTestIsRecordedForTheRerun(t *testing.T) {
	// Arrange.
	const unit = "daemon:internal/merge#00"
	out := failedUnit(unit, "daemon", "--- FAIL: TestA (0.00s)", "=== RUN   TestHung", killedLine(unit))

	// Act.
	got := readFailing(t, out, caseWorktree(t)).cases()

	// Assert.
	want := []*testrunv1.TestSelection{testcases.GoPackage("src/daemon/internal/merge", []string{"TestA"}), testcases.GoPackage("src/daemon/internal/merge", []string{"TestHung"})}
	if !slices.EqualFunc(got, want, func(a, b *testrunv1.TestSelection) bool { return testcases.Key(a) == testcases.Key(b) }) {
		t.Fatalf("cases = %v, want %v", got, want)
	}
}

func TestRenderSaysAUnitWasCutShort(t *testing.T) {
	// Arrange.
	const unit = "daemon:internal/merge#00"
	found := readFailing(t, failedUnit(unit, "daemon", "--- FAIL: TestA (0.00s)", "=== RUN   TestHung", killedLine(unit)), testWorktree)

	// Act.
	text := found.render(gateFailingIntro, "/logs/x.log")

	// Assert.
	for _, want := range []string{
		"\n- TestA\n- TestHung (cut off: it was running when its unit ended, and has no verdict)\n",
		"\ncut short: " + unit + " was killed, crashed, panicked or timed out before it finished, so its remaining tests did not run",
		"never a race, even when its tests named here pass on a rerun",
		"grep -n 'daemon:internal/merge#00' /logs/x.log",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("text = %q, want %q", text, want)
		}
	}
}

// THE RACE READING: every test the gate's events name failed passed on its
// inputs, so only the archive says whether the unit's failure was theirs.
func TestAUnitCutShortIsNeverOnlyRaces(t *testing.T) {
	const id = "daemon:x#00" // unit's
	finished := failedUnit(id, "daemon", "=== RUN   TestRacy", "--- FAIL: TestRacy (0.00s)", "FAIL")
	hung := failedUnit(id, "daemon", "--- FAIL: TestRacy (0.00s)", "=== RUN   TestHung", killedLine(id))
	tests := []struct {
		name     string
		archive  string
		noFile   bool
		want     bool
		wantErr  bool
		wantLogs int
	}{
		{name: "a unit that finished", archive: finished, want: true},
		{name: "a unit that hung", archive: hung, wantLogs: 1},
		{name: "a unit that panicked", archive: failedUnit(id, "daemon", "=== RUN   TestRacy", "--- FAIL: TestRacy (0.00s)", "panic: boom [recovered]"), wantLogs: 1},
		{name: "a unit that finished after an earlier gate's hung", archive: hung + finished, want: true},
		{name: "an archive that cannot be read", noFile: true, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			r := failingTestsRun(t, h)
			events := writeEvents(t, unit("daemon", "d1", "boom", "!TestRacy"))
			r.failedArchive = strings.TrimSuffix(events, "-events.log") + ".log"
			if !tt.noFile {
				if err := os.WriteFile(r.failedArchive, []byte(tt.archive), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			// The gate's named failure is found a race by the repair's rerun.
			name, err := h.o.workspaceName(context.Background(), opRaceFinding, r.ws)
			if err != nil {
				t.Fatal(err)
			}
			h.o.observeGateRaces(context.Background(), r.repo, name, events, r.failedArchive, time.Unix(1, 0))
			if err := h.o.promoteRaces(context.Background(), r.repo, []deploystate.TestPass{{Ref: racyRef, InputsDigest: "d1"}}, nil); err != nil {
				t.Fatal(err)
			}

			// Act
			got, err := r.racesOnly(context.Background())

			// Assert
			if got != tt.want || (err != nil) != tt.wantErr {
				t.Fatalf("racesOnly = (%v, %v), want %v and an error %v", got, err, tt.want, tt.wantErr)
			}
			logged := h.recordsFor("info", opRaceFinding, "the failed gate had units cut short before their tests ended, which no race explains")
			if len(logged) != tt.wantLogs {
				t.Fatalf("records %+v, want %d", logged, tt.wantLogs)
			}
		})
	}
}

func TestDeepest(t *testing.T) {
	cases := []struct {
		name  string
		names []string
		want  []string
	}{
		{name: "a parent failed by its subtest", names: []string{"TestA/x/y", "TestA/x", "TestA"}, want: []string{"TestA/x/y"}},
		{name: "siblings each kept", names: []string{"TestA/x", "TestA/y", "TestA", "TestB"}, want: []string{"TestA/x", "TestA/y", "TestB"}},
		{name: "a name sharing a prefix is no parent", names: []string{"TestAB", "TestA"}, want: []string{"TestAB", "TestA"}},
		{name: "a repeat named once", names: []string{"TestA", "TestA"}, want: []string{"TestA"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act.
			got := deepest(tc.names)

			// Assert.
			if !slices.Equal(got, tc.want) {
				t.Fatalf("deepest = %q, want %q", got, tc.want)
			}
		})
	}
}

// THE FIXING AGENT IS NEVER HANDED A HAND-RUN TEST COMMAND: tools/test/background.sh
// refuses every test run the daemon did not start.
func TestNoFailingTestCommandRunsATestByHand(t *testing.T) {
	// Arrange: a failure of every kind of suite.
	out := failedUnit("daemon:internal/merge#00", "daemon", "--- FAIL: TestA (0.01s)") +
		failedUnit("e2e:.#00", "e2e", "--- FAIL: TestE (1.00s)") +
		failedUnit("ert#00", "ert", "   FAILED  1/2  zettel-workspace-a (0.1 sec) at test-core.el:12") +
		failedUnit("webapp#00", "webapp", " FAIL  test/a.test.ts > b") +
		failedUnit("background-harness", "background-harness", "  FAIL: x")

	// Act.
	text := readFailing(t, out, testWorktree).render(gateFailingIntro, "/logs/x.log")

	// Assert.
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "run") && !strings.Contains(line, ": "+TestRunCommand+" ") {
			t.Fatalf("line %q runs tests by hand, want %s", line, TestRunCommand)
		}
	}
}

// caseWorktree is a worktree holding the daemon package internal/merge.
func caseWorktree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "src", "daemon", "internal", "merge"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAFailingRunsCasesAreEachTestItNamesAndEachUnitItCouldNot(t *testing.T) {
	const merge = "src/daemon/internal/merge"
	tests := []struct {
		name string
		out  string
		ran  []*testrunv1.TestRunUnitEnded
		want []*testrunv1.TestSelection
	}{
		{name: "each failing Go test, a subtest's as its top-level test",
			out:  failedUnit("daemon:internal/merge#00", "daemon", "--- FAIL: TestA (0.01s)", "    --- FAIL: TestB/one_case (0.00s)", "--- FAIL: TestB (0.01s)"),
			want: []*testrunv1.TestSelection{testcases.GoPackage(merge, []string{"TestA"}), testcases.GoPackage(merge, []string{"TestB"})}},
		{name: "each failing vitest test", out: failedUnit("webapp#00", "webapp", " FAIL  test/feed.test.ts > feed > draws a row"),
			ran:  []*testrunv1.TestRunUnitEnded{vitestRan("webapp#00", "webapp", "test/feed.test.ts > feed > draws a row")},
			want: []*testrunv1.TestSelection{testcases.VitestFile("src/webapp/test/feed.test.ts", "feed draws a row")}},
		{name: "each failing ERT test", out: failedUnit("ert#00", "ert", "   FAILED  1/2  zettel-workspace-a (0.1 sec) at test-core.el:12"),
			want: []*testrunv1.TestSelection{testcases.ErtFile("src/emacs/lisp/test-core.el", []string{"zettel-workspace-a"})}},
		{name: "a failing harness, whole", out: failedUnit("background-harness", "background-harness", "FAIL - the pipe"),
			want: []*testrunv1.TestSelection{testcases.Harness("tools/test/test-background.sh", nil)}},
		{name: "an unnamed unit of a Go package in the tree, as its package", out: failedUnit("daemon:internal/merge:vet", "daemon", "vet: broken"),
			want: []*testrunv1.TestSelection{testcases.GoPackage(merge, nil)}},
		{name: "an unnamed unit naming no package in the tree, as its suite", out: failedUnit("daemon:build", "daemon", "build: broken"),
			want: []*testrunv1.TestSelection{testcases.Suite("daemon")}},
		{name: "an unnamed unit of a suite that is not Go, as its suite", out: failedUnit("webapp:typecheck", "webapp", "error TS2322"),
			want: []*testrunv1.TestSelection{testcases.Suite("webapp")}},
		{name: "a vitest unit whose every test passed but for an unhandled error, as its suite",
			out:  failedUnit("webapp/sidebar.2#00", "webapp", " \u2713 test/sidebar/roster.test.ts (373 tests) 6242ms", " Unhandled Errors ", "Error: the webapp logger is not installed", " Test Files  26 passed (26)", "      Tests  1515 passed (1515)", "     Errors  1 error"),
			want: []*testrunv1.TestSelection{testcases.Suite("webapp")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			found := readFailingRan(t, tt.out, caseWorktree(t), tt.ran...)

			// Act
			got := found.cases()

			// Assert
			if !slices.EqualFunc(got, tt.want, func(a, b *testrunv1.TestSelection) bool { return testcases.Key(a) == testcases.Key(b) }) {
				t.Fatalf("cases = %v, want %v", got, tt.want)
			}
		})
	}
}

// THE BRIEF AND THE RECORD READ ONE SHAPE: every command the brief gives is
// the flags testcases spells for the group's own selections, the selections
// the record takes, so the two never name different tests.
func TestTheBriefsCommandsSpellTheSelectionsTheRecordTakes(t *testing.T) {
	// Arrange
	found := readFailing(t, failedUnit("daemon:internal/merge#00", "daemon", "--- FAIL: TestA (0.01s)"), testWorktree)
	g := suiteOf(t, found, "daemon").groups[0]

	// Act
	command := g.command(testWorktree)

	// Assert
	var want []string
	for _, sel := range g.selections(g.names) {
		want = append(want, testcases.Flags(testWorktree, sel)...)
	}
	if command != TestRunCommand+" "+strings.Join(want, " ") || len(found.cases()) != 1 {
		t.Fatalf("command %q, cases %v; want the flags of the group's own selections", command, found.cases())
	}
}

func TestWriteFailingTestsRecordsTheRunsCasesForTheWorkspace(t *testing.T) {
	// Arrange
	h := newHarness(t)
	r := failingTestsRun(t, h)
	archive := writeArchive(t, failedUnit("daemon:internal/merge#00", "daemon", "--- FAIL: TestA (0.01s)"))

	// Act
	_, err := r.writeFailingTests(context.Background(), archive, realRoster(t))

	// Assert
	want := []*testrunv1.TestSelection{testcases.GoPackage("src/daemon/internal/merge", []string{"TestA"})}
	got := h.db.testCases[r.ws]
	if err != nil || !slices.EqualFunc(got, want, func(a, b *testrunv1.TestSelection) bool { return testcases.Key(a) == testcases.Key(b) }) {
		t.Fatalf("err %v, recorded %v; want %v", err, got, want)
	}
}

func TestWriteFailingTestsThatCannotRecordItsCasesWritesNothing(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.db.recordCasesErr = errors.New("disk I/O error")
	r := failingTestsRun(t, h)
	archive := writeArchive(t, failedUnit("daemon:internal/merge#00", "daemon", "--- FAIL: TestA (0.01s)"))

	// Act
	_, err := r.writeFailingTests(context.Background(), archive, realRoster(t))

	// Assert
	if !errors.Is(err, h.db.recordCasesErr) {
		t.Fatalf("err = %v, want the record's failure", err)
	}
	if _, statErr := os.Stat(filepath.Join(h.sourceD, FailingTestsFile)); !os.IsNotExist(statErr) {
		t.Fatalf("the failing tests file stands (%v), want nothing written", statErr)
	}
	rec, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.merge.fixes"})
	if !ok || rec.Context[dlog.KeyWorkspaceID] != string(r.ws) || rec.Context["archive"] != archive || rec.Context["cause"] == nil {
		t.Fatalf("records = %v; want the failed record logged with the workspace, the archive and the cause", h.logs.Records())
	}
}
