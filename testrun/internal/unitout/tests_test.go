package unitout

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func writeTests(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tests.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func at(s float64) time.Time {
	return time.Unix(1_800_000_000, 0).Add(time.Duration(s * float64(time.Second)))
}

func TestParseGoReadsEveryTestAndSubtest(t *testing.T) {
	// Arrange
	out := []byte(strings.Join([]string{
		"=== RUN   TestA",
		"=== RUN   TestA/one",
		"    --- PASS: TestA/one (0.25s)",
		"    --- SKIP: TestA/two (0.00s)",
		"--- FAIL: TestA (0.30s)",
		"--- PASS: TestB (1.5s)",
		"ok  	x	1.2s",
	}, "\n"))

	// Act
	got, err := ParseGo("daemon", "zettel/daemon/internal/x", out)

	// Assert
	want := []Test{
		{Suite: "daemon", Name: "zettel/daemon/internal/x.TestA/one", Outcome: Pass, Seconds: 0.25},
		{Suite: "daemon", Name: "zettel/daemon/internal/x.TestA/two", Outcome: Skip, Seconds: 0},
		{Suite: "daemon", Name: "zettel/daemon/internal/x.TestA", Outcome: Fail, Seconds: 0.3},
		{Suite: "daemon", Name: "zettel/daemon/internal/x.TestB", Outcome: Pass, Seconds: 1.5},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseGo = %+v, %v; want %+v", got, err, want)
	}
}

func TestParseGoGivesEachTestItsLatestStart(t *testing.T) {
	// Arrange: TestA/one ran, paused, and its clock restarted at its CONT.
	run, cont, b := at(1), at(2.5), at(3)
	out := []byte(strings.Join([]string{
		StartLine(at(0), "TestA"),
		"=== RUN   TestA",
		StartLine(run, "TestA/one"),
		"=== RUN   TestA/one",
		"=== PAUSE TestA/one",
		StartLine(cont, "TestA/one"),
		"=== CONT  TestA/one",
		"    --- PASS: TestA/one (0.25s)",
		"--- PASS: TestA (0.30s)",
		StartLine(b, "TestB"),
		"=== RUN   TestB",
		"--- PASS: TestB (1.5s)",
	}, "\n"))

	// Act
	got, err := ParseGo("daemon", "x", out)

	// Assert
	want := map[string]time.Time{"x.TestA/one": cont, "x.TestA": at(0), "x.TestB": b}
	if err != nil || len(got) != len(want) {
		t.Fatalf("ParseGo = %+v, %v", got, err)
	}
	for _, tt := range got {
		if !tt.Start.Equal(want[tt.Name]) {
			t.Fatalf("%s started %v; want %v", tt.Name, tt.Start, want[tt.Name])
		}
	}
}

func TestParseGoRefusesAnUnreadableStart(t *testing.T) {
	// Arrange
	out := []byte(StartMarker + " 99999999999999999999.5 TestA\n--- PASS: TestA (0.01s)\n")

	// Act
	_, err := ParseGo("daemon", "x", out)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "unreadable start") {
		t.Fatalf("ParseGo = %v; want the unreadable start named", err)
	}
}

func TestStartLineRoundTripsItsInstant(t *testing.T) {
	// Arrange
	want := time.Unix(1_800_000_000, 123_456_789)

	// Act
	name, got, ok, err := startOf(StartLine(want, "TestX/y"))

	// Assert
	if err != nil || !ok || name != "TestX/y" || !got.Equal(want) {
		t.Fatalf("startOf(StartLine) = %q, %v, %v, %v; want TestX/y at %v", name, got, ok, err, want)
	}
}

func TestParseERTReadsEveryResultLine(t *testing.T) {
	// Arrange
	out := []byte(strings.Join([]string{
		"Running 3 tests (2026-10-23 17:00:54-0400, selector `t')",
		"   passed  1/3  zettel-test-a (0.000231 sec)",
		"   FAILED  2/3  zettel-test-b (1.500000 sec) at lisp/test-x.el:12",
		"  skipped  3/3  zettel-test-c (0.000010 sec)",
		"Ran 3 tests, 1 results as expected",
	}, "\n"))

	// Act
	got, err := ParseERT("elisp", out)

	// Assert
	want := []Test{
		{Suite: "elisp", Name: "zettel-test-a", Outcome: Pass, Seconds: 0.000231},
		{Suite: "elisp", Name: "zettel-test-b", Outcome: Fail, Seconds: 1.5},
		{Suite: "elisp", Name: "zettel-test-c", Outcome: Skip, Seconds: 0.00001},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseERT = %+v, %v; want %+v", got, err, want)
	}
}

