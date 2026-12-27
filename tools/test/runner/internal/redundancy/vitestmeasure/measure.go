// Package vitestmeasure is the TypeScript adapter of `testrun redundancy`: it
// has vitest serve a package's modules with every fault laid out in them
// (js/schema.mjs), learns which faults each test reaches and which would have
// changed anything there, and runs the tests under the faults the measurement
// (package measure) asks for.
//
// STARTING VITEST AND TRANSFORMING A PACKAGE'S MODULES COSTS FAR MORE THAN A
// TEST, so a few long-lived processes run them all (worker.go), each visit to a
// test file evaluating every module anew with the faults already active and
// clearing what it left outside them (js/room.mjs). What it could not clear
// must decide nothing:
//
//   - a worker still holding something after a visit serves no other;
//   - a failure counts only if the same tests pass with no fault active in the
//     same process right after, and one test's only if it then fails again
//     (adapter.Run); if they do not, the whole is asked of a fresh one;
//   - a fault nothing caught is asked again of a fresh one, against every test
//     that would go (measure.Lasting).
//
// FAULTS ARE LAID OUT IN THE MODULES VITEST SERVES, and nowhere else. A test
// that starts a node of its own is therefore kept unmeasured, and a config
// whose tests run a bundle built from the sources is refused.
package vitestmeasure

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"zettel/logging/clock"
	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/redundancy"
	"zettel/testrun/internal/redundancy/measure"
	"zettel/testrun/internal/redundancy/proc"
	"zettel/testrun/internal/reuse"
	"zettel/testrun/internal/run"
	"zettel/testrun/roster"
)

// version is part of what a measurement depends on: raise it when how a
// verdict is reached changes, so none reached the old way is taken up again.
const version = 4

// firstContact bounds a visit nothing has measured yet: the first of a worker
// transforms a package's modules, which no measurement has timed on a loaded
// host.
const firstContact = 5 * time.Minute

// Config is one vitest measurement.
type Config struct {
	// Root is the repository root, and Package the npm package's directory.
	Root, Package string
	// Configs are its vitest configs whose tests are measured together,
	// relative to Package: a test of one goes where another's catches its faults.
	Configs []string
	// Mutate are the globs of the sources that hold faults, relative to Package.
	Mutate []string
	// Runs is how many times each test is traced; what it reaches is the union.
	Runs int
	// Pins are tests kept whatever they catch.
	Pins []string
	// Out is where the matrix and the report are written.
	Out string
	// Seats hands each worker its core seats while it serves; nil holds none.
	Seats   *proc.Seats
	Scratch string
	// Worker is js/worker.mjs.
	Worker    string
	MaxLoad   float64
	QuietWait time.Duration
	Clock     clock.Clock
	// Jobs is how many workers run at once, and Procs the GOMAXPROCS of what
	// they start.
	Procs, Jobs int
	// Tests lists a config's test files, relative to Package.
	Tests func(config string) ([]string, error)
	// Only are globs of the test files measured, none for every one. No other
	// is run, so a fault only another catches counts as caught by none.
	Only []string
	// Suites is the roster, which says what the tests read and run.
	Suites []roster.Suite
}

// DefaultConfigFile is a package's own vitest config.
const DefaultConfigFile = "vitest.config.ts"

// WorkersDir is where the workers write.
func WorkersDir(scratch string) string { return filepath.Join(scratch, "workers") }

type measurer struct {
	*measure.Measurer
	cfg  Config
	crew *crew
	// files are the test files, relative to the package, and sources the
	// modules that hold faults, in the order they are numbered.
	files, sources []string
	layout         layout
	// configs are the config each test file is run with, and environments what
	// it asks to run in, "" for the config's own, which own holds.
	configs, environments, own map[string]string
	// whole is what a run of each test file with no fault active showed.
	whole map[string]measure.Traced
	// told are the test files said to end their workers (noteHeld).
	told sync.Map
}

