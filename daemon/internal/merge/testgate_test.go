package merge

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	frontendv1 "zettel/proto/frontend/v1"
	"zettel/testrun/runline"

	"zettel/daemon/internal/paint"
)

// reusedLine is the runner's line for a suite an earlier run's pass covers,
// exactly as testrun prints it (tools/test/runner/internal/reuse.Report pins the same
// literal).
const reusedLine = "[zettel-tests] daemon: reused a green run (inputs 4ad2933f8e55, passed 2026-10-14 23:37 on master 0123456789 with uncommitted changes)"

// TestParseSuiteStatesReadsTheScriptsOwnLines covers the parse contract: the
// gate reads the per-suite lines tools/test/test-all.sh prints, whatever log prefix
// decorates them.
func TestParseSuiteStatesReadsTheScriptsOwnLines(t *testing.T) {
	tests := []struct {
		name  string
		line  string
		suite string
		want  suiteState
	}{
		{
			name:  "a pass line",
			line:  "[zettel-tests] daemon: passed in 12s",
			suite: "daemon",
			want:  suiteStatePassed,
		},
		{
			name:  "a failure line with its exit code",
			line:  "[zettel-tests] ERROR: daemon failed after 12s with exit code 1",
			suite: "daemon",
			want:  suiteStateFailed,
		},
		{
			// The script has always printed milliseconds; a whole-seconds-only
			// pattern never matched a real run.
			name:  "a pass line in the script's own decimal seconds",
			line:  "[zettel-tests] daemon: passed in 28.392s",
			suite: "daemon",
			want:  suiteStatePassed,
		},
		{
			name:  "a failure line in the script's own decimal seconds",
			line:  "[zettel-tests] ERROR: webapp failed after 196.514s with exit code 1",
			suite: "webapp",
			want:  suiteStateFailed,
		},
		{
			name:  "a failure of a unit that could not start",
			line:  "[zettel-tests] ERROR: shim failed after 0.000s with exit code -1",
			suite: "shim",
			want:  suiteStateFailed,
		},
		{
			name:  "a skip line",
			line:  "[zettel-tests] webapp: not selected by --suites, skipping",
			suite: "webapp",
			want:  suiteStateSkipped,
		},
		{
			name:  "a reused line",
			line:  reusedLine,
			suite: "daemon",
			want:  suiteStateReused,
		},
		{
			name:  "a starting line",
			line:  "[zettel-tests] daemon: starting",
			suite: "daemon",
			want:  suiteStateRunning,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: one line of the script's output.
			output := tc.line + "\n"

			// Act.
			states := parseSuiteStates(output)

			// Assert.
			if got, seen := states[tc.suite]; !seen || got != tc.want {
				t.Fatalf("%q parsed to %v (seen %v), want %v", tc.line, got, seen, tc.want)
			}
		})
	}
}

// TestParseSuiteStatesLetsALaterLineWin covers a suite reported skipped and then
// run: the run is what happened.
func TestParseSuiteStatesLetsALaterLineWin(t *testing.T) {
	tests := []struct {
		name, output string
		want         suiteState
	}{
		{name: "pass after skip", output: "[zettel-tests] daemon: not selected by --suites, skipping\n[zettel-tests] daemon: passed in 3s\n", want: suiteStatePassed},
		{name: "skip after pass", output: "[zettel-tests] daemon: passed in 3s\n[zettel-tests] daemon: not selected by --suites, skipping\n", want: suiteStateSkipped},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			states := parseSuiteStates(tt.output)

			// Assert
			if states["daemon"] != tt.want {
				t.Fatalf("the suite reads %v, want %v", states["daemon"], tt.want)
			}
		})
	}
}

