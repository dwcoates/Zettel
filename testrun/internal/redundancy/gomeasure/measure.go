// Package gomeasure is the Go adapter of `testrun redundancy`: for each test
// package it learns which injected faults (gofault) each of its tests
// reaches and which would have changed anything there, runs every such fault
// against the tests it could fail, and picks the tests whose removal leaves
// every caught fault caught and every reached one reached.
package gomeasure

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"zettel/testrun/internal/gotest"
	"zettel/testrun/internal/redundancy"
	"zettel/testrun/internal/redundancy/gofault"
	"zettel/testrun/internal/redundancy/proc"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/suites"
	"zettel/testrun/roster"
	"zettel/testrun/testenv"
)

// Bounds, each measured on an M4 Max on 2026-12-23.
const (
	// listTimeout bounds the `go list -export` of a module: 16s for the
	// daemon with an empty build cache's packages compiled beside it.
	listTimeout = 5 * time.Minute
	// buildTimeout bounds one build of a rewritten test binary or program:
	// 60s for the first, which compiles the whole rewritten module.
	buildTimeout = 5 * time.Minute
	// firstContact bounds a test nothing has measured yet: go test's own
	// default for a package.
	firstContact = 10 * time.Minute
	// startSlack is added to three times the tests' own measured time: a
	// test process starts in tens of milliseconds, and in up to a second
	// beside a busy host's other work.
	startSlack = 3 * time.Second
)

// version is part of what a measurement depends on: raise it when how a
// verdict is reached changes, so none reached the old way is taken up again.
const version = 6

// Suite is one test package whose tests are measured.
type Suite struct {
	// Package is the package, relative to Config.Module.
	Package string
	// Tags are the build tags its tests compile under ("" none).
	Tags string
	// Tests are the test files whose tests are candidates; empty is every
	// test file.
	Tests []string
	// Programs are the roster programs its tests spawn, built from the same
	// schema. A suite that spawns programs is only traced: its report says
	// which faults it reaches that the unit tests leave uncaught.
	Programs []string
}

// Config is one measurement.
type Config struct {
	// Module is the Go module's root directory.
	Module string
	Suites []Suite
	// Mutate are the package patterns whose production files hold faults.
	Mutate []string
	// Runs is how many times each test is traced; what it reaches is the
	// union, so a path only a race reaches still counts.
	Runs int
	// Pins are tests kept whatever they catch.
	Pins []string
	// Out is where each package's matrix and report are written.
	Out     string
	Scratch string
	Go      string
	// Root is the repository root.
	Root      string
	MaxLoad   float64
	QuietWait time.Duration
	// Procs is each process's GOMAXPROCS, and Jobs how many run at once.
	Procs, Jobs int
	// Seats hands each process its core seats; nil holds none.
	Seats *proc.Seats
	Clock proc.Clock
	// GoCache is the build cache of the rewritten module, kept out of the
	// host's; empty is the host's own.
	GoCache string
	// Before runs ahead of each package, with none of the measurement's own
	// processes running.
	Before func(context.Context) error
}

type measurer struct {
	cfg     Config
	counter *proc.Counter
	// tests runs the rewritten test binaries, each inside the fence: a fault
	// makes a test do what nobody wrote.
	tests  *proc.Counter
	log    *run.Log
	quiet  *proc.Watch
	goroot string
	// base names what every package's measurement depends on alike.
	base    string
	schema  *gofault.Schema
	overlay string
	// programs is the directory of the rewritten programs, "" for none.
	programs string
	// caught are the faults a kept test of a package already measured
	// catches, by that package; shipped the packages the module's programs
	// are built from; beside the directories of the repository's packages each
	// package's tests are built from.
	caught  map[int]string
	shipped map[string]bool
	beside  map[string][]string
	module  string
	// order is each package's place in a listing that names every package
	// after the ones it imports.
	order map[string]int
}

// candidate is one top-level test.
type candidate struct {
	name, file string
	line       int
	lines      int
	cost       time.Duration
	pinned     string
	// reached and changed are fault indices (id-1) over the whole schema.
	reached, changed redundancy.IndexSet
}

// pack is one test package under measurement.
type pack struct {
	Suite
	importPath, dir string
	bin             string
	tests           []*candidate
	// started is what a process running none of the tests reaches and changes:
	// package variables and TestMain, the same in every test's own run.
	started candidate
	byName  map[string]int
	journal *journal
}