// Measure runs the measurement and writes its outputs, keeping a journal, so
// an interrupted one goes on where it stopped.
//
// exec reads the host's load; fenced runs the workers, and must let them write
// beneath WorkersDir and hold every fault to its own run. refresh is run now
// and then, while none of them lives.
func Measure(ctx context.Context, cfg Config, exec, fenced proc.Exec, refresh func(context.Context) error, log *run.Log) (_ *measure.Matrix, err error) {
	// One config has one spelling, which is held to the roster's.
	cfg.Configs = slices.Clone(cfg.Configs)
	for i, config := range cfg.Configs {
		cfg.Configs[i] = filepath.Clean(config)
	}
	host, tests := &proc.Counter{Exec: exec, Name: "vitestmeasure", Procs: 1}, &proc.Counter{Exec: fenced, Name: "vitestmeasure", Procs: cfg.Procs}
	shared := &crewWide{}
	m := &measurer{cfg: cfg, own: map[string]string{}, whole: map[string]measure.Traced{}, Measurer: &measure.Measurer{Log: log, Jobs: cfg.Jobs, Procs: cfg.Procs, Runs: cfg.Runs, Out: cfg.Out,
		Used:  func() time.Duration { return host.Used() + tests.Used() + time.Duration(shared.open.Load()) },
		Quiet: &proc.Watch{Gate: proc.Gate{Run: host.Run, Log: log, MaxLoad: cfg.MaxLoad, QuietWait: cfg.QuietWait, Clock: cfg.Clock}}}}
	switch {
	case cfg.Runs < 1:
		return nil, fmt.Errorf("vitestmeasure: runs must be at least 1, got %d", cfg.Runs)
	case cfg.Jobs < 1:
		return nil, fmt.Errorf("vitestmeasure: jobs must be at least 1, got %d", cfg.Jobs)
	}
	if err := m.Quiet.Gate.Check(); err != nil {
		return nil, fmt.Errorf("vitestmeasure: %w", err)
	}
	if err := measurable(cfg); err != nil {
		return nil, err
	}
	if m.sources, err = sources(cfg); err != nil {
		return nil, err
	}
	// Before its first node, which lists the test files.
	if err := m.Quiet.Await(ctx, "the test files are listed"); err != nil {
		return nil, fmt.Errorf("vitestmeasure: %w", err)
	}
	if m.files, m.configs, err = TestFiles(cfg); err != nil {
		return nil, err
	}
	if m.environments, err = environments(cfg, m.files); err != nil {
		return nil, err
	}
	m.crew = newCrew(cfg.Jobs, func(job context.Context, n int, at place) (*worker, error) {
		p := plan{Package: cfg.Package, Config: at.config, Environment: at.environment, Layout: m.layoutFile()}
		for _, s := range m.sources {
			p.Files = append(p.Files, filepath.Join(cfg.Package, s))
		}
		seats, err := cfg.Seats.Holder(nodeProgram, cfg.Procs)
		if err != nil {
			return nil, fmt.Errorf("vitestmeasure: %w", err)
		}
		return hire(job, ctx, tests.Run, shared, seats, cfg.Worker, workerDir(cfg.Scratch, n), p, []string{redundancy.EnvBackground + "=" + os.Getenv(redundancy.EnvBackground)})
	}, func() error { return refresh(ctx) })
	defer func() { err = errors.Join(err, m.crew.dismiss()) }()
	if err := m.lay(ctx); err != nil {
		return nil, err
	}
	p := &measure.Pack{Name: m.name(), Tags: tag(cfg.Configs)}
	if p.Inputs, err = m.inputs(); err != nil {
		return nil, err
	}
	return m.Measurer.Measure(ctx, p, adapter{m})
}

// name is the measured package's, as its faults carry it.
func (m *measurer) name() string {
	rel, err := filepath.Rel(m.cfg.Root, m.cfg.Package)
	if err != nil {
		panic(fmt.Sprintf("vitestmeasure: the package %s is not named from its own root %s: %v", m.cfg.Package, m.cfg.Root, err))
	}
	return filepath.ToSlash(rel)
}

// tag names what is measured beside the package's own config: "integration" for
// vitest.integration.config.ts, "" for vitest.config.ts, and "unit+integration"
// for the two together.
func tag(configs []string) string {
	var out []string
	for _, config := range configs {
		base := strings.TrimPrefix(path.Base(filepath.ToSlash(config)), "vitest.")
		out = append(out, strings.TrimSuffix(base[:max(0, strings.LastIndex(base, "config."))], "."))
	}
	if len(out) == 1 {
		return out[0]
	}
	for i := range out {
		out[i] = cmp.Or(out[i], "unit")
	}
	return strings.Join(out, "+")
}

func (m *measurer) layoutFile() string {
	return filepath.Join(WorkersDir(m.cfg.Scratch), "layout.json")
}

