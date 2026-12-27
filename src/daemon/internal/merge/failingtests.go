package merge

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	testrunv1 "zettel/proto/testrun/v1"

	"zettel/daemon/internal/testcases"
	"zettel/shared/dlog"
	"zettel/shared/ids"
	"zettel/shared/shellword"
)

// This file reads a failing gate run's archive for every failing TEST, not
// just every failing suite, and writes them where the fixing agent works
// (owner ruling, 2026-10-12): the remediation runs exactly these tests while
// it fixes, and leaves the selected suites to the gate's next run. The
// contract is AGENTS.md, "The merge queue's test gate
// and remediation contract".
//
// THE ARCHIVE IS THE RUNNER'S OWN OUTPUT (testrun): each unit's output is
// printed whole between "unit ID [SUITE] output:" and the line that closes it,
// so every failure line is read inside the unit that printed it. Each kind of
// suite prints its failures its own way, and each is read by its own pattern:
//
//	Go (GoModule, E2E)             "--- FAIL: TestName (1.23s)"      go test -v
//	ERT                            "FAILED  3/40  name (0.1 sec) at test-x.el:12"
//	vitest                         " FAIL  test/x.test.ts > describe > name"
//	                               (files only; names come from the events)
//	script harnesses               "FAIL - what failed" / "  FAIL: what failed"
//
// A VITEST TEST'S NAME IS NEVER READ OFF ITS REPORTER LINE: a title may hold
// newlines, which the reporter prints over several lines, so the line holds a
// name that selects no test (2026-12-26: a rerun dropped such a case from the
// branch's record). The names come from the gate's typed results
// (testrun.v1.TestRunTestResult.name, the events file beside the archive),
// each whole. A failure line no failed result accounts for (a suite hook's, or
// a gate that wrote no results) runs its whole file (readVitestUnit).
//
// A FAILED UNIT WHOSE TESTS CANNOT BE NAMED (a build, vet, typecheck or knip unit, a
// crash, a timeout) IS SAID SO in the file, naming the unit, so the agent knows
// to read that unit's block in the archive.
//
// A UNIT CUT SHORT (killed for hanging, crashed, panicked or timed out) FAILS
// WHATEVER ITS NAMED TESTS DO: the tests it never reached did not run. So the
// Go tests it was running when it ended are named too (goRunning), marked as
// cut off, and the file says the unit was cut short (cutShort).

// FailingTestsFile is the file, at the root of the merging worktree, that
// names the failing tests of the gate run a fixing attempt repairs. It is kept
// out of commits by the repository's info/exclude, never by a tracked
// .gitignore.
const FailingTestsFile = ".zettel-merge-failing-tests"

// goFailLine is `go test -v`'s line for a failing test or subtest.
var goFailLine = regexp.MustCompile(`^\s*--- FAIL: (\S+) \(`)

// goVerdict is `go test -v`'s line settling a test or subtest. It is read
// anywhere in a line: a test that printed no newline leaves its verdict at the
// end of its own output.
var goVerdict = regexp.MustCompile(`--- (?:PASS|FAIL|SKIP): (\S+) \([0-9.]+s\)$`)

// goProgress is `go test -v`'s line for a test that starts, waits its turn
// among the parallel ones, or goes on after that wait.
var goProgress = regexp.MustCompile(`^=== (RUN|PAUSE|CONT)\s+(\S+)$`)

// goBinaryVerdict is the line a Go test binary ends with once every test it
// had to run has ended.
var goBinaryVerdict = regexp.MustCompile(`^(?:PASS|FAIL)$`)

// unitKilled is the line the runner ends a unit's output with when it killed
// it (testrun run.Runner.killUnit), whatever kind of suite the unit is of. The
// group is the unit: the runner's own tests print the line of other units.
var unitKilled = regexp.MustCompile(`\bunit (\S+) was KILLED: `)

// cutOffMark follows a listed test that had started, and had no verdict, when
// its unit was cut short.
const cutOffMark = " (cut off: it was running when its unit ended, and has no verdict)"

// ertFailLine is ERT's batch line for a test with an unexpected result,
// carrying the file it is defined in.
var ertFailLine = regexp.MustCompile(`^\s*(?:FAILED|ABORTED|QUIT|PASSED)\s+\d+/\d+\s+(\S+) \(.*sec\) at ([^:\s]+):\d+\s*$`)

