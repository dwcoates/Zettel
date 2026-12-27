package gomeasure

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"zettel/testrun/internal/redundancy"
	"zettel/testrun/internal/redundancy/proc"
	"zettel/testrun/internal/run"
)

// root is a repository holding only what marks one, and a module in it.
func root(t *testing.T) string {
	t.Helper()
	return filepath.Join(writeModule(t, map[string]string{"tools/test/runner/roster/roster.go": "", "m/go.mod": "module m\n"}), "m")
}

func TestParseArgs(t *testing.T) {
	module := root(t)
	file := filepath.Join(t.TempDir(), "s.json")
	if err := os.WriteFile(file, []byte(`[{"Package":"./a"},{"Package":"./b","Tags":"integration","Programs":["git"]}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		argv   []string
		suites []Suite
		mutate []string
	}{
		{"several packages", []string{"-pkg", "./a, ./b"}, []Suite{{Package: "./a"}, {Package: "./b"}}, []string{"./..."}},
		{"files narrow the candidates", []string{"-pkg", "./a", "-tests", "x_test.go,y_test.go"}, []Suite{{Package: "./a", Tests: []string{"x_test.go", "y_test.go"}}}, []string{"./..."}},
		{"a package that spawns programs", []string{"-pkg", "./a", "-tags", "integration", "-programs", "git"}, []Suite{{Package: "./a", Tags: "integration", Programs: []string{"git"}}}, []string{"./..."}},
		{"a file of packages", []string{"-suites", file}, []Suite{{Package: "./a"}, {Package: "./b", Tags: "integration", Programs: []string{"git"}}}, []string{"./..."}},
		{"the packages holding faults are named", []string{"-pkg", "./a", "-mutate", "./a,./b"}, []Suite{{Package: "./a"}}, []string{"./a", "./b"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			a, err := ParseArgs(append([]string{"-module", module, "-out", "/o"}, tc.argv...), &bytes.Buffer{})

			// Assert
			if err != nil || !reflect.DeepEqual(a.Suites, tc.suites) || !reflect.DeepEqual(a.Mutate, tc.mutate) {
				t.Fatalf("%+v, %v", a, err)
			}
			if a.Module != module || a.Root != filepath.Dir(module) || a.Runs != 2 || a.Jobs != DefaultJobs() || a.Procs != proc.DefaultProcs || a.Go != "go" || a.GoCache != goCache {
				t.Fatalf("defaults %+v", a)
			}
		})
	}
}

func TestParseArgsRefuses(t *testing.T) {
	module := root(t)
	file := func(s string) string {
		p := filepath.Join(t.TempDir(), "s.json")
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cases := []struct {
		name string
		argv []string
		want string
	}{
		{"no -out", []string{"-module", module, "-pkg", "./a"}, "-out is required"},
		{"no -module", []string{"-pkg", "./a", "-out", "/o"}, "-module is required"},
		{"no subject", []string{"-module", module, "-out", "/o"}, "exactly one of -pkg, -suites and -roster-suite"},
		{"two subjects", []string{"-module", module, "-out", "/o", "-pkg", "./a", "-roster-suite", "daemon"}, "exactly one of -pkg, -suites and -roster-suite"},
		{"-tests beside -suites", []string{"-module", module, "-out", "/o", "-suites", "/s", "-tests", "a_test.go"}, "each package says its own"},
		{"no worker", []string{"-module", module, "-out", "/o", "-pkg", "./a", "-jobs", "0"}, "-jobs must be at least 1"},
		{"no core", []string{"-module", module, "-out", "/o", "-pkg", "./a", "-procs", "0"}, "-procs must be at least 1"},
		{"a process wider than its seats", []string{"-module", module, "-out", "/o", "-pkg", "./a", "-procs", "5"}, "-procs must be at most 4"},
		{"a stray argument", []string{"-module", module, "-out", "/o", "-pkg", "./a", "extra"}, "unexpected arguments: extra"},
		{"a module outside a repository", []string{"-module", t.TempDir(), "-out", "/o", "-pkg", "./a"}, "roster"},
		{"an unreadable -suites", []string{"-module", module, "-out", "/o", "-suites", "/gone.json"}, "read -suites /gone.json"},
		{"a -suites that is no list", []string{"-module", module, "-out", "/o", "-suites", file("{")}, "decode -suites"},
		{"an empty -suites", []string{"-module", module, "-out", "/o", "-suites", file("[]")}, "names no suite"},
		{"a suite with no package", []string{"-module", module, "-out", "/o", "-suites", file(`[{"Tags":"x"}]`)}, "suite 0 names no Package"},
		{"a suite the roster lacks", []string{"-module", module, "-out", "/o", "-roster-suite", "nope"}, `"nope" is no Go suite`},
		{"a flag of the retired measurement", []string{"-module", module, "-out", "/o", "-pkg", "./a", "-hang-bound", "1s"}, "-hang-bound"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			_, err := ParseArgs(tc.argv, &bytes.Buffer{})

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ParseArgs: %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCommandLogsAFailureOnce(t *testing.T) {
	module := root(t)
	never := func(context.Context, proc.Cmd) (proc.Result, error) {
		return proc.Result{}, errors.New("no such command")
	}
	cases := []struct {
		name, background string
		argv             []string
		code             int
		want             string
	}{
		{"at normal priority", "", nil, 78, "refused at normal priority"},
		{"with a bad command line", "1", nil, 2, "-out is required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			t.Setenv(redundancy.EnvBackground, tc.background)
			var out, errs bytes.Buffer
			log := &run.Log{Out: &out, Err: &errs, Now: time.Now}

			// Act
			code := Command(context.Background(), log, append([]string{"-module", module}, tc.argv...), never, nil)

			// Assert
			if code != tc.code || strings.Count(errs.String(), "ERROR:") != 1 || !strings.Contains(errs.String(), tc.want) {
				t.Fatalf("code %d, log %q", code, errs.String())
			}
		})
	}
}

func TestABuildUsesTheMeasurementsCoresWithinWhatOneProcessMay(t *testing.T) {
	cases := []struct {
		name              string
		procs, jobs, want int
	}{
		{"one narrow worker", 2, 1, 2},
		{"as many as one may", 2, 2, proc.WideProcs},
		{"more workers than one process may stand for", 2, 8, proc.WideProcs},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			log, _ := quietLog()
			m := newMeasurer(Config{Procs: tc.procs, Jobs: tc.jobs}, nil, nil, log)

			// Act
			got := m.width()

			// Assert
			if got != tc.want {
				t.Fatalf("width %d, want %d", got, tc.want)
			}
		})
	}
}

// EVERY REWRITTEN BINARY RUNS INSIDE THE FENCE, whatever the command is asked.
func TestFencedMeasureFencesEveryTestRun(t *testing.T) {
	// Arrange
	t.Setenv("GOWORK", "off")
	module, scratch := writeModule(t, shop), t.TempDir()
	fenced, bare := 0, []string{}
	exec := func(ctx context.Context, c proc.Cmd) (proc.Result, error) {
		switch {
		case c.Path == "go", c.Path == "sysctl":
			return proc.OSExec(ctx, c)
		case c.Path == "/usr/bin/sandbox-exec":
			fenced++
			return proc.Result{Lines: []proc.Line{{Text: "--- SKIP: TestTotal (0.00s)"}}}, nil
		}
		bare = append(bare, c.Path)
		return proc.Result{}, nil
	}
	log, said := quietLog()
	held, asked := 0, 0
	seats := &proc.Seats{Log: log, Now: time.Now, Hold: func(string, int, float64) (func() error, error) {
		held++
		return func() error { return nil }, nil
	}}
	inner := exec
	exec = func(ctx context.Context, c proc.Cmd) (proc.Result, error) {
		if c.Path != "sysctl" {
			asked++
		}
		return inner(ctx, c)
	}

	// Act
	_, err := fencedMeasure(context.Background(), Config{Module: module, Suites: []Suite{{Package: "./cart"}}, Mutate: []string{"./..."}, Runs: 1,
		Out: t.TempDir(), Scratch: scratch, Go: "go", MaxLoad: 1e9, QuietWait: time.Minute, Procs: proc.DefaultProcs, Jobs: 1, Seats: seats}, exec, log)

	// Assert: the process with no test in it, and one a test. Every process
	// but the load's reading held its seats.
	if held != asked {
		t.Errorf("%d of %d processes held seats", held, asked)
	}
	if err != nil || fenced != 4 || len(bare) != 0 {
		t.Fatalf("%d fenced runs, others %q (%v)\n%s", fenced, bare, err, said)
	}
}