func newMeasurer(cfg Config, exec, fenced proc.Exec, log *run.Log) *measurer {
	m := &measurer{cfg: cfg, log: log, caught: map[int]string{},
		counter: &proc.Counter{Exec: exec, Name: "gomeasure", Procs: cfg.Procs, Seats: cfg.Seats},
		tests:   &proc.Counter{Exec: fenced, Name: "gomeasure", Procs: cfg.Procs, Seats: cfg.Seats}}
	m.quiet = &proc.Watch{Gate: proc.Gate{Run: m.counter.Ask, Log: log, MaxLoad: cfg.MaxLoad, QuietWait: cfg.QuietWait, Clock: cfg.Clock}}
	return m
}

// TraceDir is where the traced processes of a measurement write.
func TraceDir(scratch string) string { return filepath.Join(scratch, "trace") }

// ProgramsDir is where a measurement builds the programs its tests spawn,
// which a test may hard-link into its own place, and so must be let write.
func ProgramsDir(scratch string) string { return filepath.Join(scratch, "programs") }

// used is the CPU spent so far.
func (m *measurer) used() time.Duration { return m.counter.Used() + m.tests.Used() }

// Measure runs the whole measurement, writing each package's outputs as it
// is done and keeping a journal of the one under way, so an interrupted one
// goes on where it stopped.
//
// exec runs the go command; fenced runs the rewritten test binaries, and must
// let them write beneath TraceDir and ProgramsDir and hold every fault to its own run.
func Measure(ctx context.Context, cfg Config, exec, fenced proc.Exec, log *run.Log) ([]*Matrix, error) {
	switch {
	case cfg.Runs < 1:
		return nil, fmt.Errorf("gomeasure: runs must be at least 1, got %d", cfg.Runs)
	case len(cfg.Suites) == 0:
		return nil, errors.New("gomeasure: no package to measure")
	case cfg.Jobs < 1:
		return nil, fmt.Errorf("gomeasure: jobs must be at least 1, got %d", cfg.Jobs)
	}
	m := newMeasurer(cfg, exec, fenced, log)
	if err := m.quiet.Gate.Check(); err != nil {
		return nil, fmt.Errorf("gomeasure: %w", err)
	}
	if err := checkNames(cfg); err != nil {
		return nil, fmt.Errorf("gomeasure: %w", err)
	}
	if err := m.buildSchema(ctx); err != nil {
		return nil, err
	}
	var out []*Matrix
	for _, s := range m.ordered() {
		if cfg.Before != nil {
			if err := cfg.Before(ctx); err != nil {
				return out, fmt.Errorf("gomeasure: %s: %w", s.Package, err)
			}
		}
		x, err := m.pack(ctx, s)
		if err != nil {
			return out, fmt.Errorf("gomeasure: %s: %w", s.Package, err)
		}
		out = append(out, x)
	}
	return out, nil
}

func (m *measurer) gocmd(ctx context.Context, dir string, timeout time.Duration, procs int, args ...string) (proc.Result, error) {
	// The build is one process using the measurement's whole width.
	return m.counter.RunWide(ctx, proc.Cmd{Dir: dir, Path: m.cfg.Go, Args: args, Env: m.buildEnv(), Timeout: timeout}, procs)
}

// buildEnv keeps the rewritten module's compiles out of the host's build
// cache, in one the measurements share, so the next one relinks only.
func (m *measurer) buildEnv() []string {
	env := []string{gofault.EnvMutant + "=", gofault.EnvTrace + "="}
	if m.cfg.GoCache != "" {
		env = append(env, "GOCACHE="+m.cfg.GoCache)
	}
	return env
}

func succeeded(what string, res proc.Result, err error) error {
	if err != nil {
		return err
	}
	if res.Exit != 0 || res.TimedOut {
		return fmt.Errorf("%s failed (exit %d, timed out %t):\n%s", what, res.Exit, res.TimedOut, res.Text())
	}
	return nil
}