// sources are the package's files the -mutate globs name.
func sources(cfg Config) ([]string, error) {
	match, err := newMatcher("-mutate", cfg.Mutate)
	if err != nil {
		return nil, err
	}
	var out []string
	err = filepath.WalkDir(cfg.Package, func(at string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "node_modules" || d.Name() == "dist") {
			return fs.SkipDir
		}
		rel, err := filepath.Rel(cfg.Package, at)
		if err == nil && d.Type().IsRegular() && match.match(filepath.ToSlash(rel)) && !strings.HasSuffix(at, ".d.ts") {
			out = append(out, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("vitestmeasure: %w", err)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("vitestmeasure: %s holds no source the -mutate globs %q name", cfg.Package, cfg.Mutate)
	}
	if g := match.idle(out); g != "" {
		return nil, fmt.Errorf("vitestmeasure: the -mutate glob %q names no source of %s, so a test would be judged without it", g, cfg.Package)
	}
	slices.Sort(out)
	for _, s := range out {
		if !strings.HasSuffix(s, ".ts") && !strings.HasSuffix(s, ".tsx") {
			return nil, fmt.Errorf("vitestmeasure: the -mutate globs name %s, and faults are laid out in .ts and .tsx sources alone", s)
		}
	}
	return out, nil
}

// TestFiles are the test files a measurement of cfg runs, with the config of
// each. A test goes by its file, so no file may have two.
func TestFiles(cfg Config) (files []string, configs map[string]string, err error) {
	keep := func(string) bool { return true }
	var only *matcher
	if len(cfg.Only) > 0 {
		if only, err = newMatcher("-tests", cfg.Only); err != nil {
			return nil, nil, err
		}
		keep = only.match
	}
	configs = map[string]string{}
	for _, config := range cfg.Configs {
		all, err := cfg.Tests(config)
		if err != nil {
			return nil, nil, err
		}
		of := 0
		for _, f := range all {
			if !keep(f) {
				continue
			}
			if other, ok := configs[f]; ok {
				return nil, nil, fmt.Errorf("vitestmeasure: %s is run with %s and with %s, and a test goes by its file alone", f, other, config)
			}
			configs[f], files, of = config, append(files, f), of+1
		}
		if of == 0 {
			return nil, nil, fmt.Errorf("vitestmeasure: %s runs no test file the measurement is of", config)
		}
	}
	if len(files) == 0 {
		return nil, nil, errors.New("vitestmeasure: no vitest config is named")
	}
	if only != nil {
		if g := only.idle(files); g != "" {
			return nil, nil, fmt.Errorf("vitestmeasure: the -tests glob %q names no test file of %s", g, strings.Join(cfg.Configs, " or "))
		}
	}
	return files, configs, nil
}

// suitesOf are the roster's suites that run one of the package's configs.
func suitesOf(cfg Config, config string) []roster.Suite {
	var out []roster.Suite
	for _, s := range cfg.Suites {
		own := cmp.Or(s.VitestConfig, DefaultConfigFile)
		if s.Kind == roster.Vitest && roster.Resolve(cfg.Root, s.Path) == cfg.Package && (config == own || config == s.IntegrationConfig) {
			out = append(out, s)
		}
	}
	return out
}

// measurable refuses a config no suite runs, of which nothing says what its
// tests read or run, and one whose tests judge what no fault is laid out in,
// so a test would seem to catch less than it does: the text of the sources, as
// a rule suite's do, or a bundle built from them.
func measurable(cfg Config) error {
	for _, config := range cfg.Configs {
		suites := suitesOf(cfg, config)
		if len(suites) == 0 {
			return fmt.Errorf("vitestmeasure: no suite of the roster runs %s of %s", config, cfg.Package)
		}
		for _, s := range suites {
			if s.Rules {
				return fmt.Errorf("vitestmeasure: the tests of %s hold the sources' text to rules, where no fault is laid out", config)
			}
			if config == s.IntegrationConfig && len(s.IntegrationEntries) > 0 {
				return fmt.Errorf("vitestmeasure: the tests of %s run a bundle built from %s, where no fault is laid out", config, strings.Join(s.IntegrationEntries, " and "))
			}
		}
	}
	return nil
}

// A test file names its environment, and options for it, as vitest reads them.
var (
	environmentLine = regexp.MustCompile(`@(?:vitest|jest)-environment\s+([\w-]+)\b`)
	optionsLine     = regexp.MustCompile(`@(?:vitest|jest)-environment-options\s`)
)

// environments are what each test file names, "" where it names none. A worker
// is in one environment for good, so a file with options of its own has none
// to run in.
func environments(cfg Config, files []string) (map[string]string, error) {
	out := map[string]string{}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(cfg.Package, f))
		if err != nil {
			return nil, fmt.Errorf("vitestmeasure: %w", err)
		}
		if optionsLine.Match(b) {
			return nil, fmt.Errorf("vitestmeasure: %s gives its environment options of its own, which no worker is started with", f)
		}
		if found := environmentLine.FindSubmatch(b); found != nil {
			out[f] = string(found[1])
		}
	}
	return out, nil
}