// vitestFailLine is vitest's default reporter's line for one failing test,
// and vitestFileFailLine its line for a test file that failed as a whole.
var (
	vitestFailLine     = regexp.MustCompile(`^\s*FAIL\s+(\S+)\s+>\s+(.+?)\s*$`)
	vitestFileFailLine = regexp.MustCompile(`^\s*FAIL\s+(\S+)\s+\[\s*\S+\s*\]\s*$`)
)

// scriptFailLine is the module's shell harnesses' failure line.
var scriptFailLine = regexp.MustCompile(`^\s*FAIL(?::\s+|\s+-\s+)(.+?)\s*$`)

// ansiEscape is a terminal color escape, stripped before a line is read.
var ansiEscape = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)

// unitCouldNotStart is the runner's line for a unit that never started.
var unitCouldNotStart = regexp.MustCompile(`unit (\S+) \(([A-Za-z0-9_-]+)\) could not start`)

// failingTests is one failing run's failing tests, by suite, in the worktree
// the run tested.
type failingTests struct {
	worktree string
	// roster is the tested tree's, empty when the run names no suite.
	roster treeRoster
	suites []*failingSuite
	// widened are the vitest files run whole because a reporter failure line
	// in them is accounted for by no failed result.
	widened []string
}

// failingSuite is one suite's failing tests: each group shares one targeted
// invocation; unnamed are the failed units whose tests could not be named, and
// cutShort the ones that ended before their tests did though some are named.
type failingSuite struct {
	name     string
	groups   []*failingGroup
	unnamed  []string
	cutShort []string
}

// TestRunCommand is how a fixing agent runs tests: through the daemon, which
// starts every test run (tools/test/background.sh refuses any other), by the
// installed front door.
const TestRunCommand = "~/.claude/skills/zettel-workspaces/zettel test run"

// failingGroup is the failing tests one selection runs.
type failingGroup struct {
	key string
	// selections answers the selections that run names, the group's raw test
	// names, built when the file is rendered so every chunk's failures of the
	// group are in it. ONE SHAPE FEEDS THE BRIEF AND THE RECORD: the brief's
	// commands spell these selections (testcases.Flags), and the workspace's
	// record of its cases takes them (failingTests.cases).
	selections func(names []string) []*testrunv1.TestSelection
	// names are the raw names selections takes; shown is how each is listed.
	names []string
	shown []string
}

// suite answers the named suite's entry, adding it.
func (f *failingTests) suite(name string) *failingSuite {
	for _, s := range f.suites {
		if s.name == name {
			return s
		}
	}
	s := &failingSuite{name: name}
	f.suites = append(f.suites, s)
	return s
}

// add records one failing test under the group key: name is what the
// group's selections take, shown how the file lists it.
func (s *failingSuite) add(key string, selections func([]string) []*testrunv1.TestSelection, name, shown string) {
	for _, g := range s.groups {
		if g.key == key {
			if !slices.Contains(g.shown, shown) {
				g.names, g.shown = append(g.names, name), append(g.shown, shown)
			}
			return
		}
	}
	s.groups = append(s.groups, &failingGroup{key: key, selections: selections, names: []string{name}, shown: []string{shown}})
}

// flags spells the group's selections as `zettel test run` flags, their
// paths under WORKTREE.
func (g *failingGroup) flags(worktree string) []string {
	var out []string
	for _, sel := range g.selections(g.names) {
		out = append(out, testcases.Flags(worktree, sel)...)
	}
	return out
}

// command is the group's `zettel test run` command line.
func (g *failingGroup) command(worktree string) string {
	return TestRunCommand + " " + strings.Join(g.flags(worktree), " ")
}

// cases answers every case the failing run names, each its own selection
// (testcases.Of): each group's tests, and for each failed unit whose tests
// could not be named, the narrowest selection that runs it (unnamedCase).
func (f failingTests) cases() []*testrunv1.TestSelection {
	var sels []*testrunv1.TestSelection
	for _, s := range f.suites {
		for _, g := range s.groups {
			sels = append(sels, g.selections(g.names)...)
		}
		for _, unit := range s.unnamed {
			sels = append(sels, unnamedCase(f.worktree, f.roster, s.name, unit))
		}
	}
	return testcases.Of(sels)
}

