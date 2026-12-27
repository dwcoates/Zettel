package vitestmeasure

import (
	"bytes"
	"context"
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

func TestParseArgs(t *testing.T) {
	// Arrange: the webapp, found from this test's own place in the repository.
	root, err := redundancy.FindRoot(".")
	if err != nil {
		t.Fatal(err)
	}

	// Act
	a, err := ParseArgs([]string{"-package", filepath.Join(root, "src", "webapp"), "-config", "vitest.config.ts,vitest.integration.config.ts", "-tests", "test/a.test.ts, test/b/*.test.ts", "-mutate", "src/a.ts, src/b/**/*.ts", "-pin", "test/a.test.ts > one", "-out", "/o"}, &bytes.Buffer{})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if a.Root != root || a.Package != filepath.Join(root, "src", "webapp") || a.Runs != 2 || a.Jobs != DefaultJobs() || a.Tests == nil || len(a.Suites) == 0 ||
		!reflect.DeepEqual(a.Configs, []string{"vitest.config.ts", "vitest.integration.config.ts"}) || !reflect.DeepEqual(a.Only, []string{"test/a.test.ts", "test/b/*.test.ts"}) ||
		!reflect.DeepEqual(a.Mutate, []string{"src/a.ts", "src/b/**/*.ts"}) || !reflect.DeepEqual(a.Pins, []string{"test/a.test.ts > one"}) {
		t.Errorf("args = %+v", a)
	}
	if _, err := os.Stat(a.Worker); err != nil {
		t.Errorf("the worker: %v", err)
	}
}

func TestParseArgsOfAPackagesOwnConfig(t *testing.T) {
	// Act: "." is a directory of this repository.
	a, err := ParseArgs([]string{"-package", ".", "-mutate", "a", "-out", "/o"}, &bytes.Buffer{})

	// Assert
	if err != nil || !reflect.DeepEqual(a.Configs, []string{DefaultConfigFile}) || len(a.Only) != 0 {
		t.Errorf("args = %+v (%v)", a, err)
	}
}

func TestParseArgsRefuses(t *testing.T) {
	for _, tc := range []struct {
		name string
		argv []string
		want string
	}{
		{"no -out", []string{"-package", ".", "-mutate", "a"}, "-out is required"},
		{"no -package", []string{"-mutate", "src/a.ts", "-out", "/o"}, "-package is required"},
		{"no -mutate", []string{"-package", ".", "-out", "/o"}, "-mutate is required"},
		{"no config", []string{"-package", ".", "-mutate", "a", "-out", "/o", "-config", ","}, "-config names none"},
		{"no test file", []string{"-package", ".", "-mutate", "a", "-out", "/o", "-tests", ","}, "-tests names none"},
		{"a stray argument", []string{"-package", ".", "-mutate", "a", "-out", "/o", "x"}, "unexpected arguments: x"},
		{"no worker", []string{"-package", ".", "-mutate", "a", "-out", "/o", "-jobs", "0"}, "-jobs must be at least 1"},
		{"no core", []string{"-package", ".", "-mutate", "a", "-out", "/o", "-procs", "0"}, "-procs must be at least 1"},
		{"more cores than one process may hold", []string{"-package", ".", "-mutate", "a", "-out", "/o", "-procs", "5"}, "-procs must be at most 4"},
		{"a package outside the repository", []string{"-package", "/", "-mutate", "a", "-out", "/o"}, "holds tools/test/runner/roster"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			_, err := ParseArgs(tc.argv, &bytes.Buffer{})

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCommandLogsAFailureOnce(t *testing.T) {
	for _, tc := range []struct {
		name, background string
		argv             []string
		code             int
		says             string
	}{
		{"at normal priority", "", nil, 78, "refused at normal priority"},
		{"a bad argument", "1", []string{"-out", "/o"}, 2, "-package is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			t.Setenv(redundancy.EnvBackground, tc.background)
			var said bytes.Buffer

			// Act
			code := Command(context.Background(), &run.Log{Out: &said, Err: &said, Now: time.Now}, tc.argv, proc.OSExec, nil)

			// Assert
			if code != tc.code || strings.Count(said.String(), tc.says) != 1 {
				t.Fatalf("exit %d, saying:\n%s", code, said.String())
			}
		})
	}
}

// A NAME IN USE IS PASSED OVER, never shared, and the directory's path leaves
// a socket beneath it room.
func TestShortDir(t *testing.T) {
	// Arrange
	parent := t.TempDir()
	names := []string{"AAAAAxx", "AAAAAyy", "BBBBBzz"}
	text := func() string {
		next := names[0]
		names = names[1:]
		return next
	}

	// Act
	first, err1 := shortDir(parent, text)
	second, err2 := shortDir(parent, text)
	_, none := shortDir(filepath.Join(parent, "none"), func() string { return "CCCCC" })

	// Assert
	if err1 != nil || err2 != nil || first != filepath.Join(parent, "zaaaaa") || second != filepath.Join(parent, "zbbbbb") {
		t.Errorf("made %s (%v), then %s (%v)", first, err1, second, err2)
	}
	if none == nil {
		t.Error("a parent that is not there has a directory made in it")
	}
}