// place is what a worker is started for and in for good: a config, and an
// environment, "" for the config's own.
type place struct{ config, environment string }

// place is where a test file runs.
func (m *measurer) place(file string) place {
	config := m.configs[file]
	return place{config, cmp.Or(m.environments[file], m.own[config])}
}

// meet starts a config's first worker, which says what its own environment is.
// It lays the faults out, or finds them laid out as it would have: a config
// that has a source stripped otherwise would number them otherwise.
func (m *measurer) meet(ctx context.Context, config string) error {
	file := m.files[slices.IndexFunc(m.files, func(f string) bool { return m.configs[f] == config })]
	w, err := m.crew.take(ctx, place{config: config}, false)
	if err != nil {
		return err
	}
	defer m.crew.free(w)
	if ok, err := m.load(ctx, w, file); err != nil || !ok {
		return errors.Join(err, w.lostLoading(file))
	}
	if w.at.environment == "" {
		return fmt.Errorf("vitestmeasure: a worker of %s names no environment", config)
	}
	m.own[config] = w.at.environment
	return nil
}

// lay has the first workers lay the faults out, and reads them.
func (m *measurer) lay(ctx context.Context) error {
	start := time.Now()
	for _, config := range m.cfg.Configs {
		if err := m.meet(ctx, config); err != nil {
			return err
		}
	}
	b, err := os.ReadFile(m.layoutFile())
	if err != nil {
		return fmt.Errorf("vitestmeasure: read the faults: %w", err)
	}
	if err := json.Unmarshal(b, &m.layout); err != nil {
		return fmt.Errorf("vitestmeasure: read the faults: %w", err)
	}
	for i, f := range m.layout.Faults {
		if f.ID != i+1 {
			return fmt.Errorf("vitestmeasure: fault %d of the layout is numbered %d", i+1, f.ID)
		}
		m.Faults = append(m.Faults, redundancy.Fault{ID: f.ID, Pkg: m.name(), File: f.File, Line: f.Line, Col: f.Col, Func: f.Func, Op: f.Op, Kind: f.Kind, Start: f.Start, End: f.End})
	}
	m.Log.Infof("redundancy: schema %.12s: %d faults in %d sources, for the %d test files of %s, laid out in %s", m.layout.Hash, len(m.Faults), len(m.sources), len(m.files), strings.Join(m.cfg.Configs, " and "), time.Since(start).Round(time.Millisecond))
	return nil
}

// load has w evaluate a test file's modules once with no fault active and run
// none of its tests: the first time a worker does, it transforms them, which
// no test's bound allows for. It answers false where that ended the worker.
func (m *measurer) load(ctx context.Context, w *worker, file string) (bool, error) {
	if w.loaded[file] {
		return true, nil
	}
	v, err := w.visit(ctx, request{File: filepath.Join(m.cfg.Package, file), Tests: []string{}, Faults: []int{}, Bound: firstContact.Milliseconds()}, firstContact)
	if err != nil || v.Lost {
		return false, err
	}
	w.loaded[file] = true
	return true, nil
}

// lostLoading is why a worker that ran no test before was lost loading a file,
// nil where it was not.
func (w *worker) lostLoading(file string) error {
	if w.alive() {
		return nil
	}
	return fmt.Errorf("vitestmeasure: a worker loading %s with no fault active was lost:\n%s", file, w.res.Tail())
}