// TestAnUnsettledSuiteKeepsItsStandingAtTheRunsEnd covers a selected suite
// the output never settled: one the script was killed under stays running,
// and one the runner never started stays waiting. Neither is a pass.
func TestAnUnsettledSuiteKeepsItsStandingAtTheRunsEnd(t *testing.T) {
	tests := []struct {
		name   string
		output string
		want   any
	}{
		{name: "a suite started and never settled stays running",
			output: "[zettel-tests] webapp: starting\n[zettel-tests] daemon: passed in 3s\n",
			want:   &frontendv1.FeedMergeTestSuite_Running{}},
		{name: "a suite never started stays waiting",
			output: "[zettel-tests] daemon: passed in 3s\n",
			want:   &frontendv1.FeedMergeTestSuite_Waiting{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a gate whose output settles only one of two selected suites.
			h := newHarness(t)

			// Act.
			rows, err := h.o.paintSuites([]string{"daemon", "webapp"}, tt.output)

			// Assert.
			if err != nil {
				t.Fatalf("painting: %v", err)
			}
			var webapp *frontendv1.FeedMergeTestSuite
			for _, row := range rows {
				if row.GetName() == "webapp" {
					webapp = row
				}
			}
			if webapp == nil {
				t.Fatal("the unsettled suite drew no row")
			}
			if fmt.Sprintf("%T", webapp.GetState()) != fmt.Sprintf("%T", tt.want) {
				t.Fatalf("the unsettled suite is %T, want %T", webapp.GetState(), tt.want)
			}
		})
	}
}

// TestSkippedSuiteDrawsNoRow covers the other side: a suite --suites left out was
// never selected, so it is not a state the tab draws.
func TestSkippedSuiteDrawsNoRow(t *testing.T) {
	// Arrange: a run that skipped one of the named suites.
	h := newHarness(t)

	// Act.
	rows, err := h.o.paintSuites([]string{"daemon", "webapp"},
		"[zettel-tests] daemon: passed in 3s\n[zettel-tests] webapp: not selected by --suites, skipping\n")

	// Assert.
	if err != nil {
		t.Fatalf("painting: %v", err)
	}
	if len(rows) != 1 || rows[0].GetName() != "daemon" {
		t.Fatalf("the tab drew %d row(s), want the run suite alone", len(rows))
	}
}

// TestSuiteOutputIsAttributedToTheSuiteItPrecedes covers the split for a run
// that prints no unit brackets: a line belongs to the suite whose terminal
// comes next.
func TestSuiteOutputIsAttributedToTheSuiteItPrecedes(t *testing.T) {
	// Arrange: two suites' output, interleaved by nothing.
	output := "building daemon\n[zettel-tests] daemon: passed in 3s\n" +
		"building webapp\n[zettel-tests] webapp: passed in 4s\n"

	// Act.
	sections := splitSuiteOutput(output, []string{"daemon", "webapp"})

	// Assert.
	if !strings.Contains(sections["daemon"], "building daemon") || strings.Contains(sections["daemon"], "building webapp") {
		t.Fatalf("the daemon section is %q, want only its own lines", sections["daemon"])
	}
	if !strings.Contains(sections["webapp"], "building webapp") {
		t.Fatalf("the webapp section is %q, want its own lines", sections["webapp"])
	}
}

// TestInterleavedUnitBlocksAreAttributedToTheirOwnSuites covers the runner's
// real shape: units of different suites finish interleaved, each block
// bracketed by its begin line and its own verdict line.
func TestInterleavedUnitBlocksAreAttributedToTheirOwnSuites(t *testing.T) {
	// Arrange: daemon and webapp units interleaved, a cancelled e2e chunk, and
	// planner noise that names no suite.
	output := strings.Join([]string{
		"[zettel-tests] plan: 3 units on 14 core slots",
		"[zettel-tests] daemon: starting",
		"[zettel-tests] webapp: starting",
		"[zettel-tests] unit webapp#00 [webapp] output:",
		"webapp chunk zero",
		"[zettel-tests] unit webapp#00 [webapp] ok, 3.000s wall, 2.000s cpu",
		"[zettel-tests] unit daemon:internal/x [daemon] output:",
		"daemon package x",
		"[zettel-tests] ERROR: unit daemon:internal/x [daemon] FAILED with exit code 1 after 2.000s",
		"[zettel-tests] ERROR: daemon failed after 2.000s with exit code 1",
		"[zettel-tests] unit webapp#01 [webapp] output:",
		"webapp chunk one",
		"[zettel-tests] unit webapp#01 [webapp] ok, 4.000s wall, 2.000s cpu",
		"[zettel-tests] webapp: passed in 4.000s",
		"[zettel-tests] ERROR: unit e2e#00 [e2e] NOT RUN: its dependency e2e:build did not pass",
	}, "\n")

	// Act
	sections := splitSuiteOutput(output, []string{"daemon", "webapp", "e2e"})

	// Assert
	for suite, want := range map[string][]string{
		"daemon": {"daemon: starting", "daemon package x", "daemon failed after"},
		"webapp": {"webapp: starting", "webapp chunk zero", "webapp chunk one", "webapp: passed in"},
		"e2e":    {"unit e2e#00 [e2e] NOT RUN"},
	} {
		for _, w := range want {
			if !strings.Contains(sections[suite], w) {
				t.Errorf("the %s section lacks %q:\n%s", suite, w, sections[suite])
			}
		}
	}
	if strings.Contains(sections["daemon"], "webapp chunk") || strings.Contains(sections["webapp"], "daemon package") {
		t.Fatalf("a section carries another suite's block:\ndaemon:\n%s\nwebapp:\n%s", sections["daemon"], sections["webapp"])
	}
}