func (m *measurer) buildSchema(ctx context.Context) error {
	start := time.Now()
	res, err := m.gocmd(ctx, m.cfg.Module, buildTimeout, 1, "env", "GOROOT", "GOVERSION")
	if err := succeeded("go env GOROOT", res, err); err != nil {
		return fmt.Errorf("gomeasure: %w", err)
	}
	goroot, goversion, _ := strings.Cut(strings.TrimSpace(res.Text()), "\n")
	m.goroot = goroot
	if res, err = m.gocmd(ctx, m.cfg.Module, buildTimeout, 1, "list", "-m"); err != nil || res.Exit != 0 {
		return fmt.Errorf("gomeasure: name the module: %w", succeeded("go list -m", res, err))
	}
	m.module = strings.TrimSpace(res.Text())
	res, err = m.gocmd(ctx, m.cfg.Module, listTimeout, m.width(), gofault.ListArgs(m.cfg.Mutate)...)
	if err := succeeded("go list -export", res, err); err != nil {
		return fmt.Errorf("gomeasure: %w", err)
	}
	pkgs, err := gofault.ParseList(strings.NewReader(res.Text()))
	if err != nil {
		return err
	}
	m.order = map[string]int{}
	for i, p := range pkgs {
		m.order[p.ImportPath] = i
	}
	m.shipped = gofault.Shipped(m.module, pkgs)
	if m.schema, err = gofault.Build(m.module, m.cfg.Module, pkgs); err != nil {
		return err
	}
	if m.overlay, err = m.schema.WriteOverlay(m.goroot, filepath.Join(m.cfg.Scratch, "schema")); err != nil {
		return err
	}
	m.log.Infof("redundancy: schema %s: %d faults, %d more do not type-check, laid out in %s", m.schema.Hash, len(m.schema.Faults), m.schema.Skipped, time.Since(start).Round(time.Millisecond))
	h := sha256.New()
	fmt.Fprintln(h, version, goversion, m.schema.Hash)
	for _, p := range pkgs {
		// The build cache names a compiled package for its content, so for
		// everything built into it: assembly and embedded files too.
		if !p.Standard {
			fmt.Fprintln(h, p.ImportPath, filepath.Base(p.Export))
		}
	}
	if err := m.hashTestDeps(ctx, h, pkgs); err != nil {
		return err
	}
	for _, f := range []string{"go.mod", "go.sum"} {
		if err := hashFile(h, filepath.Join(m.cfg.Module, f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("gomeasure: %w", err)
		}
	}
	m.base = hex.EncodeToString(h.Sum(nil))
	return m.buildPrograms(ctx)
}

// hashTestDeps hashes the packages that only tests are built from, which the
// listing of what faults go into does not hold. A package's own test files
// are an input of its own measurement alone (inputs).
func (m *measurer) hashTestDeps(ctx context.Context, h io.Writer, known []gofault.Package) error {
	args := []string{"list", "-deps", "-test", "-json=ImportPath,Dir,Standard,ForTest,Name,Deps,GoFiles,CgoFiles,SFiles,CFiles,HFiles,EmbedFiles"}
	var tags []string
	for _, s := range m.cfg.Suites {
		if s.Tags != "" && !slices.Contains(tags, s.Tags) {
			tags = append(tags, s.Tags)
		}
	}
	if len(tags) > 0 {
		args = append(args, "-tags", strings.Join(tags, ","))
	}
	res, err := m.gocmd(ctx, m.cfg.Module, listTimeout, 1, append(args, "./...")...)
	if err := succeeded("go list -test", res, err); err != nil {
		return fmt.Errorf("gomeasure: %w", err)
	}
	have := map[string]bool{}
	for _, p := range known {
		have[p.ImportPath] = true
	}
	dirs, deps := map[string]string{}, map[string][]string{}
	m.beside = map[string][]string{}
	dec := json.NewDecoder(strings.NewReader(res.Text()))
	for {
		var p struct {
			ImportPath, Dir, ForTest, Name                        string
			Standard                                              bool
			Deps                                                  []string
			GoFiles, CgoFiles, SFiles, CFiles, HFiles, EmbedFiles []string
		}
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			return fmt.Errorf("gomeasure: read go list -test: %w", err)
		}
		if tested, ok := strings.CutSuffix(p.ImportPath, ".test"); ok {
			deps[tested] = p.Deps
		} else if strings.HasPrefix(p.Dir, cmp.Or(m.cfg.Root, m.cfg.Module)+"/") {
			dirs[plain(p.ImportPath)] = p.Dir
		}
		if p.Standard || p.ForTest != "" || have[p.ImportPath] || strings.HasSuffix(p.ImportPath, ".test") {
			continue
		}
		for _, f := range slices.Concat(p.GoFiles, p.CgoFiles, p.SFiles, p.CFiles, p.HFiles, p.EmbedFiles) {
			if err := hashFile(h, filepath.Join(p.Dir, f)); err != nil {
				return fmt.Errorf("gomeasure: %w", err)
			}
		}
	}
	for tested, uses := range deps {
		for _, d := range uses {
			if dir := dirs[plain(d)]; dir != "" && plain(d) != tested {
				m.beside[tested] = append(m.beside[tested], dir)
			}
		}
	}
	return nil
}