// inputs names what the measurement depends on: the sources as the faults were
// laid out in them, everything the test files import, and what the roster says
// they read. It is empty where the roster says that cannot be listed.
func (m *measurer) inputs() (string, error) {
	set, graph := confine.NewInputSet(), reuse.NewImportGraph(m.cfg.Root)
	var roots []string
	for _, c := range m.cfg.Configs {
		config := path.Join(m.name(), filepath.ToSlash(c))
		setup, err := graph.SetupFiles(config)
		if err != nil {
			return "", fmt.Errorf("vitestmeasure: %w", err)
		}
		roots = append(append(roots, setup...), config)
	}
	for _, f := range m.files {
		roots = append(roots, path.Join(m.name(), f))
	}
	files, err := graph.Closure(roots)
	if err != nil {
		return "", fmt.Errorf("vitestmeasure: %w", err)
	}
	trees, err := graph.ReadTrees(files)
	if err != nil {
		return "", fmt.Errorf("vitestmeasure: %w", err)
	}
	var generated []string
	for _, config := range m.cfg.Configs {
		for _, s := range suitesOf(m.cfg, config) {
			if s.Reuse == nil {
				return "", nil
			}
			reads := slices.Clone(s.Reuse.Inputs)
			for _, f := range m.files {
				switch {
				case m.configs[f] != config:
				case s.Reuse.Never[f] != "":
					return "", nil
				default:
					reads = append(reads, s.Reuse.Units[f]...)
				}
			}
			for _, p := range reads {
				if strings.HasSuffix(p, "/") {
					trees = append(trees, p)
				} else {
					files = append(files, p)
				}
			}
			generated = append(generated, s.Reuse.Generated...)
		}
	}
	files = append(files, path.Join(m.name(), "package-lock.json"))
	for _, f := range files {
		add := set.AddFile
		// The roster names a directory without a "/" for its listing.
		if info, err := os.Stat(filepath.Join(m.cfg.Root, f)); err != nil {
			return "", fmt.Errorf("vitestmeasure: %w", err)
		} else if info.IsDir() {
			add = set.AddDir
		}
		if err := add(f); err != nil {
			return "", fmt.Errorf("vitestmeasure: %w", err)
		}
	}
	for _, d := range trees {
		if err := set.AddTree(d); err != nil {
			return "", fmt.Errorf("vitestmeasure: %w", err)
		}
	}
	for _, d := range generated {
		if err := set.AddGenerated(d); err != nil {
			return "", fmt.Errorf("vitestmeasure: %w", err)
		}
	}
	key, err := reuse.ComputeKey(m.cfg.Root, set, reuse.Facts{Suite: fmt.Sprintf("redundancy %d of %s %q, faults %s, runs %d, pins %q, tests %q", version, m.name(), m.cfg.Configs, m.layout.Hash, m.cfg.Runs, m.cfg.Pins, m.files)})
	if err != nil {
		return "", fmt.Errorf("vitestmeasure: %w", err)
	}
	return key.Digest, nil
}

// adapter runs the package's tests for the measurement. A test goes by its
// file and its full name, "<file> > <describe> > <test>".
type adapter struct{ m *measurer }

const sep = " > "

var _ interface {
	measure.Lasting
	measure.Together
} = adapter{}

// Test is the test itself: vitest has nothing within one.
func (adapter) Test(leaf string) string { return leaf }

func (adapter) Process(ids []int, tests []string, timeout time.Duration) string {
	return measure.ProcessName(append(slices.Clone(tests), timeout.String()), measure.JoinIDs(ids))
}

// Lay runs every test file whole with no fault active, for its tests and for
// what they reach together: in a file where no fault changes anything, none of
// its tests needs a trace of its own.
func (a adapter) Lay(ctx context.Context) ([]*measure.Candidate, error) {
	m := a.m
	found := make([][]*measure.Candidate, len(m.files))
	traces := make([]measure.Traced, len(m.files))
	err := m.Each(ctx, len(m.files), m.name()+": running each test file whole", func(ctx context.Context, i int) error {
		file := m.files[i]
		v, err := a.clean(ctx, file, nil, false)
		if err != nil {
			return err
		}
		if v.Lost {
			return fmt.Errorf("vitestmeasure: %s does not run to its end with no fault active (stalled %t, last at %q)", file, v.Stalled, v.Last)
		}
		if len(v.Tests) == 0 {
			return fmt.Errorf("vitestmeasure: %s holds no test: %s", file, v.errors())
		}
		if traces[i], err = a.traced(v); err != nil {
			return err
		}
		src, err := os.ReadFile(filepath.Join(m.cfg.Package, file))
		if err != nil {
			return fmt.Errorf("vitestmeasure: %w", err)
		}
		found[i] = candidates(file, string(src), v.answer)
		return nil
	})
	if err != nil {
		return nil, err
	}
	pinned := map[string]bool{}
	for _, p := range m.cfg.Pins {
		pinned[p] = false
	}
	all := slices.Concat(found...)
	for _, c := range all {
		if _, ok := pinned[c.Name]; ok {
			pinned[c.Name], c.Pinned = true, "named with -pin"
		}
	}
	for _, p := range slices.Sorted(maps.Keys(pinned)) {
		if !pinned[p] {
			return nil, fmt.Errorf("vitestmeasure: no test is named %q, pinned with -pin", p)
		}
	}
	for i, file := range m.files {
		m.whole[file] = traces[i]
	}
	return all, nil
}

