package suites

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zettel/testrun/internal/unitout"
)

// testrun/vitest/items-reporter.mjs is driven here by node, its own runtime,
// with vitest's onTestRunEnd argument shaped by hand: no vitest runs. Each
// module is written as plain data ({moduleId, diagnostic, tests}) and lifted
// into the shape vitest hands a reporter (a TestModule's diagnostic() and
// children.allTests(), a TestCase's fullName, options, result() and
// diagnostic()) by liftModules.

// liftModules is the node prelude that shapes plain module data the way
// vitest's reporter API presents it.
const liftModules = `const lift = (ms) => ms.map((m) => ({
  moduleId: m.moduleId,
  diagnostic: () => ({prepareDuration: 0, environmentSetupDuration: 0, setupDuration: 0, collectDuration: 0, duration: 0, ...m.diagnostic}),
  children: {*allTests() {
    for (const t of m.tests ?? []) yield {
      fullName: t.fullName,
      options: {mode: t.mode ?? "run"},
      result: () => ({state: t.state}),
      diagnostic: () => (t.duration === undefined ? undefined : {duration: t.duration, startTime: t.startTime}),
    };
  }},
}));`

func runReporter(t *testing.T, files, target string, setTarget bool) (string, error) {
	t.Helper()
	return runReporterTo(t, files, target, setTarget, filepath.Join(t.TempDir(), "tests.json"))
}

// runReporterTo runs the reporter with TESTS as its tests file ("" for none).
func runReporterTo(t *testing.T, files, target string, setTarget bool, tests string) (string, error) {
	t.Helper()
	reads := target + ".reads"
	if target == "" {
		reads = filepath.Join(t.TempDir(), "reads")
	}
	items := target
	if !setTarget {
		items = ""
	}
	return runReporterEnv(t, files, VitestItemsEnv+"="+items, unitout.VitestTestsEnv+"="+tests, VitestReadsEnv+"="+reads)
}