func TestParseERTGivesEachTestTheFileWhoseItemLineFollowsIt(t *testing.T) {
	// Arrange: the driver runs each file's tests, then ends the file with its
	// item line; the last file crashed before its line.
	out := []byte(strings.Join([]string{
		"   passed  1/2  zettel-test-a (0.000231 sec)",
		"   FAILED  2/2  zettel-test-b (0.000100 sec)",
		ItemMarker + " test-x.el 0.500000",
		"   passed  1/1  zettel-test-c (0.000010 sec)",
		ItemMarker + " test-y.el 0.250000",
		"   passed  1/1  zettel-test-d (0.000010 sec)",
	}, "\n"))

	// Act
	got, err := ParseERT("elisp", out)

	// Assert
	if err != nil {
		t.Fatalf("ParseERT: %v", err)
	}
	files := map[string]string{}
	for _, tt := range got {
		files[tt.Name] = tt.File
	}
	want := map[string]string{"zettel-test-a": "test-x.el", "zettel-test-b": "test-x.el", "zettel-test-c": "test-y.el", "zettel-test-d": ""}
	if !reflect.DeepEqual(files, want) {
		t.Fatalf("files = %v, want %v", files, want)
	}
}

func TestParseSourceCheckFailsOnlyTheSourcesItNames(t *testing.T) {
	tests := []struct {
		name    string
		lines   []string
		want    []Test
		wantErr string
	}{
		{name: "one source warns", lines: []string{
			"TESTRUN-ITEM lisp/a.el 0.200000",
			"=== lisp/b.el", "b.el:3:1: Warning: FAIL: lisp/a.el is only quoted here", "FAIL: lisp/b.el",
			"TESTRUN-ITEM lisp/b.el 0.300000",
		}, want: []Test{
			{Suite: "bc", Name: "lisp/a.el", File: "lisp/a.el", Outcome: Pass, Seconds: 0.2},
			{Suite: "bc", Name: "lisp/b.el", File: "lisp/b.el", Outcome: Fail, Seconds: 0.3},
		}},
		{name: "a source with no report", lines: []string{"TESTRUN-ITEM lisp/a.el 0.200000"}, wantErr: "no timing reported for [lisp/b.el]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := ParseSourceCheck("bc", []byte(strings.Join(tt.lines, "\n")), []string{"lisp/a.el", "lisp/b.el"})

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q in it", err, tt.wantErr)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ParseSourceCheck = %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
}

func TestParseERTGivesEachTestTheStartTheDriverWrote(t *testing.T) {
	// Arrange: the driver writes six decimals.
	out := []byte(strings.Join([]string{
		StartMarker + " 1800000000.250000 zettel-test-a",
		"   passed  1/1  zettel-test-a (0.000231 sec)",
	}, "\n"))

	// Act
	got, err := ParseERT("elisp", out)

	// Assert
	if err != nil || len(got) != 1 || !got[0].Start.Equal(at(0.25)) {
		t.Fatalf("ParseERT = %+v, %v; want zettel-test-a started at %v", got, err, at(0.25))
	}
}

func TestParseVitestNamesEachTestByItsFileAndSuitesAndKeepsItsFile(t *testing.T) {
	// Arrange
	path := writeTests(t, `[{"file":"/pkg/test/a.test.ts","name":"suite > case","state":"pass","seconds":0.012},
		{"file":"/pkg/test/a.test.ts","name":"other","state":"todo","seconds":0}]`)

	// Act
	got, err := ParseVitest("webapp", path, "/pkg")

	// Assert
	want := []Test{
		{Suite: "webapp", Name: "test/a.test.ts > suite > case", Outcome: Pass, File: "test/a.test.ts", Seconds: 0.012},
		{Suite: "webapp", Name: "test/a.test.ts > other", Outcome: Skip, File: "test/a.test.ts", Seconds: 0},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseVitest = %+v, %v; want %+v", got, err, want)
	}
}

func TestParseVitestGivesEachRunTestItsStart(t *testing.T) {
	// Arrange
	path := writeTests(t, `[{"file":"/pkg/a.test.ts","name":"ran","state":"pass","seconds":0.5,"start":1800000000.5},
		{"file":"/pkg/a.test.ts","name":"skipped","state":"skip","seconds":0}]`)

	// Act
	got, err := ParseVitest("webapp", path, "/pkg")

	// Assert
	if err != nil || len(got) != 2 {
		t.Fatalf("ParseVitest = %+v, %v", got, err)
	}
	if !got[0].Start.Equal(at(0.5)) || !got[1].Start.IsZero() {
		t.Fatalf("starts = %v, %v; want %v and none", got[0].Start, got[1].Start, at(0.5))
	}
}

func TestParseVitestRefusesABrokenTestsFile(t *testing.T) {
	tests := []struct {
		name    string
		content string
		missing bool
		want    string
	}{
		{name: "no file", missing: true, want: "read the chunk's tests file"},
		{name: "not JSON", content: `{`, want: "is not an items-reporter tests file"},
		{name: "an unknown state", content: `[{"file":"/p/a","name":"x","state":"run","seconds":1}]`, want: `in state "run"`},
		{name: "a negative time", content: `[{"file":"/p/a","name":"x","state":"pass","seconds":-1}]`, want: "taking -1 seconds"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "absent.json")
			if !tt.missing {
				path = writeTests(t, tt.content)
			}

			// Act
			_, err := ParseVitest("webapp", path, "/p")

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ParseVitest = %v, want an error saying %q", err, tt.want)
			}
		})
	}
}