// candidates are a test file's tests. Those of one name are one candidate: a
// run cannot tell them apart.
func candidates(file, src string, a answer) []*measure.Candidate {
	lines := strings.Split(src, "\n")
	at := map[int]int{}
	for _, t := range a.Tests {
		at[t.Line]++
	}
	var out []*measure.Candidate
	by := map[string]*measure.Candidate{}
	for _, t := range a.Tests {
		// A table's rows share its lines.
		n := max(1, span(lines, t.Line)/at[t.Line])
		name := file + sep + t.Name
		if c := by[name]; c != nil {
			c.Lines += n
			continue
		}
		by[name] = &measure.Candidate{Name: name, File: file, Line: t.Line, Lines: n}
		out = append(out, by[name])
	}
	return out
}

// span is how many lines the call that starts on line from takes: up to the
// first after it that closes one at its own indent.
func span(lines []string, from int) int {
	if from < 1 || from > len(lines) {
		return 1
	}
	first := lines[from-1]
	indent := first[:len(first)-len(strings.TrimLeft(first, " \t"))]
	if strings.HasSuffix(strings.TrimRight(first, " \t\r"), ");") {
		return 1
	}
	for i := from; i < len(lines); i++ {
		if rest, ok := strings.CutPrefix(lines[i], indent); ok && rest != "" && strings.Contains("})]", rest[:1]) && strings.HasSuffix(strings.TrimRight(rest, " \t\r"), ");") {
			return i - from + 2
		}
	}
	return 1
}

// clean runs a file's tests with no fault active, recording what they reach.
func (a adapter) clean(ctx context.Context, file string, tests []string, fresh bool) (visited, error) {
	m := a.m
	s, err := m.crew.seat(ctx, m.place(file), fresh)
	if err != nil {
		return visited{}, err
	}
	defer s.leave()
	if tests != nil {
		// What transforming the modules takes is no test's cost.
		if err := m.ready(ctx, s, file); err != nil {
			return visited{}, err
		}
	}
	return s.w.visit(ctx, request{File: filepath.Join(m.cfg.Package, file), Tests: tests, Faults: []int{}, Trace: true, Bound: firstContact.Milliseconds()}, firstContact)
}

// traced is what a visit with no fault active showed. Its cost is the whole
// visit's, loading the modules included: that is what a run under a fault
// costs, and is held to. A test may wait more than it works.
func (a adapter) traced(v visited) (t measure.Traced, err error) {
	n := len(a.m.Faults)
	t.Cost = max(millis(v.CPU), millis(v.Wall))
	for _, s := range []struct {
		from *bits
		to   *redundancy.IndexSet
	}{{v.Reached, &t.Reached}, {v.Changed, &t.Changed}, {v.Loaded, &t.Started}} {
		if *s.to, err = s.from.set(n); err != nil {
			return t, err
		}
	}
	return t, nil
}

// Trace runs one test with no fault active, in a visit of its own. One that
// does not pass there is asked again of a fresh worker, where nothing an
// earlier visit left can be why.
func (a adapter) Trace(ctx context.Context, test string) (measure.Traced, error) {
	m, n := a.m, len(a.m.Faults)
	if test == "" {
		// What is changed before a test begins differs from file to file, and
		// each trace says its own.
		return measure.Traced{Reached: redundancy.NewIndexSet(n), Changed: redundancy.NewIndexSet(n)}, nil
	}
	file, name, _ := strings.Cut(test, sep)
	if whole := m.whole[file]; whole.Changed.Within(whole.Started) {
		return whole, nil
	}
	for _, fresh := range []bool{false, true} {
		v, err := a.clean(ctx, file, []string{name}, fresh)
		if err != nil {
			return measure.Traced{}, err
		}
		s := seen{}
		s.add(file, []string{test}, nil, v)
		switch {
		case len(s.e.Skipped) > 0:
			return measure.Traced{Unmeasured: "it skips here, so nothing about it is measured"}, nil
		case s.passed() && v.Node:
			return measure.Traced{Unmeasured: "it starts a node of its own, where no fault is laid out"}, nil
		case s.passed():
			return a.traced(v)
		case fresh:
			m.Log.Infof("redundancy: %s: %s is kept unmeasured: it failed with no fault active: %s", m.name(), test, v.errors())
		}
	}
	return measure.Traced{Unmeasured: "it does not pass alone with no fault active"}, nil
}