// runReporterEnv runs the reporter over FILES with ENV added to this process's.
func runReporterEnv(t *testing.T, files string, env ...string) (string, error) {
	t.Helper()
	reporter, err := filepath.Abs(filepath.Join("..", "..", "vitest", "items-reporter.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	script := liftModules + "const { default: R } = await import(process.argv[1]); new R().onTestRunEnd(lift(" + files + "), [], \"passed\");"
	cmd := exec.Command("node", "--input-type=module", "-e", script, reporter)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestItemsReporterWritesEachFilesWholeCost(t *testing.T) {
	// Arrange: every phase vitest times, and a file missing the optional ones.
	target := filepath.Join(t.TempDir(), "items.json")
	files := `[
	  {moduleId: "/p/a.test.ts", diagnostic: {prepareDuration: 100, environmentSetupDuration: 200, setupDuration: 300, collectDuration: 400, duration: 500}},
	  {moduleId: "/p/b.test.ts", diagnostic: {collectDuration: 250}}
	]`

	// Act
	out, err := runReporter(t, files, target, true)

	// Assert: the file the runner reads, read the way the runner reads it.
	if err != nil {
		t.Fatalf("reporter: %v\n%s", err, out)
	}
	got, err := unitout.ParseVitestItems(target, "/p", []string{"a.test.ts", "b.test.ts"})
	if err != nil || got["a.test.ts"] != 1.5 || got["b.test.ts"] != 0.25 {
		t.Fatalf("ParseVitestItems = %v, %v", got, err)
	}
}

func TestItemsReporterRefusesAMissingTarget(t *testing.T) {
	// Act
	out, err := runReporter(t, "[]", "", false)

	// Assert
	if err == nil || !strings.Contains(out, "ZETTEL_TESTRUN_ITEMS names no output file") {
		t.Fatalf("err = %v, out = %s", err, out)
	}
}

func TestItemsReporterWritesEveryTestsTime(t *testing.T) {
	// Arrange: a test at the top, one in nested suites, a failed one, a
	// skipped one vitest never ran and a todo.
	target := filepath.Join(t.TempDir(), "items.json")
	tests := filepath.Join(t.TempDir(), "tests.json")
	files := `[{moduleId: "/p/a.test.ts", tests: [
	  {fullName: "top", state: "passed", duration: 12, startTime: 1800000000250},
	  {fullName: "outer > inner > deep", state: "failed", duration: 1500, startTime: 1800000001000},
	  {fullName: "later", state: "skipped", mode: "skip"},
	  {fullName: "someday", state: "skipped", mode: "todo"}
	]}]`

	// Act
	out, err := runReporterTo(t, files, target, true, tests)

	// Assert: the file the runner reads, read the way the runner reads it.
	if err != nil {
		t.Fatalf("reporter: %v\n%s", err, out)
	}
	got, err := unitout.ParseVitest("webapp", tests, "/p")
	want := []unitout.Test{
		{Suite: "webapp", Name: "a.test.ts > top", Outcome: unitout.Pass, Seconds: 0.012, Start: time.Unix(1_800_000_000, 250_000_000)},
		{Suite: "webapp", Name: "a.test.ts > outer > inner > deep", Outcome: unitout.Fail, Seconds: 1.5, Start: time.Unix(1_800_000_001, 0)},
		{Suite: "webapp", Name: "a.test.ts > later", Outcome: unitout.Skip, Seconds: 0},
		{Suite: "webapp", Name: "a.test.ts > someday", Outcome: unitout.Skip, Seconds: 0},
	}
	if err != nil || len(got) != len(want) {
		t.Fatalf("ParseVitest = %+v, %v", got, err)
	}
	for i := range want {
		if got[i].Name != want[i].Name || got[i].Outcome != want[i].Outcome || got[i].Seconds != want[i].Seconds || !got[i].Start.Equal(want[i].Start) {
			t.Fatalf("test %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestItemsReporterRefusesAMissingTestsTarget(t *testing.T) {
	// Act
	out, err := runReporterTo(t, "[]", filepath.Join(t.TempDir(), "items.json"), true, "")

	// Assert
	if err == nil || !strings.Contains(out, "ZETTEL_TESTRUN_TESTS names no output file") {
		t.Fatalf("err = %v, out = %s", err, out)
	}
}

func TestItemsReporterRefusesAMissingRecordOfReads(t *testing.T) {
	// Arrange: the empty value stands for a chunk that was told no record.
	t.Setenv(VitestReadsEnv, "")

	// Act
	out, err := runReporterEnv(t, "[]", VitestItemsEnv+"="+filepath.Join(t.TempDir(), "items.json"), unitout.VitestTestsEnv+"="+filepath.Join(t.TempDir(), "tests.json"))

	// Assert
	if err == nil || !strings.Contains(out, "ZETTEL_TESTRUN_READS names no output file") {
		t.Fatalf("err = %v, out = %s", err, out)
	}
}

func TestItemsReporterRefusesAnUnknownTestState(t *testing.T) {
	// Arrange
	files := `[{moduleId: "/p/a.test.ts", tests: [{fullName: "x", state: "exploded"}]}]`

	// Act
	out, err := runReporter(t, files, filepath.Join(t.TempDir(), "items.json"), true)

	// Assert
	if err == nil || !strings.Contains(out, "ended in the unknown state exploded") {
		t.Fatalf("err = %v, out = %s", err, out)
	}
}

// The runner holds every file of a batch to a line in the record of reads, and
// vitest reads nothing for a file with no test to run.
func TestItemsReporterNamesEachFileThatRanNoTest(t *testing.T) {
	// Arrange
	target := filepath.Join(t.TempDir(), "items.json")
	if err := os.WriteFile(target+".reads", []byte("a worker's line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	files := `[
	  {moduleId: "/p/ran.test.ts", tests: [{fullName: "a", state: "passed"}, {fullName: "b", state: "skipped", mode: "skip"}]},
	  {moduleId: "/p/failed.test.ts", tests: [{fullName: "a", state: "failed"}]},
	  {moduleId: "/p/skipped.test.ts", tests: [{fullName: "a", state: "skipped", mode: "skip"}, {fullName: "b", state: "skipped", mode: "todo"}]}
	]`

	// Act
	out, err := runReporter(t, files, target, true)

	// Assert
	if err != nil {
		t.Fatalf("reporter: %v\n%s", err, out)
	}
	got, err := os.ReadFile(target + ".reads")
	if err != nil {
		t.Fatal(err)
	}
	if want := "a worker's line\n" + `{"file":"/p/skipped.test.ts","kind":"idle"}` + "\n"; string(got) != want {
		t.Fatalf("the record is %q, want %q", got, want)
	}
}
