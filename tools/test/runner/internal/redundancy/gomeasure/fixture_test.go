package gomeasure

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zettel/testrun/internal/redundancy/measure"
	"zettel/testrun/internal/redundancy/proc"
	"zettel/testrun/internal/run"
)

func quietLog() (*run.Log, *bytes.Buffer) {
	var out bytes.Buffer
	return &run.Log{Out: &out, Err: &out, Now: time.Now}, &out
}

func writeModule(t *testing.T, files map[string]string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, src := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func measured(t *testing.T, module, out string, exec, fenced proc.Exec, suites ...Suite) (map[string]*measure.Matrix, string, error) {
	t.Helper()
	return measureWith(t, module, out, exec, fenced, func(*Config) {}, suites...)
}

func measureWith(t *testing.T, module, out string, exec, fenced proc.Exec, edit func(*Config), suites ...Suite) (map[string]*measure.Matrix, string, error) {
	t.Helper()
	t.Setenv("GOWORK", "off")
	cfg := Config{Module: module, Suites: suites, Mutate: []string{"./..."}, Runs: 1, Out: out, Scratch: t.TempDir(),
		Go: "go", MaxLoad: 1e9, QuietWait: time.Minute, Procs: proc.DefaultProcs, Jobs: 2}
	edit(&cfg)
	log, said := quietLog()
	xs, err := Measure(context.Background(), cfg, exec, fenced, log)
	by := map[string]*measure.Matrix{}
	for _, x := range xs {
		by[strings.TrimPrefix(x.Package, "shop/")] = x
	}
	return by, said.String(), err
}

func kept(x *measure.Matrix) string {
	var names []string
	for _, t := range x.Tests {
		if t.Keep {
			names = append(names, t.Name)
		}
	}
	return strings.Join(names, " ")
}