func TestABlockOfAUnitStoppedWithItsRunEndsAtThatLine(t *testing.T) {
	// Arrange: two units of different suites stopped with the run. The first
	// one's output names the other's end, which closes nothing of its own.
	output := strings.Join([]string{
		"[zettel-tests] unit daemon:x#00 [daemon] output:",
		"unit webapp#00 (webapp) was stopped with the run",
		"daemon's last line",
		"[zettel-tests] unit daemon:x#00 (daemon) was stopped with the run, so it has no verdict",
		"[zettel-tests] unit webapp#00 [webapp] output:",
		"webapp's last line",
		"[zettel-tests] unit webapp#00 (webapp) was stopped with the run, so it has no verdict",
	}, "\n")

	// Act
	sections := splitSuiteOutput(output, []string{"daemon", "webapp"})

	// Assert
	lines := strings.Split(output, "\n")
	if want := strings.Join(lines[:4], "\n"); sections["daemon"] != want {
		t.Errorf("the daemon section is\n%s\nwant\n%s", sections["daemon"], want)
	}
	if want := strings.Join(lines[4:], "\n"); sections["webapp"] != want {
		t.Errorf("the webapp section is\n%s\nwant\n%s", sections["webapp"], want)
	}
}

func TestWhatTheRunnerSaysOfAUnitBelongsToItsSuite(t *testing.T) {
	tests := []struct {
		name, line, suite string
	}{
		{name: "a unit that could not start", line: "[zettel-tests] ERROR: unit daemon:x (daemon) could not start: no such file", suite: "daemon"},
		{name: "a killed unit", line: "[zettel-tests] ERROR: unit daemon:x (daemon) used no CPU for 3m0s and is killed", suite: "daemon"},
		{name: "a word in parentheses that is no selected suite", line: "[zettel-tests] unit daemon:x (again) waits", suite: "webapp"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: another suite settles between the line and the daemon's end.
			output := tt.line + "\n[zettel-tests] webapp: passed in 4s\n[zettel-tests] ERROR: daemon failed after 5s with exit code 1\n"

			// Act
			sections := splitSuiteOutput(output, []string{"daemon", "webapp"})

			// Assert
			for suite, section := range sections {
				if got, want := strings.Contains(section, tt.line), suite == tt.suite; got != want {
					t.Errorf("the %s section holds the line: %v, want %v:\n%s", suite, got, want, section)
				}
			}
		})
	}
}

// TestClampTailStartsOnALineBoundary covers the excerpt the brief carries: it
// starts at a line rather than mid-word.
func TestClampTailStartsOnALineBoundary(t *testing.T) {
	// Arrange: output longer than the clamp.
	output := "first line that is long enough to be cut\nsecond line\nthird line\n"

	// Act.
	tail := clampTail(output, 25)

	// Assert.
	if strings.HasPrefix(tail, "first") {
		t.Fatalf("the tail is %q, want it clamped", tail)
	}
	if strings.Contains(tail, "cut\n") {
		t.Fatalf("the tail is %q, want it to start on a line boundary", tail)
	}
}

