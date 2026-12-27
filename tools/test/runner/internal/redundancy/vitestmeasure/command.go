package vitestmeasure

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"zettel/testrun/caselist"
	"zettel/testrun/internal/redundancy"
	"zettel/testrun/internal/redundancy/fence"
	"zettel/testrun/internal/redundancy/measure"
	"zettel/testrun/internal/redundancy/proc"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/suites"
	"zettel/testrun/roster"
)

// Args are `testrun redundancy vitest`'s arguments.
type Args struct {
	Config
	KeepScratch bool
}

// ParseArgs reads `testrun redundancy vitest`'s command line.
func ParseArgs(argv []string, stderr io.Writer) (Args, error) {
	fs := flag.NewFlagSet("testrun redundancy vitest", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var a Args
	var mutate, pins, configs, only string
	fs.StringVar(&a.Out, "out", "", "directory the matrix.json and report.md are written under (required)")
	fs.StringVar(&a.Package, "package", "", "the npm package directory, e.g. webapp (required)")
	fs.StringVar(&configs, "config", DefaultConfigFile, "comma-separated vitest configs of it whose tests are measured together, relative to -package")
	fs.StringVar(&only, "tests", "", "comma-separated globs of the test files measured, relative to -package (default: every one of -config); no other is run, so a fault only another catches counts as caught by none")
	fs.StringVar(&mutate, "mutate", "", "comma-separated globs of the sources that hold faults, relative to -package (required); a test is judged by these alone")
	fs.IntVar(&a.Runs, "runs", 2, "traces per test, unioned")
	fs.StringVar(&pins, "pin", "", "comma-separated tests kept whatever they catch, each \"<file> > <describe> > <test>\", a comma of its own written \\,")
	fs.BoolVar(&a.KeepScratch, "keep-scratch", false, "keep the scratch directory")
	fs.Float64Var(&a.MaxLoad, "max-load", proc.DefaultMaxLoad, "the most one-minute load average the measurement goes on under")
	fs.DurationVar(&a.QuietWait, "quiet-wait", proc.DefaultQuietWait, "how long to wait for the load to drop before failing")
	fs.IntVar(&a.Procs, "procs", proc.DefaultProcs, "GOMAXPROCS for what the tests start")
	fs.IntVar(&a.Jobs, "jobs", DefaultJobs(), "how many vitest processes run at once")
	if err := fs.Parse(argv); err != nil {
		return Args{}, err
	}
	a.Mutate, a.Pins, a.Configs, a.Only = caselist.SplitList(mutate), caselist.SplitList(pins), caselist.SplitList(configs), caselist.SplitList(only)
	switch {
	case fs.NArg() != 0:
		return Args{}, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	case a.Out == "":
		return Args{}, fmt.Errorf("-out is required")
	case a.Package == "":
		return Args{}, fmt.Errorf("-package is required")
	case len(a.Mutate) == 0:
		return Args{}, fmt.Errorf("-mutate is required")
	case len(a.Configs) == 0:
		return Args{}, fmt.Errorf("-config names none")
	case only != "" && len(a.Only) == 0:
		return Args{}, fmt.Errorf("-tests names none")
	case a.Procs < 1:
		return Args{}, fmt.Errorf("-procs must be at least 1, got %d", a.Procs)
	case a.Procs > proc.WideProcs:
		return Args{}, fmt.Errorf("-procs must be at most %d, the cores one process may hold seats for, got %d", proc.WideProcs, a.Procs)
	case a.Jobs < 1:
		return Args{}, fmt.Errorf("-jobs must be at least 1, got %d", a.Jobs)
	}
	var err error
	// The real path, as vite names every module.
	if a.Package, err = redundancy.RealPath(a.Package); err != nil {
		return Args{}, err
	}
	if a.Root, err = redundancy.FindRoot(a.Package); err != nil {
		return Args{}, err
	}
	a.Worker = filepath.Join(a.Root, "tools", "test", "runner", "internal", "redundancy", "vitestmeasure", "js", "worker.mjs")
	a.Suites = roster.Suites
	a.Tests = func(config string) ([]string, error) { return suites.VitestFilesUnder(a.Root, a.Package, config) }
	return a, nil
}

// fencedMeasure is Measure with every worker inside a fence.
func fencedMeasure(ctx context.Context, cfg Config, exec proc.Exec, log *run.Log) (x *measure.Matrix, err error) {
	workers := WorkersDir(cfg.Scratch)
	if err := os.MkdirAll(workers, 0o755); err != nil {
		return nil, fmt.Errorf("vitestmeasure: %w", err)
	}
	f, err := fence.New(ctx, log)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	return Measure(ctx, cfg, exec, Short(f, exec, workers), f.Refresh, log)
}

// envTmpParent names the directory a vitest config's global setup makes the
// run's own temporary root in, in place of /tmp
// (agent-shim/claude/shim/test/run-tmp-root.ts).
const envTmpParent = "ZETTEL_VITEST_TMP_PARENT"

// Short runs each process inside the fence with a directory of its own beneath
// /tmp to write in. The fence's own root is too long for one: a unix socket's
// path is at most 104 bytes, and the longest the shim's tests make leaves room
// for seven more than /tmp takes.
func Short(f *fence.Fence, exec proc.Exec, writable string) proc.Exec {
	return func(ctx context.Context, c proc.Cmd) (res proc.Result, err error) {
		dir, err := shortDir("/tmp", rand.Text)
		if err != nil {
			return res, err
		}
		defer func() { err = errors.Join(err, fence.Remove(dir)) }()
		c.Env = append(slices.Clone(c.Env), envTmpParent+"="+dir)
		return f.Exec(exec, writable, dir)(ctx, c)
	}
}

// shortDir makes a new directory in parent, its name of six characters, from
// what text says next.
func shortDir(parent string, text func() string) (string, error) {
	for {
		dir := filepath.Join(parent, "z"+strings.ToLower(text()[:5]))
		err := os.Mkdir(dir, 0o700)
		if err == nil {
			return dir, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("vitestmeasure: %w", err)
		}
	}
}

// Command is `testrun redundancy vitest`: measure the tests of a
// package's vitest configs and write matrix.json and report.md under -out.
//
// Its workers hold their core seats while they serve.
func Command(ctx context.Context, log *run.Log, argv []string, exec proc.Exec, seats *proc.Seats) int {
	if code := redundancy.RefusedAtNormalPriority(log); code != 0 {
		return code
	}
	a, err := ParseArgs(argv, os.Stderr)
	if err != nil {
		log.Errorf("redundancy: %v", err)
		return 2
	}
	scratch, remove, err := redundancy.Scratch(log, a.KeepScratch)
	if err != nil {
		log.Errorf("redundancy: %v", err)
		return 1
	}
	defer remove()
	a.Scratch, a.Seats = scratch, seats
	x, err := fencedMeasure(ctx, a.Config, exec, log)
	if err != nil {
		log.Errorf("redundancy: %v", err)
		return 1
	}
	log.Infof("redundancy: %s", x.Summary())
	return 0
}