// unnamedCase is the narrowest selection that runs UNIT of suite SUITE, a
// failed unit whose tests could not be named: the Go package the unit is of
// (a package's build, vet or test chunk), where it names one that is in
// WORKTREE, otherwise the whole suite.
func unnamedCase(worktree string, roster treeRoster, suite, unit string) *testrunv1.TestSelection {
	s, known := roster.lookup(suite)
	if known && s.GetKind() == testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_GO {
		if rest, ok := strings.CutPrefix(unit, suite+":"); ok {
			pkg := rest
			if i := strings.IndexAny(pkg, "#:["); i >= 0 {
				pkg = pkg[:i]
			}
			dir := filepath.ToSlash(filepath.Join(s.GetPath(), pkg))
			if info, err := os.Stat(filepath.Join(worktree, dir)); pkg != "" && err == nil && info.IsDir() {
				return testcases.GoPackage(dir, nil)
			}
		}
	}
	return testcases.Suite(suite)
}

// readFailingTests reads every failing test out of a run's archived output
// and its typed results, RAN (none for a run that wrote no results).
// worktree is the worktree the run tested, which every invocation is spelled
// against. rosterOf answers the tested tree's roster, which says how each
// suite's failures read; it is asked only when the output names a suite.
func readFailingTests(output string, ran []*testrunv1.TestRunUnitEnded, worktree string, rosterOf func() (treeRoster, error)) (failingTests, error) {
	found := failingTests{worktree: worktree}
	units, unstarted := failedUnits(output)
	states := parseSuiteStates(output)
	failed := len(units) > 0 || len(unstarted) > 0
	for _, state := range states {
		failed = failed || state == suiteStateFailed
	}
	if !failed {
		return found, nil
	}
	roster, err := rosterOf()
	if err != nil {
		return failingTests{}, err
	}
	found.roster = roster
	results := map[string][]*testrunv1.TestRunTestResult{}
	for _, u := range ran {
		results[u.GetUnitId()] = u.GetTests()
	}
	for _, u := range units {
		if err := readUnit(&found, u.unit, u.suite, u.lines, results[u.unit]); err != nil {
			return failingTests{}, err
		}
	}
	for _, u := range unstarted {
		// The runner also gives such a unit an empty block and a FAILED verdict,
		// which named it above.
		if s := found.suite(u[1]); !slices.Contains(s.unnamed, u[0]) {
			s.unnamed = append(s.unnamed, u[0])
		}
	}
	// A SUITE THE RUN FAILED WITH NO FAILED UNIT OF ITS OWN failed before any
	// unit ran (its units could not be planned): nothing in it can be named.
	for name, state := range states {
		if state != suiteStateFailed {
			continue
		}
		if s := found.suite(name); len(s.groups) == 0 && len(s.unnamed) == 0 {
			s.unnamed = append(s.unnamed, name)
		}
	}
	slices.SortStableFunc(found.suites, func(a, b *failingSuite) int {
		return roster.index(a.name) - roster.index(b.name)
	})
	return found, nil
}

// unitFailure is one failed unit of a run's output, with its block's lines.
type unitFailure struct {
	unit, suite string
	lines       []string
}

// failedUnits reads a run's output for every unit it failed, each with its
// block's lines, and every unit that could not start, by its id and suite.
func failedUnits(output string) (units []unitFailure, unstarted [][2]string) {
	var open *unitFailure
	for _, raw := range strings.Split(output, "\n") {
		line := ansiEscape.ReplaceAllString(raw, "")
		if open != nil {
			if verdict, closed := closesUnit(line, open.unit); closed {
				if verdict == "FAILED" {
					units = append(units, *open)
				}
				open = nil
				continue
			}
			open.lines = append(open.lines, line)
			continue
		}
		if m := unitBegin.FindStringSubmatch(line); m != nil {
			open = &unitFailure{unit: m[1], suite: m[2]}
			continue
		}
		if m := unitVerdict.FindStringSubmatch(line); m != nil && m[3] == "FAILED" {
			// A verdict with no output block: the unit printed nothing.
			units = append(units, unitFailure{unit: m[1], suite: m[2]})
			continue
		}
		if m := unitCouldNotStart.FindStringSubmatch(line); m != nil {
			unstarted = append(unstarted, [2]string{m[1], m[2]})
		}
	}
	return units, unstarted
}