// Together adds to each test of a file what only a run of the whole file
// changed: one test does it once another made ready for it, and nothing says
// which.
func (a adapter) Together(tests []*measure.Candidate) {
	by := map[string][]*measure.Candidate{}
	for _, c := range tests {
		if c.Changed != nil {
			by[c.File] = append(by[c.File], c)
		}
	}
	for file, of := range by {
		whole, own := a.m.whole[file], redundancy.NewIndexSet(len(a.m.Faults))
		own.Union(whole.Started)
		for _, c := range of {
			own.Union(c.Changed)
		}
		for i := range a.m.Faults {
			if !whole.Changed.Has(i) || own.Has(i) {
				continue
			}
			for _, c := range of {
				c.Changed.Add(i)
				c.Reached.Add(i)
			}
		}
	}
}

// Run runs the tests under the faults, those of each place in a worker of it,
// ending at the first whose tests are not all known of.
func (a adapter) Run(ctx context.Context, ids []int, tests []string, timeout time.Duration) (measure.Ending, error) {
	return a.each(ctx, tests, func(at place, tests []string) (measure.Ending, error) {
		return a.settled(ctx, at, ids, tests, timeout)
	})
}

// RunFresh is Run in a worker that ran no test before, whose word is final.
func (a adapter) RunFresh(ctx context.Context, ids []int, tests []string, timeout time.Duration) (measure.Ending, error) {
	return a.each(ctx, tests, func(at place, tests []string) (measure.Ending, error) {
		s, err := a.m.crew.seat(ctx, at, true)
		if err != nil {
			return measure.Ending{}, err
		}
		defer s.leave()
		return a.run(ctx, s, ids, tests, timeout)
	})
}

// each runs the tests of one place after another, and puts their endings
// together.
func (a adapter) each(ctx context.Context, tests []string, run func(at place, tests []string) (measure.Ending, error)) (measure.Ending, error) {
	var order []place
	by := map[place][]string{}
	for _, t := range tests {
		file, _, _ := strings.Cut(t, sep)
		at := a.m.place(file)
		if by[at] == nil {
			order = append(order, at)
		}
		by[at] = append(by[at], t)
	}
	all := measure.Ending{Failed: map[string][]string{}}
	for i, at := range order {
		e, err := run(at, by[at])
		if err != nil {
			return measure.Ending{}, err
		}
		maps.Copy(e.Failed, all.Failed)
		e.Skipped, e.CPU, e.Refused = append(all.Skipped, e.Skipped...), e.CPU+all.CPU, e.Refused || all.Refused
		if all = e; e.Exit != 0 || e.Stalled || len(e.Left) > 0 {
			for _, later := range order[i+1:] {
				all.Left = append(all.Left, by[later]...)
			}
			break
		}
	}
	return all, nil
}

// settled runs tests of one place under the faults. A failure stands only
// if the same tests pass with no fault active right after, in the same worker:
// what an earlier visit left there may have failed them. A test on its own then
// has to fail once more, since what an earlier visit left may also be spent by
// the first to meet it. Where that does not hold, or the worker is gone, a
// fresh one is asked, whose word is final.
func (a adapter) settled(ctx context.Context, at place, ids []int, tests []string, timeout time.Duration) (measure.Ending, error) {
	var cost time.Duration
	for _, fresh := range []bool{false, true} {
		s, err := a.m.crew.seat(ctx, at, fresh)
		if err != nil {
			return measure.Ending{}, err
		}
		e, sure, err := a.judged(ctx, s, ids, tests, timeout)
		s.leave()
		cost += e.CPU
		if err != nil || sure {
			e.CPU = cost
			return e, err
		}
	}
	panic("vitestmeasure: a fresh worker's word was not final")
}

// judged is one round of settled, with what it cost, and whether its word
// stands.
func (a adapter) judged(ctx context.Context, s *seat, ids []int, tests []string, timeout time.Duration) (e measure.Ending, sure bool, err error) {
	var cost time.Duration
	defer func() { e.CPU = cost }()
	try := func(ids []int) (measure.Ending, error) {
		e, err := a.run(ctx, s, ids, tests, timeout)
		cost += e.CPU
		return e, err
	}
	e, err = try(ids)
	switch {
	case err != nil || unharmed(e) || s.fresh():
		return e, true, err
	case !s.w.serves():
		return e, false, nil
	}
	control, err := try(nil)
	switch {
	case err != nil:
		return e, false, err
	case !unharmed(control):
		// What fails these would be the next one's to answer for too.
		s.w.held = "what fails tests with no fault active"
		return e, false, nil
	case len(tests) > 1:
		return e, true, nil
	case !s.w.serves():
		return e, false, nil
	}
	again, err := try(ids)
	return again, !unharmed(again), err
}