// plain is a listed package's import path without the test it was compiled
// again for.
func plain(listed string) string {
	path, _, _ := strings.Cut(listed, " ")
	return path
}

// ordered are the suites, each after those of the packages it imports: a
// package's own tests are asked first about its faults, and only what they
// leave uncaught is asked of the packages using it. Suites that spawn
// programs come last, their residue read against everything else.
func (m *measurer) ordered() []Suite {
	out := slices.Clone(m.cfg.Suites)
	slices.SortStableFunc(out, func(a, b Suite) int {
		if a, b := len(a.Programs) > 0, len(b.Programs) > 0; a != b {
			if a {
				return 1
			}
			return -1
		}
		return m.order[m.importPath(a)] - m.order[m.importPath(b)]
	})
	return out
}

func (m *measurer) importPath(s Suite) string { return path.Join(m.module, s.Package) }

// width is the cores a build may use: what the test processes would use
// between them, within what one process may.
func (m *measurer) width() int { return min(m.cfg.Procs*m.cfg.Jobs, proc.WideProcs) }

// buildPrograms builds every roster program a suite spawns, from the schema
// where the program is of the measured module.
func (m *measurer) buildPrograms(ctx context.Context) error {
	want := map[string]bool{}
	for _, s := range m.cfg.Suites {
		for _, p := range s.Programs {
			if _, ok := roster.LookupProgram(p); !ok {
				return fmt.Errorf("gomeasure: %s spawns %q, which the roster does not hold", s.Package, p)
			}
			want[p] = true
		}
	}
	if len(want) == 0 {
		return nil
	}
	l := suites.Layout{Repo: m.cfg.Root, Work: ProgramsDir(m.cfg.Scratch)}
	if err := os.MkdirAll(l.ProgramsDir(), 0o755); err != nil {
		return fmt.Errorf("gomeasure: %w", err)
	}
	for _, p := range roster.Programs {
		if !want[p.Name] {
			continue
		}
		var extra []string
		if filepath.Join(m.cfg.Root, p.Module) == m.cfg.Module {
			extra = []string{"-overlay", m.overlay}
		}
		argv, dir, err := suites.ProgramBuild(l, p, extra...)
		if err != nil {
			return err
		}
		res, err := m.gocmd(ctx, dir, buildTimeout, m.width(), argv[1:]...)
		if err := succeeded(strings.Join(argv, " "), res, err); err != nil {
			return fmt.Errorf("gomeasure: %w", err)
		}
	}
	m.programs = l.ProgramsDir()
	return nil
}

// each runs do for 0 to n-1 on the measurement's workers while the host is
// quiet, ending at the first error.
func (m *measurer) each(ctx context.Context, n int, what string, do func(ctx context.Context, i int) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var next, done atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	var mu sync.Mutex
	var errs []error
	fail := func(err error) {
		mu.Lock()
		defer mu.Unlock()
		// Once one worker fails, the others end with its error as their cause.
		if len(errs) == 0 || !errors.Is(err, context.Cause(ctx)) {
			errs = append(errs, err)
		}
		cancel(err)
	}
	for range min(m.cfg.Jobs, n) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				if err := m.quiet.Await(ctx, what); err != nil {
					fail(err)
					return
				}
				if err := do(ctx, i); err != nil {
					fail(err)
					return
				}
				if d := done.Add(1); d%2000 == 0 {
					m.log.Infof("redundancy: %s: %d of %d after %s", what, d, n, time.Since(start).Round(time.Second))
				}
			}
		}()
	}
	wg.Wait()
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	m.log.Infof("redundancy: %s: %d done in %s", what, n, time.Since(start).Round(time.Millisecond))
	return nil
}