// cutShort reports whether UNIT, whose block is LINES, ended before its
// tests did: the runner killed it, or its Go test binary started tests and
// never said its own verdict after the last one, which a panic, a crash and a
// timeout all leave out.
func cutShort(unit string, lines []string) bool {
	unsettled := false
	for _, line := range lines {
		if m := unitKilled.FindStringSubmatch(line); m != nil && m[1] == unit {
			return true
		}
		if goProgress.MatchString(line) {
			unsettled = true
		} else if goBinaryVerdict.MatchString(line) {
			unsettled = false
		}
	}
	return unsettled
}

// goRunning answers the tests and subtests a cut-short Go unit was running
// when it ended, in the order they started: each one started with no verdict.
// A parent of a running subtest is running too.
//
// TWO KINDS OF TEST WITH NO VERDICT WERE NOT RUNNING, and are left out. A
// parallel test still paused waits its turn. And go holds a subtest's verdict
// back until its top-level test ends, but starts a test only once the sibling
// before it has ended or paused, so a sibling's start settles it.
func goRunning(lines []string) []string {
	var running []string
	parallel := map[string]bool{}
	settle := func(done func(name string) bool) { running = slices.DeleteFunc(running, done) }
	for _, line := range lines {
		if m := goVerdict.FindStringSubmatch(line); m != nil {
			settle(func(n string) bool { return n == m[1] || strings.HasPrefix(n, m[1]+"/") })
			continue
		}
		m := goProgress.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		name := m[2]
		switch m[1] {
		case "RUN":
			for _, sibling := range slices.Clone(running) {
				if !parallel[sibling] && goParent(sibling) == goParent(name) {
					settle(func(n string) bool { return n == sibling || strings.HasPrefix(n, sibling+"/") })
				}
			}
			running = append(running, name)
		case "PAUSE":
			parallel[name] = true
			settle(func(n string) bool { return n == name })
		case "CONT":
			if !slices.Contains(running, name) {
				running = append(running, name)
			}
		}
	}
	return running
}

// goParent is the test the subtest NAME runs under, "" for a top-level test.
func goParent(name string) string {
	if i := strings.LastIndex(name, "/"); i >= 0 {
		return name[:i]
	}
	return ""
}

// readUnit reads one failed unit's block, and its typed results, for the tests
// that failed in it.
func readUnit(found *failingTests, unit, suiteName string, lines []string, results []*testrunv1.TestRunTestResult) error {
	s := found.suite(suiteName)
	suite, known := found.roster.lookup(suiteName)
	named := false
	switch {
	case !known:
	case suite.GetKind() == testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_GO:
		rel, _, ok := goUnitPackage(unit, suiteName)
		if ok {
			dir := filepath.ToSlash(filepath.Join(suite.GetPath(), rel))
			named = readGoUnit(s, lines, cutShort(unit, lines), unit[:strings.LastIndex(unit, "#")], func(names []string) []*testrunv1.TestSelection {
				return []*testrunv1.TestSelection{testcases.GoPackage(dir, deepest(names))}
			})
		}
	case suite.GetKind() == testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_ERT:
		named = readERTUnit(s, suite, lines)
	case suite.GetKind() == testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_VITEST:
		var widened []string
		var err error
		named, widened, err = readVitestUnit(s, unit, suite, lines, results)
		if err != nil {
			return err
		}
		found.widened = append(found.widened, widened...)
	case suite.GetKind() == testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_SCRIPT,
		suite.GetKind() == testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_SOURCE_CHECK:
		named = readScriptUnit(s, suite, lines)
	}
	switch {
	case !named:
		s.unnamed = append(s.unnamed, unit)
	case cutShort(unit, lines):
		s.cutShort = append(s.cutShort, unit)
	}
	return nil
}