// serves says it can be asked for another visit: it has the room, and the time for
// the longest one, and holds nothing of an earlier one that is known.
func (w *worker) serves() bool {
	return w.alive() && w.held == "" && !w.full && time.Since(w.since)+w.crew.tail() < w.life
}

// ready has the seat's worker loaded with a file's modules, in another where
// what an earlier visit left ends the one it has.
func (m *measurer) ready(ctx context.Context, s *seat, file string) error {
	for {
		ok, err := m.load(ctx, s.w, file)
		if ok {
			return nil
		}
		if err != nil || !s.w.marked {
			return errors.Join(err, s.w.lostLoading(file))
		}
		if err := s.change(ctx, true); err != nil {
			return err
		}
	}
}

// unharmed says every test asked for passed or skipped.
func unharmed(e measure.Ending) bool {
	return len(e.Failed) == 0 && len(e.Left) == 0 && e.Exit == 0 && !e.Stalled
}

// run visits the tests' files in turn, for no longer than timeout together
// beside what a process may take to start. One that ends unable to serve gives
// way to another.
func (a adapter) run(ctx context.Context, at *seat, ids []int, tests []string, timeout time.Duration) (measure.Ending, error) {
	var files []string
	by := map[string][]string{}
	for _, t := range tests {
		file, _, _ := strings.Cut(t, sep)
		if by[file] == nil {
			files = append(files, file)
		}
		by[file] = append(by[file], t)
	}
	s := seen{faulted: len(ids) > 0}
	left := timeout
	at.w.crew.lasts(timeout + measure.StartSlack)
	for i, f := range files {
		var later []string
		for _, l := range files[i+1:] {
			later = append(later, by[l]...)
		}
		if left <= 0 {
			// Those before it took the whole, so nothing is known of the rest.
			s.e.Left = slices.Concat(s.e.Left, by[f], later)
			break
		}
		// Where only a fresh worker will do, each file has one: the file before
		// it leaves as much as an earlier visit.
		if !at.w.serves() || at.asked && at.w.marked {
			if err := at.change(ctx, at.asked); err != nil {
				return s.e, err
			}
		}
		if err := a.m.ready(ctx, at, f); err != nil {
			return s.e, err
		}
		names := make([]string, len(by[f]))
		for k, t := range by[f] {
			names[k] = strings.TrimPrefix(t, f+sep)
		}
		// Three tests may hang before the whole does.
		began := time.Now()
		v, err := at.w.visit(ctx, request{File: filepath.Join(a.m.cfg.Package, f), Tests: names, Faults: append([]int{}, ids...), Bound: (timeout / 3).Milliseconds()}, left+measure.StartSlack)
		if err != nil {
			return s.e, err
		}
		left -= time.Since(began)
		a.m.noteHeld(f, at.w)
		if s.add(f, by[f], later, v) {
			break
		}
	}
	if s.e.Failed == nil {
		s.e.Failed = map[string][]string{}
	}
	return s.e, nil
}

// noteHeld says once of a file that a visit to it ends its worker, which costs
// starting another each time.
func (m *measurer) noteHeld(file string, w *worker) {
	if w.held == "" {
		return
	}
	if _, told := m.told.LoadOrStore(file, true); !told {
		m.Log.Infof("redundancy: %s: a run of %s leaves something no visit can clear, so it ends its worker: %s", m.name(), file, w.held)
	}
}

// errors is what a visit's failures say, or what its worker printed as it was lost.
func (v visited) errors() string {
	if v.Lost {
		return "its worker was lost:\n" + v.Output
	}
	var out []string
	for _, e := range v.Errors {
		out = append(out, e.Message)
	}
	for _, t := range v.Tests {
		if t.Error != "" {
			out = append(out, t.Name+": "+t.Error)
		}
	}
	if len(out) == 0 {
		return "it says nothing of why"
	}
	return strings.Join(out[:min(5, len(out))], "\n")
}

// DefaultJobs is how many workers run at once: each keeps about one core busy
// and starts a few hundred megabytes in.
func DefaultJobs() int { return max(1, runtime.NumCPU()/4) }