func (m *measurer) pack(ctx context.Context, s Suite) (_ *Matrix, err error) {
	start, cpu := time.Now(), m.used()
	p := &pack{Suite: s, importPath: m.importPath(s), dir: filepath.Join(m.cfg.Module, s.Package), byName: map[string]int{}}
	inputs, err := m.inputs(p)
	if err != nil {
		return nil, err
	}
	if x, err := readMatrix(m.cfg.Out, p, inputs); x != nil || err != nil {
		if err == nil {
			m.log.Infof("redundancy: %s: measured already, in %s", s.Package, m.cfg.Out)
			m.note(x)
		}
		return x, err
	}
	tagArgs := []string{}
	if s.Tags != "" {
		tagArgs = []string{"-tags", s.Tags}
	}
	p.bin = filepath.Join(m.cfg.Scratch, strings.ReplaceAll(strings.Trim(s.Package, "./"), "/", "_")+s.Tags+".test")
	defer func() {
		if rm := os.Remove(p.bin); rm != nil && !errors.Is(rm, os.ErrNotExist) {
			err = errors.Join(err, rm)
		}
	}()
	args := append([]string{"test", "-c", "-vet=off", "-ldflags=-w", "-overlay", m.overlay, "-o", p.bin}, tagArgs...)
	res, err := m.gocmd(ctx, m.cfg.Module, buildTimeout, m.width(), append(args, s.Package)...)
	if err := succeeded("the rewritten test build", res, err); err != nil {
		return nil, err
	}
	names, err := suites.GoTopLevelTestsTagged(p.dir, s.Tags)
	if err != nil {
		return nil, err
	}
	if p.tests, err = candidates(p.dir, names); err != nil {
		return nil, err
	}
	rewritten := slices.ContainsFunc(m.schema.Faults, func(f gofault.Fault) bool { return f.Pkg == p.importPath })
	for i, c := range p.tests {
		p.byName[c.name] = i
		if !rewritten && len(s.Programs) == 0 {
			c.pinned = "its package holds no fault: cgo, generated code or none, and nothing says what it catches"
		}
		if len(s.Tests) > 0 && !slices.Contains(s.Tests, c.file) {
			c.pinned = "not among the measured files"
		}
		if slices.Contains(m.cfg.Pins, c.name) {
			c.pinned = "named with -pin"
		}
	}
	m.log.Infof("redundancy: %s: %d tests, built in %s", s.Package, len(p.tests), time.Since(start).Round(time.Millisecond))
	if p.journal, err = openJournal(outDir(m.cfg.Out, p.importPath, p.Tags, len(p.Programs) > 0), journalHead(inputs, m.cfg.Procs)); err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, p.journal.close()) }()
	if p.journal.resumed {
		m.log.Infof("redundancy: %s: going on where a measurement stopped, %d processes in", s.Package, p.journal.held())
	}
	if err := m.traceOnce(ctx, p); err != nil {
		return nil, err
	}
	x := newMatrix(p, m.schema, func(f gofault.Fault) bool {
		by := m.caught[f.ID]
		return m.shipped[f.Pkg] && (by == "" || by == p.importPath)
	})
	x.Inputs = inputs
	if len(s.Programs) > 0 {
		x.residue(p, m.schema, m.caught)
	} else {
		if err := m.kills(ctx, p, x); err != nil {
			return nil, err
		}
		if err := m.choose(ctx, p, x); err != nil {
			return nil, err
		}
		m.note(x)
	}
	x.Wall, x.CPU = time.Since(start), m.used()-cpu+p.journal.cpu
	x.Resumed = p.journal.resumed
	if err := x.write(m.cfg.Out); err != nil {
		return x, err
	}
	return x, p.journal.finish()
}

// traceOnce traces p's tests unless a measurement this one goes on from did:
// what each costs decides which processes are asked for.
func (m *measurer) traceOnce(ctx context.Context, p *pack) error {
	if done, err := p.journal.answerTraces(p); done || err != nil {
		return err
	}
	if err := m.trace(ctx, p); err != nil {
		return err
	}
	return p.journal.recordTraces(p)
}

// note records what a measured package's kept tests were proved to catch. Its
// passes under other tags are asked again: each keeps tests of its own.
func (m *measurer) note(x *Matrix) {
	for _, f := range x.Faults {
		if f.Proof != nil && !f.Proof.Weak && m.caught[f.ID] == "" {
			m.caught[f.ID] = x.Package
		}
	}
}