// goUnitPackage reads a Go test chunk's unit id, "<suite>:<pkg>#NN" or
// "<suite>:<pkg>[<tags>]#NN", for the package and build tags it ran. A build
// or vet unit is no test chunk.
func goUnitPackage(unit, suite string) (rel, tags string, ok bool) {
	rest, prefixed := strings.CutPrefix(unit, suite+":")
	hash := strings.LastIndex(rest, "#")
	if !prefixed || hash < 0 {
		return "", "", false
	}
	rest = rest[:hash]
	if open := strings.Index(rest, "["); open >= 0 && strings.HasSuffix(rest, "]") {
		return rest[:open], rest[open+1 : len(rest)-1], true
	}
	return rest, "", true
}

// readGoUnit reads `go test -v` failure lines: every failing test and
// subtest, by its full path, and in a unit CUT short every one it was running
// when it ended.
func readGoUnit(s *failingSuite, lines []string, cut bool, key string, selections func([]string) []*testrunv1.TestSelection) bool {
	named := false
	for _, line := range lines {
		if m := goFailLine.FindStringSubmatch(line); m != nil {
			s.add(key, selections, m[1], m[1])
			named = true
		}
	}
	if !cut {
		return named
	}
	for _, name := range goRunning(lines) {
		s.add(key, selections, name, name+cutOffMark)
		named = true
	}
	return named
}

