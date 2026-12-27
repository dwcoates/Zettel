package gomeasure

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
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

// goCache is the rewritten builds' cache, which every measurement shares so
// the next relinks only. The go command drops what none used for days.
const goCache = "/tmp/zettel-redundancy-gocache"

// Args are `testrun redundancy go`'s arguments.
type Args struct {
	Config
	KeepScratch bool
}

// rosterSuites are the suites of one named roster Go suite: every tested
// package, and every package of its tagged integration pass, each with the
// programs the roster says it spawns. The ordinary packages come first, so
// what they catch is known when the integration pass is read against it.
func rosterSuites(root, name string) ([]Suite, string, error) {
	s, ok := roster.Lookup(name)
	if !ok || (s.Kind != roster.GoModule && s.Kind != roster.E2E) {
		return nil, "", fmt.Errorf("-roster-suite %q is no Go suite of the roster", name)
	}
	pkgs, ipkgs, err := suites.GoSuitePackages(suites.Layout{Repo: root}, s)
	if err != nil {
		return nil, "", err
	}
	var out []Suite
	for _, rel := range pkgs {
		out = append(out, Suite{Package: "./" + rel, Programs: s.Programs[rel]})
	}
	for _, rel := range ipkgs {
		out = append(out, Suite{Package: "./" + rel, Tags: s.IntegrationTags, Programs: s.Programs[rel]})
	}
	return out, filepath.Join(root, s.Path), nil
}

// readSuites reads a -suites file.
func readSuites(path string) ([]Suite, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read -suites %s: %w", path, err)
	}
	var s []Suite
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("decode -suites %s: %w", path, err)
	}
	if len(s) == 0 {
		return nil, fmt.Errorf("-suites %s names no suite", path)
	}
	for i, x := range s {
		if x.Package == "" {
			return nil, fmt.Errorf("-suites %s: suite %d names no Package", path, i)
		}
	}
	return s, nil
}

// ParseArgs reads `testrun redundancy go`'s command line.
func ParseArgs(argv []string, stderr io.Writer) (Args, error) {
	fs := flag.NewFlagSet("testrun redundancy go", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var a Args
	var pkg, tests, tags, programs, suitesFile, rosterSuite, mutate, pins string
	fs.StringVar(&a.Out, "out", "", "directory each package's matrix.json and report.md are written under (required)")
	fs.StringVar(&a.Module, "module", "", "the Go module's root (required without -roster-suite)")
	fs.StringVar(&pkg, "pkg", "", "comma-separated packages to measure, relative to -module, e.g. ./internal/workspace")
	fs.StringVar(&tests, "tests", "", "comma-separated test files whose tests are candidates (default: every one); the package's other tests still count as catching what they catch")
	fs.StringVar(&tags, "tags", "", "the build tags -pkg's tests compile under")
	fs.StringVar(&programs, "programs", "", "comma-separated roster programs -pkg's tests spawn; such a package is traced, never chosen from")
	fs.StringVar(&suitesFile, "suites", "", "a JSON file listing the packages to measure ([{Package, Tags, Tests, Programs}]), instead of -pkg")
	fs.StringVar(&rosterSuite, "roster-suite", "", "measure every package of this roster Go suite, its integration pass traced last, instead of -pkg")
	fs.StringVar(&mutate, "mutate", "./...", "comma-separated package patterns that hold faults; naming fewer than all hides what the measured tests alone catch of the packages they use")
	fs.IntVar(&a.Runs, "runs", 2, "traces per test, unioned")
	fs.StringVar(&pins, "pin", "", "comma-separated tests kept whatever they catch")
	fs.StringVar(&a.Go, "go", "go", "the go command")
	fs.BoolVar(&a.KeepScratch, "keep-scratch", false, "keep the scratch directory")
	fs.Float64Var(&a.MaxLoad, "max-load", proc.DefaultMaxLoad, "the most one-minute load average the measurement goes on under")
	fs.DurationVar(&a.QuietWait, "quiet-wait", proc.DefaultQuietWait, "how long to wait for the load to drop before failing")
	fs.IntVar(&a.Procs, "procs", proc.DefaultProcs, "GOMAXPROCS for every test process the measurement runs and they spawn")
	fs.IntVar(&a.Jobs, "jobs", DefaultJobs(), "how many test processes run at once")
	if err := fs.Parse(argv); err != nil {
		return Args{}, err
	}
	if fs.NArg() != 0 {
		return Args{}, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	named := 0
	for _, v := range []string{pkg, suitesFile, rosterSuite} {
		if v != "" {
			named++
		}
	}
	switch {
	case a.Out == "":
		return Args{}, fmt.Errorf("-out is required")
	case a.Procs < 1:
		return Args{}, fmt.Errorf("-procs must be at least 1, got %d", a.Procs)
	case a.Procs > proc.WideProcs:
		return Args{}, fmt.Errorf("-procs must be at most %d, the cores one process may hold seats for, got %d", proc.WideProcs, a.Procs)
	case a.Jobs < 1:
		return Args{}, fmt.Errorf("-jobs must be at least 1, got %d", a.Jobs)
	case named != 1:
		return Args{}, fmt.Errorf("name exactly one of -pkg, -suites and -roster-suite")
	case pkg == "" && (tests != "" || tags != "" || programs != ""):
		return Args{}, fmt.Errorf("-tests, -tags and -programs describe -pkg; with -suites or -roster-suite each package says its own")
	case a.Module == "" && rosterSuite == "":
		return Args{}, fmt.Errorf("-module is required")
	}
	from := a.Module
	if from == "" {
		from = "."
	}
	var err error
	if a.Root, err = redundancy.FindRoot(from); err != nil {
		return Args{}, err
	}
	switch {
	case rosterSuite != "":
		s, module, err := rosterSuites(a.Root, rosterSuite)
		if err != nil {
			return Args{}, err
		}
		if a.Suites = s; a.Module == "" {
			a.Module = module
		}
	case pkg != "":
		for _, p := range caselist.SplitList(pkg) {
			a.Suites = append(a.Suites, Suite{Package: p, Tags: tags, Tests: caselist.SplitList(tests), Programs: caselist.SplitList(programs)})
		}
	default:
		if a.Suites, err = readSuites(suitesFile); err != nil {
			return Args{}, err
		}
	}
	a.Pins = caselist.SplitList(pins)
	a.Mutate, a.GoCache = caselist.SplitList(mutate), goCache
	// The real path, as go list answers every package's directory.
	if a.Module, err = redundancy.RealPath(a.Module); err != nil {
		return Args{}, err
	}
	return a, nil
}

// fencedMeasure is Measure with every test binary inside a fence.
func fencedMeasure(ctx context.Context, cfg Config, exec proc.Exec, log *run.Log) (done []*measure.Matrix, err error) {
	for _, d := range []string{TraceDir(cfg.Scratch), ProgramsDir(cfg.Scratch)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, fmt.Errorf("gomeasure: %w", err)
		}
	}
	f, err := fence.New(ctx, log)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	cfg.Before = f.Refresh
	return Measure(ctx, cfg, exec, f.Exec(exec, TraceDir(cfg.Scratch), ProgramsDir(cfg.Scratch)), log)
}

// Command is `testrun redundancy go`: measure each package and write its
// matrix.json and report.md under -out, each process holding its core seats.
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
	done, err := fencedMeasure(ctx, a.Config, exec, log)
	for _, x := range done {
		log.Infof("redundancy: %s", x.Summary())
	}
	if err != nil {
		log.Errorf("redundancy: %v", err)
		return 1
	}
	return 0
}