// inputs names what p's measurement depends on: the module's code, what is
// asked of its tests, every file beneath the package (its tests, and the data
// they read), the data of the packages they use, every file elsewhere the
// roster says they read, and what the packages before it already catch. It is
// empty where the roster says they read what cannot be listed.
func (m *measurer) inputs(p *pack) (string, error) {
	paths, listed := declared(roster.Suites, m.cfg, p.Suite)
	if !listed {
		return "", nil
	}
	h := sha256.New()
	fmt.Fprintln(h, m.base, p.Tags, p.Tests, p.Programs, m.cfg.Pins, m.cfg.Runs, m.caught)
	for _, path := range append([]string{p.dir + "/"}, paths...) {
		if err := hashInput(h, path); err != nil {
			return "", err
		}
	}
	for _, dir := range m.beside[p.importPath] {
		if err := hashData(h, dir); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// hashInput hashes a file, every file beneath a path ending in "/", or the
// names in a directory given without it, as the roster spells the three.
func hashInput(h io.Writer, path string) error {
	if !strings.HasSuffix(path, "/") {
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return hashFile(h, path)
		}
		entries, err := os.ReadDir(path)
		for _, e := range entries {
			fmt.Fprintf(h, "%s %s\n", path, e.Name())
		}
		return err
	}
	return filepath.WalkDir(filepath.Clean(path), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			to, err := os.Readlink(path)
			fmt.Fprintf(h, "%s -> %s\n", path, to)
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		return hashFile(h, path)
	})
}