// deepest keeps the failing tests nothing else failing is nested under: go
// fails a test whose subtest failed, and naming the subtest path runs just
// the failure. A test cut off in a subtest is read the same way.
func deepest(names []string) []string {
	var out []string
	for _, n := range names {
		nested := slices.ContainsFunc(names, func(o string) bool { return strings.HasPrefix(o, n+"/") })
		if !nested && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// readERTUnit reads ERT's unexpected-result lines, grouping the tests by the
// file that defines them.
func readERTUnit(s *failingSuite, suite *testrunv1.SuiteSelectionSuite, lines []string) bool {
	byFile := map[string][]string{}
	var files []string
	for _, line := range lines {
		m := ertFailLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		file := filepath.Base(m[2])
		if _, seen := byFile[file]; !seen {
			files = append(files, file)
		}
		if !slices.Contains(byFile[file], m[1]) {
			byFile[file] = append(byFile[file], m[1])
		}
	}
	for _, file := range files {
		path := filepath.ToSlash(filepath.Join(suite.GetPath(), file))
		selections := func(names []string) []*testrunv1.TestSelection {
			return []*testrunv1.TestSelection{testcases.ErtFile(path, names)}
		}
		for _, name := range byFile[file] {
			s.add("ert:"+file, selections, name, file+": "+name)
		}
	}
	return len(files) > 0
}

// readVitestUnit reads one vitest unit's failing tests, grouping them by
// file: each failed result of RESULTS by its full name, newlines and all, and
// from the reporter's LINES each file that failed. A file that failed as a
// whole, or holds a failure line no failed result accounts for, runs whole;
// the latter are answered as widened, repository-relative. The unit id says
// whether the chunk ran under the suite's integration config.
func readVitestUnit(s *failingSuite, unit string, suite *testrunv1.SuiteSelectionSuite, lines []string, results []*testrunv1.TestRunTestResult) (named bool, widened []string, err error) {
	if strings.Contains(unit, ":") {
		// A suite-wide check (typecheck, knip) or the coverage unit: no test
		// to name.
		return false, nil, nil
	}
	dir := suite.GetPath()
	byFile := map[string][]string{}
	whole := map[string]bool{}
	var files []string
	note := func(file string) {
		if _, seen := byFile[file]; !seen && !whole[file] {
			files = append(files, file)
		}
	}
	// accounted are the first lines of each file's failed tests' full names,
	// which is all a reporter line holds of one.
	accounted := map[string]bool{}
	for _, r := range results {
		if r.GetFailed() == nil {
			continue
		}
		file, full, ok := strings.Cut(r.GetName(), " > ")
		if !ok {
			return false, nil, fmt.Errorf("merge: unit %s's results name the failed vitest test %q, which is not \"<file> > <full name>\"", unit, r.GetName())
		}
		first, _, _ := strings.Cut(full, "\n")
		accounted[file+" > "+strings.TrimRight(first, " \t\r")] = true
		note(file)
		if name := strings.Join(strings.Split(full, " > "), " "); !slices.Contains(byFile[file], name) {
			byFile[file] = append(byFile[file], name)
		}
	}
	for _, line := range lines {
		if m := vitestFileFailLine.FindStringSubmatch(line); m != nil {
			note(m[1])
			whole[m[1]] = true
			continue
		}
		m := vitestFailLine.FindStringSubmatch(line)
		if m == nil || accounted[m[1]+" > "+m[2]] {
			continue
		}
		note(m[1])
		if path := filepath.ToSlash(filepath.Join(dir, m[1])); !whole[m[1]] {
			widened = append(widened, path)
		}
		whole[m[1]] = true
	}
	for _, file := range files {
		path := filepath.ToSlash(filepath.Join(dir, file))
		// A vitest selection carries ONE full name; "" is the whole file,
		// which runs every name of it anyway.
		selections := func(names []string) []*testrunv1.TestSelection {
			if slices.Contains(names, "") {
				return []*testrunv1.TestSelection{testcases.VitestFile(path, "")}
			}
			out := make([]*testrunv1.TestSelection, 0, len(names))
			for _, n := range names {
				out = append(out, testcases.VitestFile(path, n))
			}
			return out
		}
		if whole[file] {
			s.add("vitest:"+file, selections, "", file+": the whole file failed")
			continue
		}
		for _, name := range byFile[file] {
			// The list is one test a line, so a name's newlines are spelled.
			s.add("vitest:"+file, selections, name, file+": "+strings.NewReplacer("\r", `\r`, "\n", `\n`).Replace(name))
		}
	}
	return len(files) > 0, widened, nil
}

// readScriptUnit reads a shell harness's failure lines. A harness runs whole:
// its cases have no names of their own to select by. A source check's (the
// byte-compiler, shellcheck) name the source that failed, which it can check
// alone.
func readScriptUnit(s *failingSuite, suite *testrunv1.SuiteSelectionSuite, lines []string) bool {
	script := suite.GetPath()
	selections := func(names []string) []*testrunv1.TestSelection {
		if suite.GetKind() != testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_SOURCE_CHECK {
			names = nil
		}
		return []*testrunv1.TestSelection{testcases.Harness(script, names)}
	}
	named := false
	for _, line := range lines {
		if m := scriptFailLine.FindStringSubmatch(line); m != nil {
			s.add("script:"+suite.GetName(), selections, m[1], m[1])
			named = true
		}
	}
	return named
}

// gateFailingIntro is what a failing gate run's cases open with: INTRO of
// render, its %s the archive.
const gateFailingIntro = `The failing tests of the merge queue's last test gate run.
The whole run is archived at %s.
Run exactly these while fixing, through the daemon, with the command given
for each group or the one that runs them all.
After your turn the queue runs the selected suites again.
`

// render writes the failing tests as the file the fixing agent reads: INTRO,
// its %s the ARCHIVE the whole run is in, then each suite's groups.
func (f failingTests) render(intro, archive string) string {
	var b strings.Builder
	// PLAIN TEXT, NO MARKDOWN HEADING (owner ruling, 2026-11-19): the brief
	// carries this inline, and the feed drew a `#` line as a heading.
	b.WriteString(fmt.Sprintf(intro, archive))
	if len(f.suites) == 0 {
		b.WriteString("\nNo failing test could be attributed to a suite: read the archive.\n")
		return b.String()
	}
	var all []string
	for _, s := range f.suites {
		for _, g := range s.groups {
			for _, flag := range g.flags(f.worktree) {
				if !slices.Contains(all, flag) {
					all = append(all, flag)
				}
			}
		}
	}
	if len(all) > 0 {
		b.WriteString(fmt.Sprintf("\nrun all: %s %s\n", TestRunCommand, strings.Join(all, " ")))
	}
	for _, s := range f.suites {
		b.WriteString(fmt.Sprintf("\nsuite %s:\n", s.name))
		for _, g := range s.groups {
			b.WriteString(fmt.Sprintf("\nrun: %s\n", g.command(f.worktree)))
			for _, test := range g.shown {
				b.WriteString(fmt.Sprintf("- %s\n", test))
			}
		}
		for _, unit := range s.unnamed {
			b.WriteString(fmt.Sprintf("\nunnamed: the tests of %s could not be named (a build, vet, typecheck or knip failure, an unhandled error, a crash or a timeout); its failure is never a race, even when it passes on a rerun, so it must be fixed: %s\n",
				unit, readInArchive(unit, archive)))
		}
		for _, unit := range s.cutShort {
			b.WriteString(fmt.Sprintf("\ncut short: %s was killed, crashed, panicked or timed out before it finished, so its remaining tests did not run; its failure is never a race, even when its tests named here pass on a rerun, so what cut it short must be fixed: %s\n",
				unit, readInArchive(unit, archive)))
		}
	}
	return b.String()
}

// given is every failure of the run, as the bubble's fixing step lists it: each
// failing test, then each failure no test could be named for.
func (f failingTests) given() []fixFailure {
	var out []fixFailure
	for _, s := range f.suites {
		for _, g := range s.groups {
			for _, test := range g.shown {
				out = append(out, fixFailure{Suite: s.name, Test: test})
			}
		}
		if len(s.unnamed)+len(s.cutShort) > 0 {
			out = append(out, fixFailure{Suite: s.name})
		}
	}
	return out
}

// readInArchive tells the agent how to find UNIT's output in ARCHIVE.
func readInArchive(unit, archive string) string {
	return fmt.Sprintf("read its output in the archive: grep -n %s %s", shellword.Quote(regexp.QuoteMeta(unit)), archive)
}

// gateResults reads a failing gate run's typed results at EVENTS, which name
// its failing vitest tests. A script from before the events file
// (observeGateRaces) wrote none: it names no vitest test, so each failed vitest
// file runs whole. A file that cannot be read is recorded and fails the read.
func gateResults(log dlog.Logger, op string, fields dlog.Context, events string) ([]*testrunv1.TestRunUnitEnded, error) {
	ran, err := ReadRunEvents(events)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		log.Info(op, "the failing gate wrote no typed test results; no failing vitest test is named by itself", withField(fields, "events", events))
		return nil, nil
	case err != nil:
		log.Error(op, "could not read the failing gate's typed test results", withField(withField(fields, "events", events), "cause", err.Error()))
		return nil, err
	}
	return ran, nil
}

// logWidened records the vitest files FOUND runs whole for want of a failed
// result.
func logWidened(log dlog.Logger, op string, fields dlog.Context, found failingTests) {
	if len(found.widened) > 0 {
		log.Info(op, "vitest files run whole, since no failed result accounts for a failure line in them", withField(fields, "files", found.widened))
	}
}

// writeFailingTests reads the failing gate run's archive by ROSTER, the roster
// of the tree the run tested, and puts its failing tests in the worktree
// (putFailingTests). It answers the file's body, which the fixing brief also
// carries inline: the agent is handed the failing tests in the prompt itself,
// and the file keeps them at hand through the turn.
func (r *run) writeFailingTests(ctx context.Context, archive string, roster treeRoster) (string, error) {
	const op = "daemon.merge.fixes"
	// THE FAILING GATE'S OWN OUTPUT: the run's log may hold an earlier gate of
	// the same run before it, one cut before its verdict.
	output, err := readLogFrom(archive, r.gateLog().Start, -1)
	if err != nil {
		return "", fmt.Errorf("merge: reading the failing run's archive %s: %w", archive, err)
	}
	ran, err := gateResults(r.o.log(ctx, r.ws), op, dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "archive": archive}, eventsOf(archive))
	if err != nil {
		return "", err
	}
	found, err := readFailingTests(output, ran, r.subject.dir, func() (treeRoster, error) { return roster, nil })
	if err != nil {
		return "", err
	}
	// THE CASES ARE RECORDED FIRST, so an attempt that cannot record them
	// fails before it hands the agent anything.
	if err := r.o.recordFailingCases(ctx, r.ws, found, dlog.Context{"archive": archive}); err != nil {
		return "", err
	}
	body := found.render(gateFailingIntro, archive)
	if err := r.putFailingTests(ctx, body); err != nil {
		return "", err
	}
	logWidened(r.o.log(ctx, r.ws), op, dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "archive": archive}, found)
	r.fixing.Given, r.fixing.Made = found.given(), nil
	named, unnamed, cut := 0, 0, 0
	for _, s := range found.suites {
		for _, g := range s.groups {
			named += len(g.names)
		}
		unnamed += len(s.unnamed)
		cut += len(s.cutShort)
	}
	r.o.log(ctx, r.ws).Info(op, "wrote the failing tests the fixing attempt runs", dlog.Context{
		dlog.KeyWorkspaceID: string(r.ws), "path": filepath.Join(r.subject.dir, FailingTestsFile), "archive": archive, "tests": named, "unnamed_units": unnamed, "cut_short_units": cut})
	return body, nil
}