func TestParseHarnessGroupsGivesEachGroupItsOwnOutcome(t *testing.T) {
	both := "TESTRUN-ITEM b 2\nTESTRUN-ITEM a 1\n"
	tests := []struct {
		name    string
		out     string
		passed  bool
		want    []Test
		wantErr string
	}{
		{name: "every group passed", out: both, passed: true, want: []Test{
			{Suite: "h", Name: "a", Outcome: Pass, Seconds: 1}, {Suite: "h", Name: "b", Outcome: Pass, Seconds: 2}}},
		{name: "a group beside a failed one passed", out: "  FAIL: a case\nTESTRUN-FAILED b\n" + both, want: []Test{
			{Suite: "h", Name: "a", Outcome: Pass, Seconds: 1}, {Suite: "h", Name: "b", Outcome: Fail, Seconds: 2}}},
		{name: "a failed harness naming no group", out: both, wantErr: "says none of its groups [a b] did"},
		{name: "a passed harness naming a failed group", out: "TESTRUN-FAILED a\n" + both, passed: true, wantErr: "says 1 of its groups failed"},
		{name: "a failed group the chunk was not given", out: "TESTRUN-FAILED z\n" + both, wantErr: `failed group "z"`},
		{name: "a group that never ended", out: "TESTRUN-ITEM a 1\n", wantErr: "no timing reported for [b]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := ParseHarnessGroups("h", []byte(tt.out), []string{"a", "b"}, tt.passed)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) || got != nil {
					t.Fatalf("ParseHarnessGroups = %+v, %v; want no test and %q", got, err, tt.wantErr)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ParseHarnessGroups = %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
}

func TestWithLogRecords(t *testing.T) {
	tests := []struct {
		name    string
		counts  map[string]int
		want    map[string]int
		wantErr string
	}{
		{name: "each counted test gets its records", counts: map[string]int{"TestA": 7, "TestA/sub": 2}, want: map[string]int{"internal/x.TestA": 7, "internal/x.TestA/sub": 2}},
		{name: "no counts leave every test uncounted", counts: nil, want: map[string]int{}},
		{name: "a count naming no reported test is refused", counts: map[string]int{"TestA": 1, "TestGone": 3}, wantErr: "did not report: TestGone"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			reported := []Test{{Name: "internal/x.TestA"}, {Name: "internal/x.TestA/sub"}, {Name: "internal/x.TestB"}}

			// Act
			err := WithLogRecords(reported, "internal/x", tt.counts)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want one containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range reported {
				want, counted := tt.want[r.Name]
				if r.HasLogRecords != counted || r.LogRecords != want {
					t.Fatalf("%s: records %d (counted %v), want %d (%v)", r.Name, r.LogRecords, r.HasLogRecords, want, counted)
				}
			}
		})
	}
}

func TestTimed(t *testing.T) {
	started := time.Unix(100, 0)
	tests := []struct {
		name    string
		tests   []Test
		want    bool
		wantErr string
	}{
		{name: "every test says", tests: []Test{{Start: started, Seconds: 1}, {Start: started}}, want: true},
		{name: "none says", tests: []Test{{Seconds: 1}, {Seconds: 3}}},
		{name: "one that never ran counts as neither", tests: []Test{{Start: started, Seconds: 1}, {Name: "skipped"}}, want: true},
		{name: "one that ran and does not say, beside one that does", tests: []Test{{Start: started, Seconds: 1}, {Seconds: 1}}, wantErr: "1 of the unit's tests say when they started and 1 that took time do not"},
		{name: "no tests"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := Timed(tt.tests)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to mention %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("Timed = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}