// hashData hashes what a package's directory holds beside its Go files, which
// a test of a package using it may read: files, and its testdata.
func hashData(h io.Writer, dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		full := filepath.Join(dir, e.Name())
		switch {
		case e.IsDir() && e.Name() == "testdata":
			err = hashInput(h, full+"/")
		case e.Type().IsRegular() && !strings.HasSuffix(e.Name(), ".go"):
			err = hashFile(h, full)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// declared are what the roster says s's tests read beside the code they are
// built from, as hashInput takes them, and whether it can list all of it.
func declared(suites []roster.Suite, cfg Config, s Suite) (paths []string, listed bool) {
	unit := path.Clean(s.Package)
	if s.Tags != "" {
		unit += "[" + s.Tags + "]"
	}
	for _, r := range suites {
		if r.Kind != roster.GoModule || roster.Resolve(cfg.Root, r.Path) != cfg.Module {
			continue
		}
		if r.Reuse == nil || r.Reuse.Never[unit] != "" {
			return nil, false
		}
		for _, p := range append(slices.Clone(r.Reuse.Inputs), r.Reuse.Units[unit]...) {
			full := roster.Resolve(cfg.Root, p)
			if strings.HasSuffix(p, "/") {
				full += "/"
			}
			paths = append(paths, full)
		}
	}
	return paths, true
}

func hashFile(h io.Writer, path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(h, "%s %d\n%s", path, len(b), b)
	return err
}

// testEnv is a measured test process's environment.
func (m *measurer) testEnv(p *pack, extra ...string) []string {
	var env []string
	if len(p.Programs) > 0 {
		env = append(env, testenv.Programs+"="+m.programs)
	}
	return append(env, extra...)
}

func (m *measurer) runTests(ctx context.Context, p *pack, names []string, timeout time.Duration, env ...string) (proc.Result, reading, error) {
	return m.runMatching(ctx, p, gotest.TopPattern(names), timeout, env...)
}

// runFaulted is runTests with the faults active, answered by the journal
// where it holds that run.
func (m *measurer) runFaulted(ctx context.Context, p *pack, ids []int, names []string, timeout time.Duration) (ending, error) {
	env := gofault.EnvMutant + "=" + joinIDs(ids)
	name := processName(testArgs(gotest.TopPattern(names), timeout), env)
	if e, ran, err := p.journal.answer(name); ran || err != nil {
		return e, err
	}
	res, rd, err := m.runTests(ctx, p, names, timeout, env)
	if err != nil {
		return ending{}, err
	}
	e := endingOf(names, res, rd)
	return e, p.journal.record(name, e)
}

// testArgs are a test process's arguments, as go test gives them: an exit in
// mid-test is a panic, not a pass.
func testArgs(pattern string, timeout time.Duration) []string {
	return []string{"-test.run", pattern, "-test.v", "-test.paniconexit0", "-test.parallel=1", "-test.timeout", timeout.String()}
}

func (m *measurer) runMatching(ctx context.Context, p *pack, pattern string, timeout time.Duration, env ...string) (proc.Result, reading, error) {
	res, err := m.tests.Run(ctx, proc.Cmd{Dir: p.dir, Path: p.bin, Timeout: timeout + startSlack, Env: m.testEnv(p, env...), Args: testArgs(pattern, timeout)})
	if err != nil {
		return res, reading{}, err
	}
	return res, readOutput(res.Lines), nil
}

// trace runs each test alone, Runs times, with no fault active. A test it
// learns nothing of is kept, and no fault is asked of it: one that fails with
// no fault active would seem to catch every one.
func (m *measurer) trace(ctx context.Context, p *pack) error {
	n := len(m.schema.Faults)
	if err := m.start(ctx, p); err != nil {
		return err
	}
	return m.each(ctx, len(p.tests), p.Package+": tracing tests", func(ctx context.Context, i int) error {
		c := p.tests[i]
		c.reached, c.changed = redundancy.NewIndexSet(n), redundancy.NewIndexSet(n)
		unmeasured := func(why string) {
			c.pinned, c.reached, c.changed = why, nil, nil
		}
		var costs []time.Duration
		for r := range m.cfg.Runs {
			dir := filepath.Join(TraceDir(m.cfg.Scratch), strconv.Itoa(i)+"-"+strconv.Itoa(r))
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			res, rd, err := m.runTests(ctx, p, []string{c.name}, firstContact, gofault.EnvTrace+"="+dir)
			if err != nil {
				return err
			}
			if o := rd.outcomes[c.name]; res.Exit != 0 || o != passed {
				if o == skipped {
					unmeasured("it skips here, so nothing about it is measured")
				} else {
					unmeasured("it does not pass in the rewritten build with no fault active")
					m.log.Infof("redundancy: %s: %s is kept unmeasured: it failed with no fault active:\n%s", p.Package, c.name, excerpt(res))
				}
				return os.RemoveAll(dir)
			}
			costs = append(costs, rd.elapsed[c.name])
			traced, err := readTraces(dir, n, c)
			if err != nil {
				return err
			}
			if !traced {
				unmeasured("its process holds none of the rewritten code, so nothing about it is measured")
				return os.RemoveAll(dir)
			}
			if err := os.RemoveAll(dir); err != nil {
				return err
			}
		}
		c.cost = redundancy.Median(costs)
		if c.pinned == "" && c.changed.Within(p.started.changed) {
			c.pinned = "no fault changes anything in its run but what starts every process, so nothing says what it catches"
		}
		return nil
	})
}

// start traces the process with no test in it.
func (m *measurer) start(ctx context.Context, p *pack) error {
	n := len(m.schema.Faults)
	p.started = candidate{reached: redundancy.NewIndexSet(n), changed: redundancy.NewIndexSet(n)}
	dir := filepath.Join(TraceDir(m.cfg.Scratch), "start")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	res, _, err := m.runMatching(ctx, p, noTest, firstContact, gofault.EnvTrace+"="+dir)
	if err := succeeded("the test binary with no test to run", res, err); err != nil {
		return err
	}
	if _, err := readTraces(dir, n, &p.started); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// noTest is the pattern that matches no test.
const noTest = "^$"

// readTraces adds what a traced run's processes wrote to c, saying whether
// any did.
func readTraces(dir string, n int, c *candidate) (bool, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.trace"))
	if err != nil {
		return false, err
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return false, err
		}
		if len(b) != 2*(n+1) {
			return false, fmt.Errorf("the trace %s holds %d bytes, not %d", f, len(b), 2*(n+1))
		}
		for id := 1; id <= n; id++ {
			if b[id] != 0 {
				c.reached.Add(id - 1)
			}
			if b[n+1+id] != 0 {
				c.changed.Add(id - 1)
			}
		}
	}
	return len(files) > 0, nil
}

// excerpt is the end of a failed run's output.
func excerpt(res proc.Result) string {
	lines := res.Lines
	if len(lines) > 25 {
		lines = lines[len(lines)-25:]
	}
	return proc.Result{Lines: lines}.Text()
}

// DefaultJobs is how many test processes run at once: half the host's cores
// at two each would fill it, and most of a process's life is not CPU.
func DefaultJobs() int { return max(1, runtime.NumCPU()/2) }

func sortByCost(p *pack, tests []int) {
	// By index where they cost the same, so a measurement that goes on asks
	// for the processes the one it goes on from recorded.
	slices.SortFunc(tests, func(a, b int) int { return cmp.Or(cmp.Compare(p.tests[a].cost, p.tests[b].cost), a-b) })
}