// TestClampTailKeepsShortOutputWhole covers the ordinary case: nothing is cut
// when nothing needs to be.
func TestClampTailKeepsShortOutputWhole(t *testing.T) {
	// Arrange: output within the clamp.
	output := "all of it\n"

	// Act.
	tail := clampTail(output, 4000)

	// Assert.
	if tail != output {
		t.Fatalf("the tail is %q, want the whole output", tail)
	}
}

// countsOutput is a run of webapp's three units: one passed, one failed, one
// still to report.
const countsOutput = "[zettel-tests] webapp: starting\n" +
	"[zettel-tests] webapp: 3 units planned\n" +
	"[zettel-tests] unit webapp#00 [webapp] ok, 3.000s wall, 2.000s cpu\n" +
	"[zettel-tests] ERROR: unit webapp#01 [webapp] FAILED with exit code 1 after 2.000s\n"

// TestSuiteCountsReadTheRunnersUnitVerdicts covers the counts each suite row
// carries: the planned total and the unit verdicts the runner printed.
func TestSuiteCountsReadTheRunnersUnitVerdicts(t *testing.T) {
	tests := []struct {
		name   string
		output string
		want   *frontendv1.FeedMergeTestCounts
	}{
		{
			name:   "no planned line leaves the counts unknown",
			output: "[zettel-tests] webapp: starting\n",
			want:   nil,
		},
		{
			name:   "the planned line alone counts nothing yet",
			output: "[zettel-tests] webapp: starting\n[zettel-tests] webapp: 3 units planned\n",
			want:   &frontendv1.FeedMergeTestCounts{Total: 3},
		},
		{
			name:   "an ok and a FAILED unit count one each",
			output: countsOutput,
			want:   &frontendv1.FeedMergeTestCounts{Passed: 1, Failed: 1, Total: 3},
		},
		{
			name:   "a unit the runner did not run counts as failed",
			output: "[zettel-tests] webapp: 1 units planned\n[zettel-tests] ERROR: unit webapp#00 [webapp] NOT RUN: its dependency x did not pass\n",
			want:   &frontendv1.FeedMergeTestCounts{Failed: 1, Total: 1},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)

			// Act
			rows, err := h.o.paintSuites([]string{"webapp"}, tc.output)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if got := rows[0].GetCounts(); !proto.Equal(got, tc.want) {
				t.Fatalf("counts = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestARunningSuiteSaysWhatItsTestsHaveSaidSoFar covers the running arm the
// suite's dot is drawn from.
func TestARunningSuiteSaysWhatItsTestsHaveSaidSoFar(t *testing.T) {
	tests := []struct {
		name   string
		output string
		want   string
	}{
		{name: "nothing reported", output: "[zettel-tests] webapp: starting\n", want: "unreported"},
		{name: "planned, nothing reported", output: "[zettel-tests] webapp: starting\n[zettel-tests] webapp: 3 units planned\n", want: "unreported"},
		{name: "every verdict a pass", output: "[zettel-tests] webapp: starting\n[zettel-tests] webapp: 3 units planned\n[zettel-tests] unit webapp#00 [webapp] ok, 1.000s wall, 1.000s cpu\n", want: "passing"},
		{name: "a failure among them", output: countsOutput, want: "failing"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)

			// Act
			rows, err := h.o.paintSuites([]string{"webapp"}, tc.output)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if got := runningArm(rows[0].GetRunning()); got != tc.want {
				t.Fatalf("running arm = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestTheTestsTabCountsEachUnitAsItsVerdictLands covers the live stream: each
// unit verdict line moves the tab row's counts as the script writes it.
func TestTheTestsTabCountsEachUnitAsItsVerdictLands(t *testing.T) {
	// Arrange
	h := newHarness(t)
	landing(h, 1)
	h.runner.runs = []scriptedRun{{Output: "[zettel-tests] daemon: starting\n" +
		"[zettel-tests] daemon: 2 units planned\n" +
		"[zettel-tests] unit d1 [daemon] ok, 1.000s wall, 1.000s cpu\n" +
		"[zettel-tests] unit d2 [daemon] ok, 1.000s wall, 1.000s cpu\n" +
		"[zettel-tests] daemon: passed in 2s\n", Code: 0}}

	// Act
	admitted(t, h)

	// Assert
	var passed []uint32
	h.feed.mu.Lock()
	for _, row := range h.feed.rows {
		for _, suite := range row.Row.GetMergeTab().GetTestsRun().GetOutput().GetSuites() {
			if c := suite.GetCounts(); c != nil && (len(passed) == 0 || passed[len(passed)-1] != c.GetPassed()) {
				passed = append(passed, c.GetPassed())
			}
		}
	}
	h.feed.mu.Unlock()
	if want := []uint32{0, 1, 2}; !equalCounts(passed, want) {
		t.Fatalf("passed counts = %v, want %v", passed, want)
	}
}

// runningArm names a running suite's so-far arm.
func runningArm(r *frontendv1.FeedMergeTestSuiteRunning) string {
	switch r.GetSoFar().(type) {
	case *frontendv1.FeedMergeTestSuiteRunning_Unreported:
		return "unreported"
	case *frontendv1.FeedMergeTestSuiteRunning_Passing:
		return "passing"
	case *frontendv1.FeedMergeTestSuiteRunning_Failing:
		return "failing"
	default:
		return "unset"
	}
}

// equalCounts reports whether two count sequences match.
func equalCounts(a, b []uint32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// unreadableTotal is a planned line whose total overflows an int.
const unreadableTotal = "[zettel-tests] webapp: 99999999999999999999999 units planned\n"

func TestAPlannedTotalThatDoesNotReadFailsThePaint(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	_, err := h.o.paintSuites([]string{"webapp"}, unreadableTotal)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "planned unit total") {
		t.Fatalf("err = %v, want the unreadable total named", err)
	}
}

func TestALiveLineThatDoesNotCountIsRecordedAtWarn(t *testing.T) {
	// Arrange
	h := newHarness(t)
	g := &gateRun{r: &run{o: h.o, ws: theWorkspace}, tracker: newSuiteTracker(h.o.nowMS, nil)}

	// Act
	g.edge(strings.TrimSuffix(unreadableTotal, "\n"))

	// Assert
	warned := false
	for _, rec := range h.logs.Records() {
		if rec.Operation == "daemon.merge.tests" && rec.Level == "warn" {
			warned = true
		}
	}
	if !warned {
		t.Fatal("no daemon.merge.tests WARN records the line that could not be counted")
	}
}

func TestAReusedSuitesRowNamesTheRunThatPassedIt(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	rows, err := h.o.paintSuites([]string{"daemon"}, reusedLine+"\n")

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	reused := rows[0].GetReused()
	if reused == nil {
		t.Fatalf("state = %T, want reused", rows[0].GetState())
	}
	if got, want := reused.GetSource().GetText(), "passed 2026-10-14 23:37 on master 0123456789 with uncommitted changes"; got != want {
		t.Fatalf("source = %q, want %q", got, want)
	}
	if rows[0].GetCounts() != nil {
		t.Fatalf("a reused suite carries counts %v; none of its tests ran", rows[0].GetCounts())
	}
}

func TestAReusedSuiteIsNoFailure(t *testing.T) {
	// Arrange
	output := reusedLine + "\n"

	// Act
	found := readFailing(t, output, "/wt")

	// Assert
	if len(found.suites) != 0 {
		t.Fatalf("failing suites = %v, want none for a reused suite", found.suites)
	}
}

// TestReuseLinesAreAttributedToTheSuiteTheyName covers the per-unit reuse
// lines the runner prints for every suite before any unit starts: each
// belongs to the suite it names, whichever suite settles first, and the
// run's own tally to none.
func TestReuseLinesAreAttributedToTheSuiteTheyName(t *testing.T) {
	// Arrange
	output := strings.Join([]string{
		"[zettel-tests] webapp: reuse: 3 units, 1 reused, 2 run (1 failed before, 1 inputs changed)",
		"[zettel-tests] webapp: unit test/a.test.ts runs (inputs abcdef012345): failed before, inputs unchanged",
		"[zettel-tests] e2e: the whole suite runs: never reused: its sandbox staging walks the whole module",
		"[zettel-tests] daemon: passed in 3s",
		"[zettel-tests] reuse: 4 units, 1 reused, 3 run (1 failed before, 1 inputs changed, 1 never reused)",
		"[zettel-tests] webapp: passed in 4s",
		"[zettel-tests] e2e: passed in 5s",
	}, "\n")

	// Act
	sections := splitSuiteOutput(output, []string{"daemon", "webapp", "e2e"})

	// Assert
	if strings.Contains(sections["daemon"], "unit test/a.test.ts") || strings.Contains(sections["daemon"], "the whole suite runs") {
		t.Fatalf("the daemon section is %q, want none of the other suites' reuse lines", sections["daemon"])
	}
	for _, want := range []string{"webapp: reuse: 3 units", "webapp: unit test/a.test.ts runs"} {
		if !strings.Contains(sections["webapp"], want) {
			t.Errorf("the webapp section is %q, want %q", sections["webapp"], want)
		}
	}
	if !strings.Contains(sections["e2e"], "e2e: the whole suite runs") {
		t.Errorf("the e2e section is %q, want its reason", sections["e2e"])
	}
	if strings.Contains(sections["daemon"], "reuse: 4 units") {
		t.Errorf("the run's own tally belongs to the suite settling next, as any unbracketed line: %q", sections["daemon"])
	}
}

// scriptedPainter answers every ANSI parse with its spans or its error, and
// records the text it was handed. What it does with an escape is the paint
// package's subject; the gate's is that the painter's spans reach the tab.
type scriptedPainter struct {
	spans  paint.Spans
	err    error
	parsed *[]string
}

func (p scriptedPainter) ParseANSI(text string) (paint.Spans, error) {
	*p.parsed = append(*p.parsed, text)
	return p.spans, p.err
}

func (p scriptedPainter) Highlight(_, code string) (paint.Spans, error) {
	return paint.Spans{{Text: code}}, nil
}

// TestASuitesOutputIsDrawnAsThePaintersSpans covers the hand-off to the tab:
// a suite's output section is parsed once by the painter, and each span it
// answers is drawn with its text and its paint class, the client never
// handed a raw escape.
func TestASuitesOutputIsDrawnAsThePaintersSpans(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	var parsed []string
	h.o.deps.Painter = scriptedPainter{spans: paint.Spans{{Text: "all green", Class: "ansi-fg-green"}, {Text: "\n"}}, parsed: &parsed}

	// Act.
	rows, err := h.o.paintSuites([]string{"daemon"}, "\x1b[32mall green\x1b[0m\n[zettel-tests] daemon: passed in 1s\n")

	// Assert.
	if err != nil {
		t.Fatalf("painting: %v", err)
	}
	if len(parsed) != 1 || !strings.Contains(parsed[0], "\x1b[32mall green") {
		t.Fatalf("the painter parsed %q, want the suite's own section once", parsed)
	}
	if len(rows) != 1 || len(rows[0].GetOutput()) != 2 {
		t.Fatalf("rows = %v, want the daemon row carrying the painter's two spans", rows)
	}
	if span := rows[0].GetOutput()[0]; span.GetText() != "all green" || span.GetPaintClass() != "ansi-fg-green" {
		t.Fatalf("first span = %v, want all green painted ansi-fg-green", span)
	}
}

// TestAnEmptySectionIsNeverPainted covers a suite whose run printed nothing:
// it is drawn with no spans, and the painter is not asked.
func TestAnEmptySectionIsNeverPainted(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	var parsed []string
	h.o.deps.Painter = scriptedPainter{parsed: &parsed}

	// Act.
	spans, err := h.o.paintSpans("")

	// Assert.
	if err != nil || len(spans) != 0 || len(parsed) != 0 {
		t.Fatalf("paintSpans(\"\") = %v, %v after %d parses; want nothing", spans, err, len(parsed))
	}
}

// TestAPainterFailureFailsThePaintingNamingIt covers the painter refusing the
// output: the failure is returned, wrapped to say what was being painted.
func TestAPainterFailureFailsThePaintingNamingIt(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	var parsed []string
	cause := errors.New("an escape the inventory does not know")
	h.o.deps.Painter = scriptedPainter{err: cause, parsed: &parsed}

	// Act.
	_, err := h.o.paintSpans("\x1b[32mall green\x1b[0m")

	// Assert.
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "painting the gate's output") {
		t.Fatalf("paintSpans = %v, want the painter's failure wrapped naming the gate's output", err)
	}
}

// stamped is MESSAGE as the runner's log prints it, without its newline.
func stamped(message string) string {
	return strings.TrimSuffix(runline.Format(time.Date(2026, 12, 26, 7, 55, 39, 7_000_000, time.UTC), message), "\n")
}

// The runner stamps every line it prints (tools/test/runner/runline), so each reader of
// its lines reads a stamped one as it reads a bare one.
func TestEveryLineReaderReadsAStampedLine(t *testing.T) {
	const reused = "daemon: reused a green run (inputs 4ad2933f8e55, passed 2026-10-14 23:37 on master 0123456789)"
	tests := []struct {
		name  string
		lines []string
		state suiteState
	}{
		{name: "a starting suite", lines: []string{stamped("daemon: starting")}, state: suiteStateRunning},
		{name: "a passed suite", lines: []string{stamped("daemon: passed in 3.000s")}, state: suiteStatePassed},
		{name: "a failed suite", lines: []string{stamped("ERROR: daemon failed after 4s with exit code 1")}, state: suiteStateFailed},
		{name: "a reused suite", lines: []string{stamped(reused)}, state: suiteStateReused},
		{name: "a skipped suite", lines: []string{stamped("daemon: not selected by --suites, skipping")}, state: suiteStateSkipped},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			states := parseSuiteStates(strings.Join(tt.lines, "\n"))

			// Assert
			if got, seen := states["daemon"]; !seen || got != tt.state || len(states) != 1 {
				t.Fatalf("%q parsed to %v, want daemon alone at %v", tt.lines, states, tt.state)
			}
		})
	}
}

func TestStampedUnitLinesAreCountedAndAttributed(t *testing.T) {
	// Arrange
	lines := []string{
		stamped("daemon: 3 units planned"),
		stamped("unit d1 [daemon] output:"),
		"inside d1",
		stamped("unit d1 [daemon] ok, 1.000s wall, 1.000s cpu"),
		stamped("ERROR: unit d2 [daemon] NOT RUN: its dependency x did not pass"),
		stamped("unit d3 [daemon] output:"),
		"inside d3",
		stamped("unit d3 (daemon) was stopped with the run, so it has no verdict"),
		"outside every block",
	}
	counts := newSuiteCounts()

	// Act
	for _, line := range lines {
		if _, _, err := counts.take(line); err != nil {
			t.Fatal(err)
		}
	}
	sections := splitSuiteOutput(strings.Join(lines, "\n"), []string{"daemon"})

	// Assert
	got := counts.of("daemon")
	if got.GetTotal() != 3 || got.GetPassed() != 1 || got.GetFailed() != 1 {
		t.Fatalf("counts = %v, want 1 passed and 1 failed of 3", got)
	}
	if want := strings.Join(lines[:8], "\n"); sections["daemon"] != want {
		t.Fatalf("daemon's section = %q, want %q", sections["daemon"], want)
	}
}

func TestStampedSuiteReuseAndUnitNoteLinesNameTheirSuite(t *testing.T) {
	tests := []struct {
		name   string
		reader *regexp.Regexp
		line   string
	}{
		{name: "a suite's reuse line", reader: suiteReuseLine, line: stamped("daemon: reuse: 4 units, 1 reused, 3 run (3 inputs changed)")},
		{name: "a unit's run line", reader: suiteReuseLine, line: stamped("daemon: unit d1 runs: inputs changed")},
		{name: "a note of a unit outside its block", reader: unitNote, line: stamped("ERROR: unit d1 (daemon) could not start: no such file")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			m := tt.reader.FindStringSubmatch(tt.line)

			// Assert
			if m == nil || m[1] != "daemon" {
				t.Fatalf("%q read as %q, want the suite daemon", tt.line, m)
			}
		})
	}
}