// putFailingTests writes body to FailingTestsFile at the root of the merging
// worktree, excluded from commits through the repository's info/exclude.
func (r *run) putFailingTests(ctx context.Context, body string) error {
	if err := r.excludeFromCommits(ctx, FailingTestsFile); err != nil {
		return err
	}
	path := filepath.Join(r.subject.dir, FailingTestsFile)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		return fmt.Errorf("merge: writing the failing tests to %s: %w", path, err)
	}
	return nil
}

// unrecordedFailingTests reads the failing tests of a fixing attempt whose
// record does not hold them: a daemon that recorded no body wrote them to the
// worktree's FailingTestsFile before it recorded the attempt.
func (r *run) unrecordedFailingTests() (string, error) {
	path := filepath.Join(r.subject.dir, FailingTestsFile)
	body, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("merge: the fixing attempt's record holds no failing tests, and their file %s cannot be read: %w", path, err)
	}
	if len(body) == 0 {
		return "", fmt.Errorf("merge: the fixing attempt's record holds no failing tests, and their file %s is empty", path)
	}
	return string(body), nil
}

// excludeFromCommits adds name to the repository's info/exclude, once. The
// exclude file lives in the COMMON git directory: git reads info/exclude only
// from there, for every worktree of the repository.
func (r *run) excludeFromCommits(ctx context.Context, name string) error {
	common, err := r.git.CommonDir(ctx, r.subject.dir)
	if err != nil {
		return fmt.Errorf("merge: resolving the git directory of %s: %w", r.subject.dir, err)
	}
	path := filepath.Join(common, "info", "exclude")
	body, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("merge: reading %s: %w", path, err)
	}
	entry := "/" + name
	for _, line := range strings.Split(string(body), "\n") {
		if strings.TrimSpace(line) == entry {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("merge: creating %s: %w", filepath.Dir(path), err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("merge: opening %s: %w", path, err)
	}
	prefix := ""
	if len(body) > 0 && !strings.HasSuffix(string(body), "\n") {
		prefix = "\n"
	}
	if _, err := file.WriteString(prefix + entry + "\n"); err != nil {
		file.Close()
		return fmt.Errorf("merge: writing %s: %w", path, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("merge: closing %s: %w", path, err)
	}
	r.o.log(ctx, r.ws).Info("daemon.merge.fixes", "excluded a merge file from commits in the repository's info/exclude", dlog.Context{
		dlog.KeyWorkspaceID: string(r.ws), "exclude": path, "entry": entry})
	return nil
}

// recordFailingCases adds every case a failing gate run names (found.cases)
// to workspace WS's record of its cases, which `zettel test run -rerun`
// runs: the branch's agent may never have run them itself. A failure to
// record is the gate's, failing the fixing attempt loudly.
func (o *orchestrator) recordFailingCases(ctx context.Context, ws ids.WorkspaceID, found failingTests, fields dlog.Context) error {
	const op = "daemon.merge.fixes"
	cases := found.cases()
	fields = dlog.Merge(fields, dlog.Context{dlog.KeyWorkspaceID: string(ws), "cases": len(cases)})
	if len(cases) == 0 {
		o.log(ctx, ws).Info(op, "the failing gate run named no case to record", fields)
		return nil
	}
	if err := o.deps.DB.RecordTestCases(ctx, ws, cases, o.nowMS()); err != nil {
		o.log(ctx, ws).Error(op, "the failing gate run's cases could not be recorded for the workspace's reruns", dlog.WithCause(fields, err))
		return fmt.Errorf("merge: recording the failing tests' cases: %w", err)
	}
	o.log(ctx, ws).Info(op, "recorded the failing gate run's cases for the workspace's reruns", fields)
	return nil
}
