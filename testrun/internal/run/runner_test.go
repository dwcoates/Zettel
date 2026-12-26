package run

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"zettel/testrun/internal/cores"
	"zettel/testrun/internal/unitout"
	"zettel/testrun/runline"
	"zettel/testrun/testenv"

	"zettel/logging/clock/census"
	"zettel/logging/clock/clocktest"
	"zettel/testrun/internal/sched"
	"zettel/testrun/internal/seats"
	"zettel/testrun/internal/testtimes"
)

// script is what a fake unit does: print, then exit.
type script struct {
	output   string
	exit     int
	usage    Usage
	startErr error
	waitErr  error
	// hold, when set, blocks the unit until it is closed.
	hold chan struct{}
}

type fakeExec struct {
	mu      sync.Mutex
	scripts map[string]script
	started []string
	running int
	peak    int
	// width and peakWidth count the slots the running units hold.
	width     int
	peakWidth int
	widths    map[string]int
	killed    []string
	onStart   func(id string)
	// envs is each started unit's own environment.
	envs map[string][]string
}

type fakeProc struct {
	e    *fakeExec
	id   string
	s    script
	out  *bytes.Buffer
	kill chan struct{}
	once sync.Once
}

func (e *fakeExec) Start(spec Spec, out *bytes.Buffer) (Process, error) {
	s := e.scripts[spec.ID]
	if s.startErr != nil {
		return nil, s.startErr
	}
	e.mu.Lock()
	e.started = append(e.started, spec.ID)
	e.running++
	if e.running > e.peak {
		e.peak = e.running
	}
	if e.widths == nil {
		e.widths = map[string]int{}
	}
	e.widths[spec.ID] = spec.Width()
	if e.envs == nil {
		e.envs = map[string][]string{}
	}
	e.envs[spec.ID] = spec.Env
	e.width += spec.Width()
	e.peakWidth = max(e.peakWidth, e.width)
	e.mu.Unlock()
	if e.onStart != nil {
		e.onStart(spec.ID)
	}
	return &fakeProc{e: e, id: spec.ID, s: s, out: out, kill: make(chan struct{})}, nil
}

func (p *fakeProc) Wait() (int, Usage, error) {
	exit := p.s.exit
	if p.s.hold != nil {
		select {
		case <-p.s.hold:
		case <-p.kill:
			exit = 143
		}
	}
	p.out.WriteString(p.s.output)
	p.e.mu.Lock()
	p.e.running--
	p.e.width -= p.e.widths[p.id]
	p.e.mu.Unlock()
	return exit, p.s.usage, p.s.waitErr
}

func (p *fakeProc) Kill() {
	p.once.Do(func() {
		p.e.mu.Lock()
		p.e.killed = append(p.e.killed, p.id)
		p.e.mu.Unlock()
		close(p.kill)
	})
}

// fakeCores is the host's core pool: free seats shared by every hold, a
// hold blocking until enough are free.
type fakeCores struct {
	// leaves counts the times the run gave up its place, onLeave is called at
	// each, and leaveErr is what each answers.
	leaves   int
	onLeave  func()
	leaveErr error
	// asks counts the asks; nextErr fails the first before any unit is known.
	asks    int
	nextErr error
	mu      sync.Mutex
	cond    *sync.Cond
	free    int
	// holdErr fails a unit's hold; releaseErr fails every release.
	holdErr    map[string]error
	releaseErr error
	held       int
	peak       int
	released   []string
	// cores is each held unit's expected cores, as Hold was told them.
	cores map[string]float64
	// waiting, when set, receives a unit's ID when its hold must wait.
	waiting chan string
	// cut is whether the run was cut, which ends every wait (cutWith).
	cut bool
	// ended is the CPU each unit was stated to end with, and endErr what each
	// statement answers.
	ended  map[string]float64
	endErr error
}

// Ended keeps what the unit used, and fails with endErr.
func (c *fakeCores) Ended(id string, cpu float64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended == nil {
		c.ended = map[string]float64{}
	}
	c.ended[id] = cpu
	return c.endErr
}

// cutWith ends every wait for seats once ctx ends, as the host's pool does.
func (c *fakeCores) cutWith(ctx context.Context) {
	context.AfterFunc(ctx, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.cut = true
		c.cond.Broadcast()
	})
}

func newCores(free int) *fakeCores {
	c := &fakeCores{free: free}
	c.cond = sync.NewCond(&c.mu)
	return c
}

// Next hands out seats, as the host does while its CPU governor is on.
func (c *fakeCores) Next(a cores.Ask) (cores.Grant, error) {
	c.mu.Lock()
	c.asks++
	c.mu.Unlock()
	if c.nextErr != nil {
		err := c.nextErr
		c.nextErr = nil
		return cores.Grant{}, err
	}
	u, ok := a.Seats()
	if !ok {
		return cores.Grant{}, cores.ErrNoUnit
	}
	release, err := c.hold(u.ID, u.Width(), u.Cores)
	return cores.Grant{Unit: u, Release: release}, err
}

// Leave counts, and fails with leaveErr.
func (c *fakeCores) Leave() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.leaves++
	if c.onLeave != nil {
		c.onLeave()
	}
	return c.leaveErr
}

func (c *fakeCores) hold(id string, width int, cores float64) (func() error, error) {
	if err := c.holdErr[id]; err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cores == nil {
		c.cores = map[string]float64{}
	}
	c.cores[id] = cores
	if c.free < width && c.waiting != nil {
		c.waiting <- id
	}
	for c.free < width {
		if c.cut {
			return nil, fmt.Errorf("hold a seat for %s: %w", id, seats.ErrCut)
		}
		c.cond.Wait()
	}
	c.free -= width
	c.held += width
	c.peak = max(c.peak, c.held)
	return func() error {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.free += width
		c.held -= width
		c.released = append(c.released, id)
		c.cond.Broadcast()
		return c.releaseErr
	}, nil
}

// give frees n more of the host's seats, as another run's units exiting would.
func (c *fakeCores) give(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.free += n
	c.cond.Broadcast()
}

func newRunner(t *testing.T, slots int, e *fakeExec) (*Runner, *bytes.Buffer, *bytes.Buffer) {
	return newRunnerOn(t, slots, newCores(1<<20), e)
}

func newRunnerOn(t *testing.T, slots int, c *fakeCores, e *fakeExec) (*Runner, *bytes.Buffer, *bytes.Buffer) {
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	return &Runner{Slots: slots, Plan: sched.SeatPool(slots), Cores: c, Exec: e, Clock: clocktest.NewFake(t, epoch), GoCache: &fakeGoCache{e: e}, Log: &Log{Out: out, Err: errOut, Now: time.Now}}, out, errOut
}

// epoch is when every run's clock stands, and every fake Go cache guard fixes a
// unit's deadline from.
var epoch = time.Date(2026, 11, 10, 10, 51, 0, 0, time.UTC)

// fakeGoCache answers each unit's deadline as epoch plus its bound, and
// records, per unit asked, how many units had started by then.
type fakeGoCache struct {
	mu sync.Mutex
	e  *fakeExec
	// asked is each unit asked for, in order; startedBefore the count of
	// units the executor had started when it was.
	asked         []string
	startedBefore []int
	// err fails a unit's deadline.
	err map[string]error
}

func (g *fakeGoCache) Deadline(_ context.Context, unit string, bound time.Duration) (time.Time, error) {
	g.e.mu.Lock()
	started := len(g.e.started)
	g.e.mu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, unit)
	g.startedBefore = append(g.startedBefore, started)
	if err := g.err[unit]; err != nil {
		return time.Time{}, err
	}
	return epoch.Add(bound), nil
}

func spec(id, suite string, deps ...string) Spec {
	return Spec{Unit: sched.Unit{ID: id, Suite: suite, Deps: deps, Est: 1, Cores: 1}, Argv: []string{"x"}, Bound: time.Minute, Expected: time.Minute / BoundFactor}
}

func suiteByName(suites []SuiteResult, name string) SuiteResult {
	for _, s := range suites {
		if s.Name == name {
			return s
		}
	}
	return SuiteResult{Name: "<missing " + name + ">", Outcome: -1}
}

func TestRunReportsEachSuiteVerdict(t *testing.T) {
	tests := []struct {
		name        string
		specs       []Spec
		scripts     map[string]script
		suite       string
		wantOutcome Outcome
		wantExit    int
		wantLine    string
		wantErrLine string
	}{
		{
			name:        "every unit passing passes the suite",
			specs:       []Spec{spec("a#00", "a"), spec("a#01", "a")},
			scripts:     map[string]script{},
			suite:       "a",
			wantOutcome: Passed,
			wantLine:    "[zettel-tests] a: passed in ",
		},
		{
			name:        "one failing unit fails the suite with its exit code",
			specs:       []Spec{spec("a#00", "a"), spec("a#01", "a")},
			scripts:     map[string]script{"a#01": {exit: 3}},
			suite:       "a",
			wantOutcome: Failed,
			wantExit:    3,
			wantErrLine: "[zettel-tests] ERROR: a failed after ",
		},
		{
			name:        "exit 77, the retired decline status, is a failure",
			specs:       []Spec{spec("e", "e")},
			scripts:     map[string]script{"e": {exit: 77}},
			suite:       "e",
			wantOutcome: Failed,
			wantExit:    77,
			wantErrLine: "e failed after ",
		},
		{
			name:        "a unit that cannot start fails its suite",
			specs:       []Spec{spec("s", "s")},
			scripts:     map[string]script{"s": {startErr: errors.New("no such file")}},
			suite:       "s",
			wantOutcome: Failed,
			wantExit:    -1,
			wantErrLine: "unit s (s) could not start: no such file",
		},
		{
			name:        "a unit that cannot be waited on fails its suite",
			specs:       []Spec{spec("w", "w")},
			scripts:     map[string]script{"w": {waitErr: errors.New("wait4: boom")}},
			suite:       "w",
			wantOutcome: Failed,
			wantExit:    -1,
			wantErrLine: "unit w (w) could not be waited on: wait4: boom",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, out, errOut := newRunner(t, 2, &fakeExec{scripts: tt.scripts})

			// Act
			_, suites, err := r.Run(context.Background(), tt.specs)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			got := suiteByName(suites, tt.suite)
			if got.Outcome != tt.wantOutcome || got.Exit != tt.wantExit {
				t.Fatalf("suite = %+v, want outcome %v exit %d", got, tt.wantOutcome, tt.wantExit)
			}
			if !strings.Contains(runline.Unstamped(out.String()), "[zettel-tests] "+tt.suite+": starting") {
				t.Fatalf("no starting line in:\n%s", out)
			}
			if tt.wantLine != "" && !strings.Contains(runline.Unstamped(out.String()), tt.wantLine) {
				t.Fatalf("stdout lacks %q:\n%s", tt.wantLine, out)
			}
			if tt.wantErrLine != "" && !strings.Contains(runline.Unstamped(errOut.String()), tt.wantErrLine) {
				t.Fatalf("stderr lacks %q:\n%s", tt.wantErrLine, errOut)
			}
		})
	}
}

func TestRunSaysHowManyUnitsEachSuiteRunsAsItStarts(t *testing.T) {
	// Arrange: a suite of three units and a suite of one.
	r, out, _ := newRunner(t, 2, &fakeExec{scripts: map[string]script{}})
	specs := []Spec{spec("a1", "a"), spec("a2", "a"), spec("a3", "a"), spec("b1", "b")}

	// Act
	if _, _, err := r.Run(context.Background(), specs); err != nil {
		t.Fatal(err)
	}

	// Assert
	for _, want := range []string{"[zettel-tests] a: 3 units planned", "[zettel-tests] b: 1 units planned"} {
		if !strings.Contains(runline.Unstamped(out.String()), want) {
			t.Fatalf("stdout lacks %q:\n%s", want, out)
		}
	}
}

func TestRunNeverExceedsItsSlots(t *testing.T) {
	// Arrange: six units that each hold until released, two slots.
	release := make(chan struct{})
	scripts := map[string]script{}
	var specs []Spec
	for _, id := range []string{"a", "b", "c", "d", "e", "f"} {
		scripts[id] = script{hold: release}
		specs = append(specs, spec(id, "s"))
	}
	e := &fakeExec{scripts: scripts}
	starts := make(chan string, len(specs))
	e.onStart = func(id string) { starts <- id }
	r, _, _ := newRunner(t, 2, e)

	// Act
	result := make(chan error)
	go func() {
		_, _, err := r.Run(context.Background(), specs)
		result <- err
	}()
	<-starts
	<-starts
	close(release)
	err := <-result

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if e.peak != 2 {
		t.Fatalf("peak concurrency = %d, want 2", e.peak)
	}
	if len(e.started) != 6 {
		t.Fatalf("started %d units, want 6", len(e.started))
	}
	// One ask a unit, and at most one more each time a unit ends.
	if asks := r.Cores.(*fakeCores).asks; asks > 12 {
		t.Fatalf("the run asked for cores %d times for its 6 units; want none again until a unit ends", asks)
	}
}

func TestRunOrdersItsUnitsByTheSlotsItWasPlannedOn(t *testing.T) {
	// Arrange: a build with sixteen seconds of units behind it, against a
	// lone unit of eight. Two slots leave the build nine seconds of run, four
	// leave it five.
	tests := []struct {
		name  string
		plan  int
		first string
	}{
		{"on two slots the work behind the build outweighs the lone unit", 2, "build"},
		{"on four slots the lone unit is the longer", 4, "alone"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			alone, build := spec("alone", "s"), spec("build", "s")
			alone.Est = 8
			specs := []Spec{alone, build}
			for _, id := range []string{"a", "b", "c", "d"} {
				s := spec(id, "s", "build")
				s.Est = 4
				specs = append(specs, s)
			}
			e := &fakeExec{}
			r, _, _ := newRunner(t, 4, e)
			r.Plan = sched.SeatPool(tt.plan)

			// Act
			_, _, err := r.Run(context.Background(), specs)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if len(e.started) != len(specs) || e.started[0] != tt.first {
				t.Fatalf("started %v; want all %d units, %s first", e.started, len(specs), tt.first)
			}
		})
	}
}

func TestRunCancelsTheDependentsOfAFailedUnit(t *testing.T) {
	// Arrange
	specs := []Spec{spec("build", "e2e"), spec("e2e#00", "e2e", "build"), spec("other", "o")}
	e := &fakeExec{scripts: map[string]script{"build": {exit: 2}}}
	r, _, errOut := newRunner(t, 1, e)

	// Act
	results, suites, err := r.Run(context.Background(), specs)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range e.started {
		if id == "e2e#00" {
			t.Fatal("a unit whose dependency failed was started")
		}
	}
	var cancelled *Result
	for i := range results {
		if results[i].Spec.ID == "e2e#00" {
			cancelled = &results[i]
		}
	}
	if cancelled == nil || cancelled.Outcome != Cancelled || cancelled.CancelledBy != "build" {
		t.Fatalf("e2e#00 result = %+v, want cancelled by build", cancelled)
	}
	if !strings.Contains(errOut.String(), "unit e2e#00 [e2e] NOT RUN: its dependency build did not pass") {
		t.Fatalf("no cancellation line in:\n%s", errOut)
	}
	if s := suiteByName(suites, "e2e"); s.Outcome != Failed || s.Exit != 2 {
		t.Fatalf("e2e suite = %+v, want failed with the build's exit 2", s)
	}
	if s := suiteByName(suites, "o"); s.Outcome != Passed {
		t.Fatalf("unrelated suite = %+v, want passed", s)
	}
}

func TestRunSumsEachSuitesOwnUnitTime(t *testing.T) {
	tests := []struct {
		name      string
		specs     []Spec
		scripts   map[string]script
		suite     string
		wantUnits float64
		wantSpan  float64
	}{
		{
			// The dependencies force a's units either side of b's on one slot.
			// Every unit takes 1s and telling its end another, so a holds a slot
			// for 2s of a 5s span.
			name:      "another suite's unit between two of a suite's units is not the suite's time",
			specs:     []Spec{spec("a#00", "a"), spec("b", "b", "a#00"), spec("a#01", "a", "b")},
			scripts:   map[string]script{},
			suite:     "a",
			wantUnits: 2,
			wantSpan:  5,
		},
		{
			name:      "a cancelled unit adds no time",
			specs:     []Spec{spec("build", "e"), spec("e#00", "e", "build")},
			scripts:   map[string]script{"build": {exit: 2}},
			suite:     "e",
			wantUnits: 1,
			wantSpan:  2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			e := &fakeExec{scripts: tt.scripts}
			r, _, _ := newRunner(t, 1, e)
			second := func() { r.Clock.(*clocktest.Fake).Advance(time.Second) }
			e.onStart = func(string) { second() }
			r.Ended = func(Result, []byte) { second() }

			// Act
			_, suites, err := r.Run(context.Background(), tt.specs)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			got := suiteByName(suites, tt.suite)
			if got.UnitSeconds != tt.wantUnits || got.Seconds() != tt.wantSpan {
				t.Fatalf("suite %s: %.0fs of units over a %.0fs span, want %.0fs over %.0fs",
					tt.suite, got.UnitSeconds, got.Seconds(), tt.wantUnits, tt.wantSpan)
			}
		})
	}
}

func TestRunPrintsEachUnitsOutputInOnePiece(t *testing.T) {
	// Arrange: two units run side by side.
	release := make(chan struct{})
	e := &fakeExec{scripts: map[string]script{
		"a": {output: "a1\na2\n", hold: release},
		"b": {output: "b1\nb2", hold: release},
	}}
	starts := make(chan string, 2)
	e.onStart = func(id string) { starts <- id }
	r, out, _ := newRunner(t, 2, e)

	// Act
	result := make(chan error)
	go func() {
		_, _, err := r.Run(context.Background(), []Spec{spec("a", "s"), spec("b", "s")})
		result <- err
	}()
	<-starts
	<-starts
	close(release)
	if err := <-result; err != nil {
		t.Fatal(err)
	}

	// Assert
	text := out.String()
	if !strings.Contains(text, "a1\na2\n") || !strings.Contains(text, "b1\nb2\n") {
		t.Fatalf("a unit's output was split or unterminated:\n%s", text)
	}
}

func TestRunRecordsItemTimings(t *testing.T) {
	// Arrange
	s := spec("ert#00", "ert")
	s.Items = func(out []byte) (map[string]float64, error) {
		return map[string]float64{string(bytes.TrimSpace(out)): 1.5}, nil
	}
	r, _, _ := newRunner(t, 1, &fakeExec{scripts: map[string]script{"ert#00": {output: "test-core.el\n", usage: Usage{CPU: 0.75, MaxRSSBytes: 4096, BlockReads: 2, BlockWrites: 3}}}})

	// Act
	results, _, err := r.Run(context.Background(), []Spec{s})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := results[0].Items["test-core.el"]; got != 1.5 {
		t.Fatalf("item seconds = %v, want 1.5", got)
	}
	if want := (Usage{CPU: 0.75, MaxRSSBytes: 4096, BlockReads: 2, BlockWrites: 3}); results[0].Usage != want {
		t.Fatalf("usage = %+v, want %+v", results[0].Usage, want)
	}
}

func TestRunFailsAPassingUnitWhoseTimingsAreUnreadable(t *testing.T) {
	// Arrange
	s := spec("ert#00", "ert")
	s.Items = func([]byte) (map[string]float64, error) { return nil, errors.New("no item lines") }
	r, _, errOut := newRunner(t, 1, &fakeExec{scripts: map[string]script{}})

	// Act
	_, suites, err := r.Run(context.Background(), []Spec{s})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := suiteByName(suites, "ert"); got.Outcome != Failed {
		t.Fatalf("suite = %+v, want failed", got)
	}
	if !strings.Contains(errOut.String(), "unit ert#00 (ert) passed but its item timings are unreadable: no item lines") {
		t.Fatalf("no timing error in:\n%s", errOut)
	}
}

func TestRunFailsAPassingUnitWhoseFilesReadsAreRefused(t *testing.T) {
	// Arrange
	s := spec("webapp#00", "webapp")
	s.CheckReads = func() error { return errors.New("a.test.ts reads data/b.json") }
	r, out, errOut := newRunner(t, 1, &fakeExec{scripts: map[string]script{}})

	// Act
	_, suites, err := r.Run(context.Background(), []Spec{s})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := suiteByName(suites, "webapp"); got.Outcome != Failed {
		t.Fatalf("suite = %+v, want failed", got)
	}
	if !strings.Contains(errOut.String(), "unit webapp#00 (webapp) passed but its files' reads are refused: a.test.ts reads data/b.json") ||
		!strings.Contains(out.String(), "unit webapp#00: a.test.ts reads data/b.json") {
		t.Fatalf("want the refusal logged and shown in the unit's output; out:\n%s\nerr:\n%s", out, errOut)
	}
}

func TestRunLeavesTheReadsOfAFailedUnitUnjudged(t *testing.T) {
	// Arrange
	s := spec("webapp#00", "webapp")
	judged := false
	s.CheckReads = func() error { judged = true; return nil }
	r, _, _ := newRunner(t, 1, &fakeExec{scripts: map[string]script{"webapp#00": {exit: 1}}})

	// Act
	_, _, err := r.Run(context.Background(), []Spec{s})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if judged {
		t.Fatal("a failed unit's reads were judged; its own failure is what the run reports")
	}
}

func TestRunRecordsTheTestTimesOfAPassedAndAFailedUnit(t *testing.T) {
	tests := []struct {
		name   string
		exit   int
		passed bool
	}{
		{name: "a passed unit", exit: 0, passed: true},
		{name: "a failed unit", exit: 1, passed: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s := spec("go#00", "daemon")
			var told []bool
			s.Tests = func(out []byte, passed bool) ([]unitout.Test, error) {
				told = append(told, passed)
				return []unitout.Test{{Suite: "daemon", Name: string(bytes.TrimSpace(out)), Seconds: 2}}, nil
			}
			r, _, _ := newRunner(t, 1, &fakeExec{scripts: map[string]script{"go#00": {output: "x.TestA\n", exit: tt.exit}}})

			// Act
			results, _, err := r.Run(context.Background(), []Spec{s})

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if len(told) != 1 || told[0] != tt.passed {
				t.Fatalf("Tests was told passed = %v, want [%v]", told, tt.passed)
			}
			if len(results[0].Tests) != 1 || results[0].Tests[0].Name != "x.TestA" {
				t.Fatalf("tests = %+v, want x.TestA", results[0].Tests)
			}
		})
	}
}

func TestRunFailsAPassingUnitWhoseTestTimesAreUnreadable(t *testing.T) {
	// Arrange
	s := spec("go#00", "daemon")
	s.Tests = func([]byte, bool) ([]unitout.Test, error) { return nil, errors.New("no tests file") }
	r, _, errOut := newRunner(t, 1, &fakeExec{scripts: map[string]script{}})

	// Act
	_, suites, err := r.Run(context.Background(), []Spec{s})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := suiteByName(suites, "daemon"); got.Outcome != Failed {
		t.Fatalf("suite = %+v, want failed", got)
	}
	if !strings.Contains(errOut.String(), "unit go#00 (daemon) passed but its test timings are unreadable: no tests file") {
		t.Fatalf("no timing error in:\n%s", errOut)
	}
}

func TestRunRecordsAFailedUnitsUnreadableTestTimesAtInfo(t *testing.T) {
	// Arrange
	s := spec("go#00", "daemon")
	s.Tests = func([]byte, bool) ([]unitout.Test, error) { return nil, errors.New("no tests file") }
	r, out, errOut := newRunner(t, 1, &fakeExec{scripts: map[string]script{"go#00": {exit: 1}}})

	// Act
	_, _, err := r.Run(context.Background(), []Spec{s})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "unit go#00 (daemon) failed, and its test timings are unreadable: no tests file") ||
		strings.Contains(errOut.String(), "test timings") {
		t.Fatalf("want the unreadable timings at info only; out:\n%s\nerr:\n%s", out, errOut)
	}
}

func TestRunKillsEveryRunningUnitWhenCancelled(t *testing.T) {
	// Arrange
	hold := make(chan struct{})
	e := &fakeExec{scripts: map[string]script{"a": {hold: hold}, "b": {hold: hold}}}
	starts := make(chan string, 2)
	e.onStart = func(id string) { starts <- id }
	r, _, _ := newRunner(t, 2, e)
	ctx, cancel := context.WithCancel(context.Background())

	// Act
	result := make(chan error)
	go func() {
		_, _, err := r.Run(ctx, []Spec{spec("a", "s"), spec("b", "s"), spec("c", "s")})
		result <- err
	}()
	<-starts
	<-starts
	cancel()
	err := <-result

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want context.Canceled", err)
	}
	if len(e.killed) != 2 {
		t.Fatalf("killed %v, want both running units", e.killed)
	}
	if len(e.started) != 2 {
		t.Fatalf("started %v after cancellation, want no new unit", e.started)
	}
}

func TestRunHoldsAWideUnitsWholeWidth(t *testing.T) {
	// Arrange: a two-slot unit and three one-slot units on three slots, every
	// unit holding until released, so they would all overlap if allowed to.
	release := make(chan struct{})
	wide := spec("w", "wide")
	wide.Est, wide.Slots = 10, 2
	specs := []Spec{wide, spec("a", "s"), spec("b", "s"), spec("c", "s")}
	scripts := map[string]script{}
	for _, sp := range specs {
		scripts[sp.ID] = script{hold: release}
	}
	e := &fakeExec{scripts: scripts}
	starts := make(chan string, len(specs))
	e.onStart = func(id string) { starts <- id }
	r, _, _ := newRunner(t, 3, e)

	// Act
	result := make(chan error)
	go func() {
		_, _, err := r.Run(context.Background(), specs)
		result <- err
	}()
	<-starts
	<-starts
	close(release)
	err := <-result

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if e.peakWidth != 3 {
		t.Fatalf("peak slots held = %d, want exactly the 3 the runner has", e.peakWidth)
	}
	if len(e.started) != 4 {
		t.Fatalf("started %v, want all four units", e.started)
	}
}

func TestRunRefusesAUnitWiderThanItsSlots(t *testing.T) {
	// Arrange
	wide := spec("w", "wide")
	wide.Slots = 3
	e := &fakeExec{}
	r, _, _ := newRunner(t, 2, e)

	// Act
	_, _, err := r.Run(context.Background(), []Spec{wide})

	// Assert
	if err == nil || !strings.Contains(err.Error(), `unit "w" needs 3 core slots but this host has only 2`) {
		t.Fatalf("err = %v, want the width refusal", err)
	}
	if len(e.started) != 0 {
		t.Fatalf("started %v before refusing", e.started)
	}
}

func TestRunRefusesZeroSlots(t *testing.T) {
	// Arrange
	r, _, _ := newRunner(t, 0, &fakeExec{})

	// Act
	_, _, err := r.Run(context.Background(), []Spec{spec("a", "s")})

	// Assert
	if err == nil {
		t.Fatal("Run accepted zero slots")
	}
}

func TestRunCancelledBeforeAnythingStartsReturnsTheCancellation(t *testing.T) {
	// Arrange
	e := &fakeExec{scripts: map[string]script{}}
	r, _, _ := newRunner(t, 2, e)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	_, _, err := r.Run(ctx, []Spec{spec("a", "s")})

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want context.Canceled", err)
	}
	if len(e.started) != 0 {
		t.Fatalf("started %v after cancellation", e.started)
	}
}

func TestRunBracketsEachUnitsOutputWithItsSuite(t *testing.T) {
	// Arrange
	e := &fakeExec{scripts: map[string]script{"ert#00": {output: "line one\nline two\n"}}}
	r, out, _ := newRunner(t, 1, e)

	// Act
	if _, _, err := r.Run(context.Background(), []Spec{spec("ert#00", "ert")}); err != nil {
		t.Fatal(err)
	}

	// Assert
	want := "[zettel-tests] unit ert#00 [ert] output:\nline one\nline two\n[zettel-tests] unit ert#00 [ert] ok, "
	if !strings.Contains(runline.Unstamped(out.String()), want) {
		t.Fatalf("the block is not bracketed by its unit lines:\n%s", out)
	}
}

// printedSeconds is a duration in a verdict line, which a test's expected
// text spells Ns.
var printedSeconds = regexp.MustCompile(`\d+\.\d{3}s`)

// The run's log is one stream (life.CutLog), and the merge gate reads the place
// of its lines: why a unit failed comes before its block, its verdict closes
// the block, and its suite's verdict comes last.
func TestRunPrintsEveryVerdictInItsPlace(t *testing.T) {
	tests := []struct {
		name    string
		specs   []Spec
		scripts map[string]script
		want    string
	}{
		{
			name:    "a failed unit's opening line, block and verdict, then its suite's",
			specs:   []Spec{spec("a#00", "a")},
			scripts: map[string]script{"a#00": {exit: 3, output: "one\ntwo"}},
			want: "[zettel-tests] unit a#00 [a] output:\none\ntwo\n" +
				"[zettel-tests] ERROR: unit a#00 [a] FAILED with exit code 3 after Ns\n" +
				"[zettel-tests] ERROR: a failed after Ns with exit code 3\n",
		},
		{
			name:    "a unit not run, after the block of the unit that cancelled it",
			specs:   []Spec{spec("build", "a"), spec("a#00", "a", "build")},
			scripts: map[string]script{"build": {exit: 2, output: "boom\n"}},
			want: "boom\n[zettel-tests] ERROR: unit build [a] FAILED with exit code 2 after Ns\n" +
				"[zettel-tests] ERROR: unit a#00 [a] NOT RUN: its dependency build did not pass\n" +
				"[zettel-tests] ERROR: a failed after Ns with exit code 2\n",
		},
		{
			name:    "a unit that could not start, before its empty block",
			specs:   []Spec{spec("a#00", "a")},
			scripts: map[string]script{"a#00": {startErr: errors.New("no such file")}},
			want: "[zettel-tests] ERROR: unit a#00 (a) could not start: no such file\n" +
				"[zettel-tests] ERROR: unit a#00 (a) could not be waited on: no such file\n" +
				"[zettel-tests] unit a#00 [a] output:\n" +
				"[zettel-tests] ERROR: unit a#00 [a] FAILED with exit code -1 after Ns\n",
		},
		{
			name:    "a unit that cannot be waited on, the reason before its block",
			specs:   []Spec{spec("a#00", "a")},
			scripts: map[string]script{"a#00": {waitErr: errors.New("wait refused"), output: "one\n"}},
			want: "[zettel-tests] ERROR: unit a#00 (a) could not be waited on: wait refused\n" +
				"[zettel-tests] unit a#00 [a] output:\none\n" +
				"[zettel-tests] ERROR: unit a#00 [a] FAILED with exit code -1 after Ns\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, out, _ := newRunner(t, 1, &fakeExec{scripts: tt.scripts})
			r.Log = &Log{Out: out, Err: out, Now: time.Now}

			// Act
			if _, _, err := r.Run(context.Background(), tt.specs); err != nil {
				t.Fatal(err)
			}

			// Assert
			if got := printedSeconds.ReplaceAllString(runline.Unstamped(out.String()), "Ns"); !strings.Contains(got, tt.want) {
				t.Errorf("the log lacks, in this order:\n%s\ngot:\n%s", tt.want, got)
			}
		})
	}
}

// writesOf keeps each write it takes apart.
type writesOf struct {
	mu     sync.Mutex
	writes []string
}

func (w *writesOf) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writes = append(w.writes, string(p))
	return len(p), nil
}

func TestAUnitsBlockIsOneWriteFromItsOpeningLineToItsClosingOne(t *testing.T) {
	ended := func(outcome Outcome) func(r *Runner) {
		return func(r *Runner) { r.reportUnit(Result{Spec: spec("u", "s"), Outcome: outcome}, []byte("step\n")) }
	}
	tests := []struct {
		name    string
		report  func(r *Runner)
		closing string
	}{
		{name: "passed", report: ended(Passed), closing: "[zettel-tests] unit u [s] ok, "},
		{name: "failed", report: ended(Failed), closing: "[zettel-tests] ERROR: unit u [s] FAILED with "},
		{name: "stopped", closing: "[zettel-tests] unit u (s) was stopped with the run", report: func(r *Runner) {
			r.reportStopped(spec("u", "s"), completion{id: "u", output: bytes.NewBufferString("step\n")})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			w := &writesOf{}
			r, _, _ := newRunner(t, 1, &fakeExec{})
			r.Log = &Log{Out: w, Err: w, Now: time.Now}

			// Act
			tt.report(r)

			// Assert
			if want := "[zettel-tests] unit u [s] output:\nstep\n" + tt.closing; len(w.writes) != 1 || !strings.HasPrefix(runline.Unstamped(w.writes[0]), want) {
				t.Fatalf("writes = %q, want one starting %q", w.writes, want)
			}
		})
	}
}

func TestRunShowsWhatAUnitsDisplayKeeps(t *testing.T) {
	// Arrange
	s := spec("g#00", "g")
	var sawPassed bool
	s.Display = func(out []byte, passed bool) []byte {
		sawPassed = passed
		return []byte("kept\n")
	}
	r, out, _ := newRunner(t, 1, &fakeExec{scripts: map[string]script{"g#00": {output: "noise\n"}}})

	// Act
	if _, _, err := r.Run(context.Background(), []Spec{s}); err != nil {
		t.Fatal(err)
	}

	// Assert
	if !sawPassed || !strings.Contains(out.String(), "kept\n") || strings.Contains(out.String(), "noise") {
		t.Fatalf("display was not applied (passed=%v):\n%s", sawPassed, out)
	}
}

func TestRunNeverHoldsMoreThanTheHostsFreeCores(t *testing.T) {
	// Arrange: four slots of its own, but other runs hold all but two of the
	// host's core seats.
	release := make(chan struct{})
	scripts := map[string]script{}
	var specs []Spec
	for _, id := range []string{"a", "b", "c", "d"} {
		scripts[id] = script{hold: release}
		specs = append(specs, spec(id, "s"))
	}
	e := &fakeExec{scripts: scripts}
	starts := make(chan string, len(specs))
	e.onStart = func(id string) { starts <- id }
	c := newCores(2)
	c.waiting = make(chan string, 1)
	r, _, _ := newRunnerOn(t, 4, c, e)

	// Act
	result := make(chan error)
	go func() {
		_, _, err := r.Run(context.Background(), specs)
		result <- err
	}()
	<-starts
	<-starts
	waiter := <-c.waiting
	close(release)
	err := <-result

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if e.peak != 2 || c.peak != 2 {
		t.Fatalf("peak running = %d, peak seats = %d; want both 2, the host's free cores", e.peak, c.peak)
	}
	if waiter != "c" {
		t.Fatalf("the unit that waited for host cores = %q, want c, the queue's next", waiter)
	}
	if len(e.started) != 4 || len(c.released) != 4 {
		t.Fatalf("started %v, released %v; want all four started and given back", e.started, c.released)
	}
}

func TestRunHoldsAWideUnitsWidthInHostCores(t *testing.T) {
	// Arrange
	wide := spec("w", "wide")
	wide.Slots = 2
	e := &fakeExec{scripts: map[string]script{}}
	c := newCores(2)
	r, _, _ := newRunnerOn(t, 2, c, e)

	// Act
	_, _, err := r.Run(context.Background(), []Spec{wide})

	// Assert
	if err != nil || c.peak != 2 {
		t.Fatalf("Run = %v, peak seats = %d; want the wide unit holding 2", err, c.peak)
	}
}

func TestRunStartsAUnitOnceAnotherRunGivesCoresBack(t *testing.T) {
	// Arrange: the host's every seat is held by another run.
	e := &fakeExec{scripts: map[string]script{}}
	c := newCores(0)
	c.waiting = make(chan string, 1)
	r, _, _ := newRunnerOn(t, 2, c, e)

	// Act
	result := make(chan error)
	go func() {
		_, _, err := r.Run(context.Background(), []Spec{spec("a", "s")})
		result <- err
	}()
	<-c.waiting
	e.mu.Lock()
	startedWhileHeld := len(e.started)
	e.mu.Unlock()
	c.give(1)
	err := <-result

	// Assert
	if startedWhileHeld != 0 {
		t.Fatal("a unit started while the host's cores were all held")
	}
	if err != nil || len(e.started) != 1 {
		t.Fatalf("Run = %v, started %v; want a started once a seat was given back", err, e.started)
	}
}

func TestRunFailsAUnitThatCannotHoldItsHostCores(t *testing.T) {
	// Arrange
	e := &fakeExec{scripts: map[string]script{}}
	c := newCores(4)
	c.holdErr = map[string]error{"a": errors.New("seats directory is gone")}
	r, _, errOut := newRunnerOn(t, 2, c, e)

	// Act
	results, suites, err := r.Run(context.Background(), []Spec{spec("a", "s"), spec("b", "t")})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := suiteByName(suites, "s"); got.Outcome != Failed {
		t.Fatalf("suite s = %v, want Failed", got.Outcome)
	}
	if got := suiteByName(suites, "t"); got.Outcome != Passed {
		t.Fatalf("suite t = %v, want Passed: one unit's hold must not stop the rest", got.Outcome)
	}
	if !strings.Contains(errOut.String(), "unit a (s) could not start: seats directory is gone") {
		t.Fatalf("stderr = %q, want the hold's failure", errOut.String())
	}
	for _, res := range results {
		if res.Spec.ID == "a" && res.Exit != -1 {
			t.Fatalf("unit a exit = %d, want -1", res.Exit)
		}
	}
	if len(e.started) != 1 || e.started[0] != "b" {
		t.Fatalf("started %v, want only b", e.started)
	}
}

func TestRunLogsAFailedCoreRelease(t *testing.T) {
	// Arrange
	e := &fakeExec{scripts: map[string]script{}}
	c := newCores(1)
	c.releaseErr = errors.New("close: bad file descriptor")
	r, _, errOut := newRunnerOn(t, 1, c, e)

	// Act
	_, suites, err := r.Run(context.Background(), []Spec{spec("a", "s")})

	// Assert
	if err != nil || suiteByName(suites, "s").Outcome != Passed {
		t.Fatalf("Run = %v; want the unit's own verdict to stand", err)
	}
	if !strings.Contains(errOut.String(), "unit a gave back its host cores, but closing a seat failed: close: bad file descriptor") {
		t.Fatalf("stderr = %q, want the release's failure", errOut.String())
	}
}

func TestRunCancelledWhileAUnitWaitsForHostCores(t *testing.T) {
	// Arrange: a runs; b waits for the host's only other seat, held elsewhere.
	hold := make(chan struct{})
	e := &fakeExec{scripts: map[string]script{"a": {hold: hold}}}
	starts := make(chan string, 1)
	e.onStart = func(id string) { starts <- id }
	c := newCores(1)
	c.waiting = make(chan string, 1)
	r, _, _ := newRunnerOn(t, 2, c, e)
	ctx, cancel := context.WithCancel(context.Background())
	c.cutWith(ctx)

	// Act
	result := make(chan error)
	go func() {
		_, _, err := r.Run(ctx, []Spec{spec("a", "s"), spec("b", "s")})
		result <- err
	}()
	<-starts
	<-c.waiting
	cancel()
	err := <-result

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want context.Canceled", err)
	}
	if len(e.started) != 1 || len(e.killed) != 1 {
		t.Fatalf("started %v, killed %v; want only a, killed", e.started, e.killed)
	}
	if len(c.released) != 1 || c.released[0] != "a" {
		t.Fatalf("released %v, want a's seat given back", c.released)
	}
}

func TestRunRefusesARunWithoutAHostCorePool(t *testing.T) {
	// Arrange
	r, _, _ := newRunner(t, 1, &fakeExec{})
	r.Cores = nil

	// Act
	_, _, err := r.Run(context.Background(), []Spec{spec("a", "s")})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "no host core pool") {
		t.Fatalf("Run = %v, want the missing pool refused", err)
	}
}

func TestRunTellsItsObserverEveryUnitThatEnded(t *testing.T) {
	// Arrange: a failing build cancels the chunk that depends on it.
	specs := []Spec{spec("build", "e2e"), spec("e2e#00", "e2e", "build")}
	e := &fakeExec{scripts: map[string]script{"build": {exit: 2, output: "boom"}}}
	r, _, _ := newRunner(t, 1, e)
	type told struct {
		id      string
		outcome Outcome
		output  string
	}
	var got []told
	r.Ended = func(res Result, output []byte) { got = append(got, told{res.Spec.ID, res.Outcome, string(output)}) }

	// Act
	if _, _, err := r.Run(context.Background(), specs); err != nil {
		t.Fatal(err)
	}

	// Assert
	want := []told{{"build", Failed, "boom"}, {"e2e#00", Cancelled, ""}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("observer was told %+v, want %+v", got, want)
	}
}

func TestRunTellsItsObserverAUnitsOutputAsTheRunLogShowsIt(t *testing.T) {
	// Arrange: a failing unit whose display drops its stamp lines.
	s := spec("daemon#00", "daemon")
	s.Display = func(out []byte, passed bool) []byte { return bytes.ReplaceAll(out, []byte("STAMP\n"), nil) }
	r, _, _ := newRunner(t, 1, &fakeExec{scripts: map[string]script{"daemon#00": {exit: 1, output: "STAMP\n--- FAIL: TestA\n"}}})
	var told string
	r.Ended = func(_ Result, output []byte) { told = string(output) }

	// Act
	if _, _, err := r.Run(context.Background(), []Spec{s}); err != nil {
		t.Fatal(err)
	}

	// Assert
	if told != "--- FAIL: TestA\n" {
		t.Fatalf("observer was told %q, want the displayed output", told)
	}
}

func TestRunKillsAUnitAtItsTimeLimitAndFailsIt(t *testing.T) {
	// Arrange: a unit that runs until it is killed.
	e := &fakeExec{scripts: map[string]script{"hang": {output: "started\n", hold: make(chan struct{})}}}
	r, out, errOut := newRunner(t, 1, e)
	clk := r.Clock.(*clocktest.Fake)
	clk.ElapseWhen(clocktest.EveryWait)

	// Act
	results, suites, err := r.Run(context.Background(), []Spec{spec("hang", "s")})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Outcome != Failed || !results[0].TimedOut {
		t.Fatalf("results = %+v, want the unit failed as timed out", results)
	}
	if suiteByName(suites, "s").Outcome != Failed {
		t.Fatalf("suite = %+v, want it failed", suiteByName(suites, "s"))
	}
	if asked := clk.Asked(); len(asked) != 1 || asked[0] != time.Minute {
		t.Fatalf("time limits asked = %v, want the deadline the Go cache guard fixed from the unit's one-minute bound", asked)
	}
	if !slices.Equal(e.killed, []string{"hang"}) {
		t.Fatalf("killed = %v, want the unit killed", e.killed)
	}
	if want := "ERROR: unit hang (s) ran past its time limit of 1m0s (5 times its expected 12s) and is killed"; !strings.Contains(errOut.String(), want) {
		t.Fatalf("error log = %q, want %q", errOut.String(), want)
	}
	if !strings.Contains(out.String(), "unit hang was KILLED: it ran past its time limit of 1m0s") {
		t.Fatalf("unit output = %q, want the kill said where the unit's output is read", out.String())
	}
}

func TestRunLetsAUnitThatEndsInTimePass(t *testing.T) {
	// Arrange: the unit's time limit is asked for and never fires.
	e := &fakeExec{scripts: map[string]script{"quick": {}}}
	r, _, errOut := newRunner(t, 1, e)

	// Act
	results, _, err := r.Run(context.Background(), []Spec{spec("quick", "s")})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Outcome != Passed || results[0].TimedOut {
		t.Fatalf("results = %+v, want the unit passed", results)
	}
	if asked := r.Clock.(*clocktest.Fake).Asked(); len(asked) != 1 || len(e.killed) != 0 || errOut.Len() != 0 {
		t.Fatalf("asked %v, killed %v, errors %q; want one limit asked and nothing killed", asked, e.killed, errOut.String())
	}
}

func TestRunRefusesAUnitWithoutATimeLimit(t *testing.T) {
	// Arrange
	e := &fakeExec{scripts: map[string]script{"a": {}}}
	r, _, _ := newRunner(t, 1, e)
	unbounded := spec("a", "s")
	unbounded.Bound = 0

	// Act
	_, _, err := r.Run(context.Background(), []Spec{unbounded})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "unit a (s) has no time limit") {
		t.Fatalf("Run = %v, want the unbounded unit refused", err)
	}
	if len(e.started) != 0 {
		t.Fatalf("started = %v, want nothing run", e.started)
	}
}

func TestRunRefusesAUnitWithoutExpectedCores(t *testing.T) {
	// Arrange
	e := &fakeExec{scripts: map[string]script{"a": {}}}
	r, _, _ := newRunner(t, 1, e)
	uncosted := spec("a", "s")
	uncosted.Cores = 0

	// Act
	_, _, err := r.Run(context.Background(), []Spec{uncosted})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "unit a (s) has no expected cores") {
		t.Fatalf("Run = %v, want the uncosted unit refused", err)
	}
	if len(e.started) != 0 {
		t.Fatalf("started = %v, want nothing run", e.started)
	}
}

func TestRunHoldsEachUnitsCoresByItsExpectedCores(t *testing.T) {
	// Arrange
	e := &fakeExec{scripts: map[string]script{"heavy": {}, "light": {}}}
	c := newCores(1 << 20)
	r, _, _ := newRunnerOn(t, 1, c, e)
	heavy, light := spec("heavy", "s"), spec("light", "s")
	heavy.Cores, light.Cores = 6.1, 1.1

	// Act
	if _, _, err := r.Run(context.Background(), []Spec{heavy, light}); err != nil {
		t.Fatal(err)
	}

	// Assert
	if c.cores["heavy"] != 6.1 || c.cores["light"] != 1.1 {
		t.Fatalf("holds were told %v; want heavy 6.1 and light 1.1", c.cores)
	}
}

func TestRunRefusesARunWithoutATimer(t *testing.T) {
	// Arrange
	e := &fakeExec{scripts: map[string]script{"a": {}}}
	r, _, _ := newRunner(t, 1, e)
	r.Clock = nil

	// Act
	_, _, err := r.Run(context.Background(), []Spec{spec("a", "s")})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "no timer") {
		t.Fatalf("Run = %v, want the run refused", err)
	}
}

func TestRunRefusesARunWithoutAGoCacheGuard(t *testing.T) {
	// Arrange
	e := &fakeExec{scripts: map[string]script{"a": {}}}
	r, _, _ := newRunner(t, 1, e)
	r.GoCache = nil

	// Act
	_, _, err := r.Run(context.Background(), []Spec{spec("a", "s")})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "no Go cache guard") {
		t.Fatalf("Run = %v, want the run refused", err)
	}
	if len(e.started) != 0 {
		t.Fatalf("started = %v, want nothing run", e.started)
	}
}

func TestRunRefusesAUnitWithItsOwnGoCache(t *testing.T) {
	// Arrange: a unit whose go commands would use a cache the guard does not keep.
	e := &fakeExec{scripts: map[string]script{"a": {}}}
	r, _, _ := newRunner(t, 1, e)
	own := spec("a", "s")
	own.Env = []string{"GOFLAGS=-count=1", "GOCACHE=/tmp/elsewhere"}

	// Act
	_, _, err := r.Run(context.Background(), []Spec{own})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "unit a (s) sets its own GOCACHE=/tmp/elsewhere") {
		t.Fatalf("Run = %v, want the unit refused", err)
	}
	if len(e.started) != 0 {
		t.Fatalf("started = %v, want nothing run", e.started)
	}
}

func TestRunFixesEachDeadlineAfterTheHoldAndBeforeTheStart(t *testing.T) {
	// Arrange: two units in a row on one slot.
	e := &fakeExec{scripts: map[string]script{"a": {}, "b": {}}}
	r, _, _ := newRunner(t, 1, e)
	g := r.GoCache.(*fakeGoCache)
	b := spec("b", "s", "a")
	b.Bound = 2 * time.Minute

	// Act
	if _, _, err := r.Run(context.Background(), []Spec{spec("a", "s"), b}); err != nil {
		t.Fatal(err)
	}

	// Assert: each unit's deadline was asked before it, and after the one
	// before it, started; and each unit's timer waits on its own deadline.
	if !slices.Equal(g.asked, []string{"a", "b"}) || !slices.Equal(g.startedBefore, []int{0, 1}) {
		t.Fatalf("deadlines asked %v with %v units started before each, want a then b, each before its own start", g.asked, g.startedBefore)
	}
	want := []time.Duration{time.Minute, 2 * time.Minute}
	if asked := r.Clock.(*clocktest.Fake).Asked(); !slices.Equal(asked, want) {
		t.Fatalf("timers asked %v, want %v", asked, want)
	}
}

func TestRunDoesNotAskTheGoCacheForAUnitThatCannotHoldItsCores(t *testing.T) {
	// Arrange
	e := &fakeExec{scripts: map[string]script{}}
	c := newCores(4)
	c.holdErr = map[string]error{"a": errors.New("seats directory is gone")}
	r, _, _ := newRunnerOn(t, 1, c, e)
	g := r.GoCache.(*fakeGoCache)

	// Act
	if _, _, err := r.Run(context.Background(), []Spec{spec("a", "s")}); err != nil {
		t.Fatal(err)
	}

	// Assert
	if len(g.asked) != 0 {
		t.Fatalf("deadlines asked %v, want none for a unit without its cores", g.asked)
	}
}

func TestRunFailsAUnitWhoseGoCacheCannotBeKeptUntrimmed(t *testing.T) {
	// Arrange: the guard cannot fix unit a's deadline; b runs after it.
	e := &fakeExec{scripts: map[string]script{"b": {}}}
	c := newCores(4)
	r, _, errOut := newRunnerOn(t, 1, c, e)
	g := r.GoCache.(*fakeGoCache)
	g.err = map[string]error{"a": errors.New("gocache: trimming /cache before unit a failed: exit status 1")}

	// Act
	results, suites, err := r.Run(context.Background(), []Spec{spec("a", "s"), spec("b", "t")})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := suiteByName(suites, "s"); got.Outcome != Failed {
		t.Fatalf("suite s = %v, want Failed", got.Outcome)
	}
	if got := suiteByName(suites, "t"); got.Outcome != Passed {
		t.Fatalf("suite t = %v, want Passed: one unit's guard failure must not stop the rest", got.Outcome)
	}
	if want := "unit a (s) could not start: gocache: trimming /cache before unit a failed: exit status 1"; !strings.Contains(errOut.String(), want) {
		t.Fatalf("stderr = %q, want %q", errOut.String(), want)
	}
	for _, res := range results {
		if res.Spec.ID == "a" && res.Exit != -1 {
			t.Fatalf("unit a exit = %d, want -1", res.Exit)
		}
	}
	if !slices.Equal(e.started, []string{"b"}) {
		t.Fatalf("started %v, want only b", e.started)
	}
	if !slices.Contains(c.released, "a") || c.held != 0 {
		t.Fatalf("released %v with %d seats still held, want a's cores given back", c.released, c.held)
	}
}

func TestRunFailsANamedChunkThatRanNoneOfItsTests(t *testing.T) {
	tests := []struct {
		name      string
		named     bool
		ran       []unitout.Test
		want      Outcome
		wantError bool
	}{
		{name: "a named chunk that ran none fails", named: true, want: Failed, wantError: true},
		{name: "a named chunk that ran its test passes", named: true, ran: []unitout.Test{{Suite: "ert", Name: "case-a"}}, want: Passed},
		{name: "a named chunk that skipped every test fails", named: true, ran: []unitout.Test{{Suite: "ert", Name: "case-a", Outcome: unitout.Skip}, {Suite: "ert", Name: "case-b", Outcome: unitout.Skip}}, want: Failed, wantError: true},
		{name: "a named chunk that ran one test beside skipped ones passes", named: true, ran: []unitout.Test{{Suite: "ert", Name: "case-a", Outcome: unitout.Skip}, {Suite: "ert", Name: "case-b", Outcome: unitout.Pass}}, want: Passed},
		{name: "a whole chunk that ran none passes", want: Passed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s := spec("ert#00", "ert")
			s.NamesTests = tt.named
			s.Tests = func([]byte, bool) ([]unitout.Test, error) { return tt.ran, nil }
			r, _, errOut := newRunner(t, 1, &fakeExec{scripts: map[string]script{}})

			// Act
			results, _, err := r.Run(context.Background(), []Spec{s})

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if results[0].Outcome != tt.want {
				t.Fatalf("outcome = %v, want %v", results[0].Outcome, tt.want)
			}
			logged := strings.Contains(errOut.String(), "unit ert#00 (ert) was narrowed to named tests and ran none of them")
			if logged != tt.wantError {
				t.Fatalf("error logged %v, want %v:\n%s", logged, tt.wantError, errOut)
			}
		})
	}
}

// fakeUnitCPU answers each unit's scripted intervals.
type fakeUnitCPU struct {
	mu     sync.Mutex
	slices map[string][]testtimes.CPUSlice
	taken  []string
}

func (f *fakeUnitCPU) Take(id string) []testtimes.CPUSlice {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.taken = append(f.taken, id)
	return f.slices[id]
}

func TestRunTagsEachUnitAndGivesItsTestsTheirShareOfItsCPU(t *testing.T) {
	// Arrange: two tests side by side across one interval holding all the
	// unit used.
	t0 := time.Unix(1_800_000_000, 0)
	s := spec("daemon#00", "daemon")
	s.Env = []string{"OWN=1"}
	s.Tests = func([]byte, bool) ([]unitout.Test, error) {
		return []unitout.Test{{Name: "a", Start: t0, Seconds: 1}, {Name: "b", Start: t0, Seconds: 1}}, nil
	}
	e := &fakeExec{scripts: map[string]script{"daemon#00": {usage: Usage{CPU: 3}}}}
	cpu := &fakeUnitCPU{slices: map[string][]testtimes.CPUSlice{"daemon#00": {{From: t0, To: t0.Add(time.Second), CPU: 3}}}}
	r, _, _ := newRunner(t, 1, e)
	r.CPU, r.Pid = cpu, 7

	// Act
	results, _, err := r.Run(context.Background(), []Spec{s})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"OWN=1", cores.UnitEnvEntry(7, "daemon#00")}; !slices.Equal(e.envs["daemon#00"], want) {
		t.Fatalf("the unit's environment = %v, want %v", e.envs["daemon#00"], want)
	}
	if !slices.Equal(cpu.taken, []string{"daemon#00"}) {
		t.Fatalf("taken = %v, want the unit's intervals taken once", cpu.taken)
	}
	for _, tt := range results[0].Tests {
		if !tt.HasCPU || tt.CPU != 1.5 {
			t.Fatalf("test %s: CPU %v (has %v), want 1.5", tt.Name, tt.CPU, tt.HasCPU)
		}
	}
	if results[0].Outcome != Passed {
		t.Fatalf("outcome = %v, want passed", results[0].Outcome)
	}
}

// EVERY UNIT IS TAGGED, measured or not: the CPU governor tells a
// just-started unit's use apart by its tag (cores.UnitEnv).
func TestRunTagsEveryUnitWhenItMeasuresNoTestsCPU(t *testing.T) {
	// Arrange
	s := spec("daemon#00", "daemon")
	e := &fakeExec{scripts: map[string]script{"daemon#00": {}}}
	r, _, _ := newRunner(t, 1, e)
	r.Pid = 7

	// Act
	if _, _, err := r.Run(context.Background(), []Spec{s}); err != nil {
		t.Fatal(err)
	}

	// Assert
	if want := []string{cores.UnitEnvEntry(7, "daemon#00")}; !slices.Equal(e.envs["daemon#00"], want) {
		t.Fatalf("the unit's environment = %v, want its tag", e.envs["daemon#00"])
	}
}

func TestRunFailsAPassingUnitWhoseTestsCPUCannotBeToldApart(t *testing.T) {
	// Arrange: one test says its start, another that took time does not.
	s := spec("daemon#00", "daemon")
	s.Tests = func([]byte, bool) ([]unitout.Test, error) {
		return []unitout.Test{{Name: "a", Start: time.Unix(1_800_000_000, 0), Seconds: 1}, {Name: "b", Seconds: 1}}, nil
	}
	r, _, errOut := newRunner(t, 1, &fakeExec{scripts: map[string]script{"daemon#00": {usage: Usage{CPU: 2}}}})
	r.CPU = &fakeUnitCPU{}

	// Act
	results, _, err := r.Run(context.Background(), []Spec{s})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if results[0].Outcome != Failed || results[0].Exit != 1 {
		t.Fatalf("outcome = %v exit %d, want failed with 1", results[0].Outcome, results[0].Exit)
	}
	for _, tt := range results[0].Tests {
		if tt.HasCPU {
			t.Fatalf("test %s was given CPU after the refusal", tt.Name)
		}
	}
	for _, part := range []string{"ERROR", "unit daemon#00 (daemon)", "cannot be told apart", "2 tests", "2.000s CPU"} {
		if !strings.Contains(errOut.String(), part) {
			t.Fatalf("log %q does not say %q", errOut.String(), part)
		}
	}
}

// A RUN THAT MEASURES NO TEST'S CPU still tags its units, for the CPU
// governor (TestRunTagsEveryUnitWhenItMeasuresNoTestsCPU), and gives no test
// a CPU share.
func TestRunWithoutCPUGivesNoTestCPU(t *testing.T) {
	// Arrange
	s := spec("daemon#00", "daemon")
	s.Tests = func([]byte, bool) ([]unitout.Test, error) {
		return []unitout.Test{{Name: "a", Seconds: 1}}, nil
	}
	e := &fakeExec{scripts: map[string]script{"daemon#00": {usage: Usage{CPU: 2}}}}
	r, _, _ := newRunner(t, 1, e)

	// Act
	results, _, err := r.Run(context.Background(), []Spec{s})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if results[0].Tests[0].HasCPU {
		t.Fatalf("test CPU %v; want no CPU share", results[0].Tests[0].HasCPU)
	}
}

func TestRunGivesAMeasuredUnitItsCPUByProgram(t *testing.T) {
	// Arrange: one interval of two programs, and the rest the unit's wait
	// accounting holds beyond it.
	t0 := time.Unix(1_800_000_000, 0)
	s := spec("daemon#00", "daemon")
	e := &fakeExec{scripts: map[string]script{"daemon#00": {usage: Usage{CPU: 4}}}}
	cpu := &fakeUnitCPU{slices: map[string][]testtimes.CPUSlice{"daemon#00": {{From: t0, To: t0.Add(time.Second), CPU: 3,
		Programs: map[string]float64{testtimes.ProgramDaemon: 2, testtimes.ProgramTestBinary: 1}}}}}
	r, _, _ := newRunner(t, 1, e)
	r.CPU = cpu

	// Act
	results, _, err := r.Run(context.Background(), []Spec{s})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{testtimes.ProgramDaemon: 2, testtimes.ProgramTestBinary: 1, testtimes.ProgramUnsampled: 1}
	if !reflect.DeepEqual(results[0].Programs, want) {
		t.Fatalf("Programs = %v, want %v", results[0].Programs, want)
	}
}

func TestRunReadsTheUnitsPhaseCPU(t *testing.T) {
	// Arrange: the unit's harness wrote two phases.
	path := filepath.Join(t.TempDir(), "phases.jsonl")
	body := `{"phase":"harness_setup","cpu_seconds":0.5}` + "\n" + `{"phase":"daemon_boot_fresh","cpu_seconds":1.25}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	s := spec("daemon#00", "daemon")
	s.Phases = path
	r, _, _ := newRunner(t, 1, &fakeExec{scripts: map[string]script{"daemon#00": {}}})

	// Act
	results, _, err := r.Run(context.Background(), []Spec{s})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{testenv.PhaseHarnessSetup: 0.5, testenv.PhaseDaemonBootFresh: 1.25}
	if results[0].Outcome != Passed || !reflect.DeepEqual(results[0].Phases, want) {
		t.Fatalf("outcome %v, Phases = %v; want passed with %v", results[0].Outcome, results[0].Phases, want)
	}
}

func TestRunFailsAPassingUnitWhosePhaseCPUCannotBeRead(t *testing.T) {
	// Arrange: a phase outside the vocabulary.
	path := filepath.Join(t.TempDir(), "phases.jsonl")
	if err := os.WriteFile(path, []byte(`{"phase":"other","cpu_seconds":1}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := spec("daemon#00", "daemon")
	s.Phases = path
	r, _, errOut := newRunner(t, 1, &fakeExec{scripts: map[string]script{"daemon#00": {}}})

	// Act
	results, _, err := r.Run(context.Background(), []Spec{s})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if results[0].Outcome != Failed || results[0].Exit != 1 || results[0].Phases != nil {
		t.Fatalf("outcome = %v exit %d phases %v, want failed with 1 and no phases", results[0].Outcome, results[0].Exit, results[0].Phases)
	}
	for _, part := range []string{"ERROR", "unit daemon#00 (daemon)", "phase CPU the runner cannot read", path} {
		if !strings.Contains(errOut.String(), part) {
			t.Fatalf("log %q does not say %q", errOut.String(), part)
		}
	}
}

func TestRunReadsTheUnitsTimerCensus(t *testing.T) {
	waited := census.Count{Kind: census.Timer, Site: "zettel/x.wait", Fires: 2, Waited: 3 * time.Second, Longest: 2 * time.Second}
	good := `{"kind":"timer","site":"zettel/x.wait","fires":2,"waited_ns":3000000000,"longest_ns":2000000000}` + "\n"
	bad := `{"kind":"other","site":"zettel/x.wait","fires":2,"waited_ns":1}` + "\n"
	for _, tc := range []struct {
		name    string
		body    string
		exit    int
		want    []census.Count
		outcome Outcome
		logged  bool
	}{
		{name: "a passing unit's timers are read", body: good, want: []census.Count{waited}, outcome: Passed},
		{name: "a failed unit's timers are read", body: good, exit: 1, want: []census.Count{waited}, outcome: Failed},
		{name: "a unit no timer ran out in has none", outcome: Passed},
		{name: "a passing unit whose census cannot be read fails", body: bad, outcome: Failed, logged: true},
		{name: "a failed unit whose census cannot be read stays failed", body: bad, exit: 1, outcome: Failed, logged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			path := filepath.Join(t.TempDir(), "timers.jsonl")
			if tc.body != "" {
				if err := os.WriteFile(path, []byte(tc.body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			s := spec("daemon#00", "daemon")
			s.Timers = path
			r, out, errOut := newRunner(t, 1, &fakeExec{scripts: map[string]script{"daemon#00": {exit: tc.exit}}})

			// Act.
			results, _, err := r.Run(context.Background(), []Spec{s})

			// Assert.
			if err != nil {
				t.Fatal(err)
			}
			if results[0].Outcome != tc.outcome || !reflect.DeepEqual(results[0].Timers, tc.want) {
				t.Fatalf("outcome %v, Timers = %+v; want %v with %+v", results[0].Outcome, results[0].Timers, tc.outcome, tc.want)
			}
			logged := strings.Contains(errOut.String(), "unit daemon#00 (daemon) wrote a timer census the runner cannot read") && strings.Contains(errOut.String(), path)
			if logged != tc.logged {
				t.Fatalf("log %q says the census was unreadable: %v, want %v", errOut.String(), logged, tc.logged)
			}
			told := strings.Contains(out.String()+errOut.String(), "unit daemon#00 [daemon] sat through 3s in 2 waits (timer, the longest 2s) at zettel/x.wait")
			if told != (tc.want != nil) {
				t.Fatalf("the log tells the wait: %v, want %v; log %q", told, tc.want != nil, out.String()+errOut.String())
			}
		})
	}
}

func TestAPassingUnitOfUnitTestsMaySitThroughNoLongWait(t *testing.T) {
	census := func(kind, longest string) string {
		return `{"kind":"` + kind + `","site":"zettel/x.wait","fires":1,"waited_ns":` + longest + `,"longest_ns":` + longest + "}\n"
	}
	const said = "1.05s (timeout) at zettel/x.wait"
	for _, tc := range []struct {
		name     string
		unitTier bool
		body     string
		exit     int
		outcome  Outcome
		// refused is whether the run says that the unit's waits are.
		refused bool
	}{
		{name: "a long wait fails it", unitTier: true, body: census("timeout", "1050000000"), outcome: Failed, refused: true},
		{name: "a short one does not", unitTier: true, body: census("timeout", "300000000"), outcome: Passed},
		{name: "one no wait ran out in passes", unitTier: true, outcome: Passed},
		{name: "a unit of any other tests may sit through one", body: census("timeout", "1050000000"), outcome: Passed},
		{name: "a unit that failed is told nothing more", unitTier: true, body: census("timeout", "1050000000"), exit: 3, outcome: Failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			path := filepath.Join(t.TempDir(), "timers.jsonl")
			if err := os.WriteFile(path, []byte(tc.body), 0o644); err != nil {
				t.Fatal(err)
			}
			s := spec("daemon#00", "daemon")
			s.Timers, s.UnitTier = path, tc.unitTier
			r, out, errOut := newRunner(t, 1, &fakeExec{scripts: map[string]script{"daemon#00": {exit: tc.exit}}})

			// Act.
			results, _, err := r.Run(context.Background(), []Spec{s})

			// Assert.
			if err != nil {
				t.Fatal(err)
			}
			wantExit := tc.exit
			if tc.refused {
				wantExit = 1
			}
			if results[0].Outcome != tc.outcome || results[0].Exit != wantExit {
				t.Fatalf("outcome %v exit %d, want %v with %d", results[0].Outcome, results[0].Exit, tc.outcome, wantExit)
			}
			logged := strings.Contains(errOut.String(), "unit daemon#00 (daemon) passed but its waits are refused") && strings.Contains(errOut.String(), said)
			shown := strings.Contains(out.String(), "unit daemon#00: a unit test may sit through no wait of 1s or more") && strings.Contains(out.String(), "docs/optimization/WAITS.md")
			if logged != tc.refused || shown != tc.refused {
				t.Fatalf("the refusal is logged %v and in the unit's output %v, want both %v; log %q, output %q", logged, shown, tc.refused, errOut.String(), out.String())
			}
		})
	}
}

// fakeUsed answers a unit's CPU so far from a script of readings, one per
// ask, and ends the held unit (hold) once the readings run out, as a starved
// unit finishing after it was let run on. Each ask finds the unit watched for
// every longer than the last, by one more read. The first unseen asks find no
// process of it, each unseenReads reads after the last.
type fakeUsed struct {
	mu       sync.Mutex
	readings []float64
	every    time.Duration
	unseen   int
	// unseenReads is how many reads pass between two asks that do not find it.
	unseenReads int
	reads       int
	err         error
	asked       int
	hold        chan struct{}
	once        sync.Once
}

func (f *fakeUsed) Used(string) (UnitUse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return UnitUse{}, f.err
	}
	if f.unseen > 0 {
		f.unseen--
		f.reads += f.unseenReads
		return UnitUse{Reads: f.reads}, fmt.Errorf("unit u: %w", ErrUnitUnseen)
	}
	v := f.readings[min(f.asked, len(f.readings)-1)]
	f.asked++
	if f.asked >= len(f.readings) && f.hold != nil {
		f.once.Do(func() { close(f.hold) })
	}
	return UnitUse{CPU: v, Moved: v, Seen: time.Duration(f.asked) * f.every}, nil
}

func TestRunDecidesAUnitPastItsWallBoundByTheCPUItUsed(t *testing.T) {
	ramp := make([]float64, 10)
	for i := range ramp {
		ramp[i] = float64(i + 1)
	}
	tests := []struct {
		name        string
		expectedCPU float64
		readings    []float64
		// every is how much longer each reading has watched the unit than the
		// last: its expected time, 12s, when zero.
		every time.Duration
		// unseen is how many asks find no process of the unit, unseenReads the
		// reads taken between two of them.
		unseen, unseenReads int
		readErr             error
		fires               int
		// finishes is whether the unit ends by itself after its last reading.
		finishes bool
		killed   bool
		wantLog  string
		wantOut  string
	}{
		{name: "starved of CPU, it is let run on and passes", expectedCPU: 10, readings: []float64{14}, fires: 1, finishes: true, wantLog: "the host starved it and it runs on"},
		{name: "past its CPU limit, it is killed", expectedCPU: 10, readings: []float64{51}, fires: 1, killed: true, wantLog: "used 51.0s of CPU, past its CPU limit of 50.0s (5 times its expected 10.0s", wantOut: "unit u was KILLED: it used 51.0s of CPU"},
		{name: "hung, using no CPU in the last window, it is killed", expectedCPU: 10, readings: []float64{14, 14}, fires: 2, killed: true, wantLog: "hung: past its time limit of 1m0s (expected 12s) it used 0.00s of CPU in the last 12s, 14.0s in all", wantOut: "unit u was KILLED: it hung"},
		{name: "read twice too close together to tell, it is judged by the next read", expectedCPU: 10, readings: []float64{14, 14, 14}, every: 5 * time.Second, fires: 3, killed: true, wantLog: "was watched for only 5s since the last check, too short to tell whether it hangs, so it runs on", wantOut: "it used 0.00s of CPU in the last 10s, 14.0s in all"},
		{name: "found by no read yet, it is let run on and passes", expectedCPU: 10, unseen: 1, readings: []float64{1}, fires: 2, finishes: true, wantLog: "unit u (s) passed its time limit of 1m0s (expected 12s) before its CPU was read, so it runs on: unit u: no process of the unit was found by any read"},
		{name: "watched for just under its expected time, it is judged", expectedCPU: 10, readings: []float64{14, 14}, every: 6 * time.Second, fires: 2, killed: true, wantLog: "hung: past its time limit of 1m0s (expected 12s) it used 0.00s of CPU in the last 6s, 14.0s in all"},
		{name: "still found by none after two more reads, it is let run on and passes", expectedCPU: 10, unseen: 3, unseenReads: 1, readings: []float64{1}, fires: 4, finishes: true, wantLog: "the host starved it and it runs on"},
		{name: "still found by none after three more reads, it is killed as unreadable", expectedCPU: 10, unseen: 4, unseenReads: 1, readings: []float64{1}, fires: 4, killed: true, wantLog: "passed its time limit of 1m0s and its CPU cannot be read, so it is killed: unit u: no process of the unit was found by any read", wantOut: "unit u was KILLED: it ran past its time limit of 1m0s"},
		{name: "found by no read while none is taken, it is killed at its hard wall limit", expectedCPU: 10, unseen: 11, readings: []float64{0}, fires: 11, killed: true, wantLog: "ran past its hard wall limit of 3m0s (3 times its time limit of 1m0s, expected 12s), its CPU never read: unit u: no process of the unit was found by any read", wantOut: "unit u was KILLED: it ran past its hard wall limit"},
		{name: "trickling CPU, it is killed at its hard wall limit", expectedCPU: 10, readings: ramp, fires: 11, killed: true, wantLog: "ran past its hard wall limit of 3m0s (3 times its time limit of 1m0s, expected 12s), having used 10.0s of CPU against an expected 10.0s", wantOut: "unit u was KILLED: it ran past its hard wall limit"},
		{name: "its CPU unknown, it is killed at its wall bound", expectedCPU: 0, readings: []float64{1}, fires: 1, killed: true, wantLog: "ran past its time limit of 1m0s (5 times its expected 12s) and is killed", wantOut: "unit u was KILLED: it ran past its time limit of 1m0s"},
		{name: "its CPU unreadable, it is killed and the read error is logged", expectedCPU: 10, readErr: errors.New("scan refused"), fires: 1, killed: true, wantLog: "passed its time limit of 1m0s and its CPU cannot be read, so it is killed: scan refused", wantOut: "unit u was KILLED: it ran past its time limit of 1m0s"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			hold := make(chan struct{})
			e := &fakeExec{scripts: map[string]script{"u": {hold: hold}}}
			r, out, errOut := newRunner(t, 1, e)
			used := &fakeUsed{readings: tc.readings, every: cmp.Or(tc.every, 12*time.Second), unseen: tc.unseen, unseenReads: tc.unseenReads, err: tc.readErr}
			if tc.finishes {
				used.hold = hold
			}
			r.Used = used
			fires := tc.fires
			r.Clock.(*clocktest.Fake).ElapseWhen(func(time.Duration) bool {
				fires--
				return fires >= 0
			})
			sp := spec("u", "s")
			sp.ExpectedCPU = tc.expectedCPU

			// Act
			results, _, err := r.Run(context.Background(), []Spec{sp})

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if got := results[0].TimedOut; got != tc.killed {
				t.Fatalf("TimedOut = %v, want %v", got, tc.killed)
			}
			if got := slices.Equal(e.killed, []string{"u"}); got != tc.killed {
				t.Fatalf("killed = %v, want killed %v", e.killed, tc.killed)
			}
			if !tc.killed && results[0].Outcome != Passed {
				t.Fatalf("outcome = %v, want passed", results[0].Outcome)
			}
			all := errOut.String() + out.String()
			if !strings.Contains(all, tc.wantLog) {
				t.Fatalf("run log = %q, want it to contain %q", all, tc.wantLog)
			}
			if tc.wantOut != "" && !strings.Contains(out.String(), tc.wantOut) {
				t.Fatalf("unit output = %q, want %q", out.String(), tc.wantOut)
			}
			if tc.killed && !strings.Contains(errOut.String(), "ERROR: unit u (s)") {
				t.Fatalf("error log = %q, want the kill logged as an ERROR naming the unit", errOut.String())
			}
		})
	}
}

// longSpec is a unit held to the idle window: expected to take two minutes at
// half a core, and bounded at ten.
func longSpec(id string) Spec {
	s := spec(id, "s")
	s.Expected, s.Bound, s.ExpectedCPU, s.CoresMeasured = 2*time.Minute, 10*time.Minute, 60, true
	return s
}

func TestIdleWindowWatchesOnlyAUnitExpectedToUseCPU(t *testing.T) {
	tests := []struct {
		name string
		spec func(*Spec)
		// unread runs the unit with nothing to read its CPU.
		unread bool
		want   bool
		// wantWindow is IdleWindow when zero.
		wantWindow time.Duration
	}{
		{name: "a unit expected to use CPU", spec: func(*Spec) {}, want: true},
		{name: "one at the least CPU that is watched", spec: func(s *Spec) { s.ExpectedCPU = 2.4 }, want: true},
		{name: "one that waits by design", spec: func(s *Spec) { s.ExpectedCPU = 2.3 }},
		{name: "one whose expected CPU is not known", spec: func(s *Spec) { s.ExpectedCPU = 0 }},
		{name: "one whose cores were never measured, for longer", spec: func(s *Spec) { s.CoresMeasured = false }, want: true, wantWindow: UnmeasuredIdleWindow},
		{name: "one never measured whose limit comes within that", spec: func(s *Spec) { s.CoresMeasured, s.Bound = false, UnmeasuredIdleWindow }, wantWindow: UnmeasuredIdleWindow},
		{name: "one whose limit comes within the window", spec: func(s *Spec) { s.Bound = IdleWindow }},
		{name: "any unit when no CPU is read", spec: func(*Spec) {}, unread: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			r, _, _ := newRunner(t, 1, &fakeExec{})
			if !tc.unread {
				r.Used = &fakeUsed{readings: []float64{0}}
			}
			s := longSpec("u")
			tc.spec(&s)

			// Act and assert
			window, got := r.idleWindow(s)
			if want := cmp.Or(tc.wantWindow, IdleWindow); got != tc.want || window != want {
				t.Fatalf("idleWindow = %v, %v; want %v, %v", window, got, want, tc.want)
			}
		})
	}
}

// useRead is one answer of usedReads.
type useRead struct {
	use UnitUse
	err error
}

// usedReads answers a unit's use from a script, one per ask.
type usedReads struct{ reads []useRead }

func (u *usedReads) Used(string) (UnitUse, error) {
	next := u.reads[0]
	u.reads = u.reads[1:]
	return next.use, next.err
}

func TestIdleWatchTellsAHungUnitFromEveryOther(t *testing.T) {
	read := func(seen time.Duration, cpu, moved float64) useRead {
		return useRead{use: UnitUse{CPU: cpu, Moved: moved, Seen: seen}}
	}
	refused := useRead{err: errors.New("scan refused")}
	const unread = "unit u (s) cannot be told from a hung one until its CPU is read, and is held to its time limit of 10m0s alone: scan refused"
	tests := []struct {
		name  string
		reads []useRead
		// hungAt is which check answers that the unit hangs, 0 for none.
		hungAt     int
		wantReason string
		// wantErrors is how many times the unreadable CPU is logged.
		wantErrors int
	}{
		{name: "no CPU over the window", reads: []useRead{read(0, 30, 30), read(90*time.Second, 30.1, 30.1), read(180*time.Second, 30.1, 30.1)}, hungAt: 3,
			wantReason: "hung: it used 0.10s of CPU in the last 3m0s, 30.1s in all (expected to take 2m0s, time limit 10m0s)"},
		{name: "no CPU from its first read on", reads: []useRead{read(0, 0, 0), read(3*time.Minute, 0, 0)}, hungAt: 2, wantReason: "hung: it used 0.00s of CPU"},
		{name: "short of the window", reads: []useRead{read(0, 30, 30), read(179*time.Second, 30, 30)}},
		{name: "a trickle that adds up to the least a working unit uses", reads: []useRead{read(0, 30, 30), read(2*time.Minute, 30.2, 30.2), read(170*time.Second, 30.4, 30.4), read(5*time.Minute, 30.4, 30.4)}},
		{name: "idle again after it worked", reads: []useRead{read(0, 30, 30), read(time.Minute, 40, 40), read(200*time.Second, 40, 40), read(4*time.Minute, 40, 40)}, hungAt: 4, wantReason: "hung: it used 0.00s of CPU in the last 3m0s, 40.0s in all"},
		{name: "the same read answered again, from a reader that fell behind", reads: []useRead{read(0, 30, 30), read(time.Second, 30, 30), read(time.Second, 30, 30), read(time.Second, 30, 30)}},
		{name: "its CPU fell as a child it has yet to reap exited", reads: []useRead{read(0, 30, 30), read(3*time.Minute, 10, 50)}},
		{name: "never read", reads: []useRead{refused, refused, refused}, wantErrors: 1},
		{name: "unread for a while, its idle stretch starts over", reads: []useRead{read(0, 30, 30), refused, read(4*time.Minute, 30, 30), refused, read(8*time.Minute, 30, 30)}, wantErrors: 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			r, _, errOut := newRunner(t, 1, &fakeExec{})
			r.Used = &usedReads{reads: tc.reads}
			w := idleWatch{r: r, s: longSpec("u"), window: IdleWindow}

			// Act
			hungAt, reason := 0, ""
			for i := range tc.reads {
				if why, hung := w.check(); hung {
					hungAt, reason = i+1, why
					break
				}
			}

			// Assert
			if hungAt != tc.hungAt || !strings.HasPrefix(reason, tc.wantReason) {
				t.Fatalf("hung at check %d (%q), want %d (%q)", hungAt, reason, tc.hungAt, tc.wantReason)
			}
			if got := strings.Count(errOut.String(), unread); got != tc.wantErrors {
				t.Fatalf("the unreadable CPU was logged %d times, want %d:\n%s", got, tc.wantErrors, errOut)
			}
		})
	}
}

func TestRunKillsAUnitThatHangsInsideItsTimeLimit(t *testing.T) {
	// Arrange: the unit works up to its first poll, then hangs.
	e := &fakeExec{scripts: map[string]script{"u": {hold: make(chan struct{})}}}
	r, out, errOut := newRunner(t, 1, e)
	r.Used = &usedReads{reads: []useRead{
		{use: UnitUse{CPU: 30, Moved: 30, Seen: IdlePoll}},
		{use: UnitUse{CPU: 30, Moved: 30, Seen: IdlePoll + IdleWindow}},
	}}
	clk := r.Clock.(*clocktest.Fake)
	var results []Result
	var err error
	done := make(chan struct{})

	// Act: the first poll comes, and then the next.
	go func() {
		defer close(done)
		results, _, err = r.Run(context.Background(), []Spec{longSpec("u")})
	}()
	clk.AwaitAsked(10 * time.Minute)
	clk.Advance(IdlePoll)
	clk.AwaitAsked(IdlePoll)
	clk.Advance(IdlePoll)
	<-done

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if !results[0].TimedOut || results[0].Outcome != Failed || !slices.Equal(e.killed, []string{"u"}) {
		t.Fatalf("results = %+v, killed %v; want the unit killed and failed", results, e.killed)
	}
	if want := []time.Duration{IdlePoll, 10 * time.Minute, IdlePoll}; !slices.Equal(clk.Asked(), want) {
		t.Fatalf("timers asked %v, want %v: a poll from the unit's start, its limit once, the next poll", clk.Asked(), want)
	}
	if want := "ERROR: unit u (s) hung: it used 0.00s of CPU in the last 3m0s"; !strings.Contains(errOut.String(), want) {
		t.Fatalf("error log = %q, want %q", errOut.String(), want)
	}
	if want := "unit u was KILLED: it hung"; !strings.Contains(out.String(), want) {
		t.Fatalf("unit output = %q, want the kill said where the unit's output is read", out.String())
	}
}

func TestRunLetsAWorkingUnitRunOnPastItsPolls(t *testing.T) {
	// Arrange: the unit works between its two polls, and ends once the third
	// is asked for.
	hold := make(chan struct{})
	e := &fakeExec{scripts: map[string]script{"u": {hold: hold}}}
	r, _, errOut := newRunner(t, 1, e)
	r.Used = &usedReads{reads: []useRead{
		{use: UnitUse{CPU: 30, Moved: 30, Seen: IdlePoll}},
		{use: UnitUse{CPU: 60, Moved: 60, Seen: IdlePoll + IdleWindow}},
	}}
	clk := r.Clock.(*clocktest.Fake)
	var results []Result
	var err error
	done := make(chan struct{})

	// Act: two polls come, and the unit ends once the third is asked for.
	go func() {
		defer close(done)
		results, _, err = r.Run(context.Background(), []Spec{longSpec("u")})
	}()
	clk.AwaitAsked(10 * time.Minute)
	clk.Advance(IdlePoll)
	clk.AwaitAsked(IdlePoll)
	clk.Advance(IdlePoll)
	clk.AwaitAsked(IdlePoll)
	close(hold)
	<-done

	// Assert
	if err != nil || results[0].Outcome != Passed || len(e.killed) != 0 || errOut.Len() != 0 {
		t.Fatalf("results = %+v, %v, killed %v, errors %q; want the unit passed", results, err, e.killed, errOut)
	}
}

func TestAStoppedRunNamesTheUnitsItWasWaitingFor(t *testing.T) {
	tests := []struct {
		name string
		used UnitCPUUsed
		want string
	}{
		{name: "with the CPU each had used", used: &fakeUsed{readings: []float64{0.1}}, want: "hang for 1s (expected 12s, 0.1s of CPU used)"},
		{name: "saying when a unit's CPU cannot be read", used: &fakeUsed{err: errors.New("scan refused")}, want: "hang for 1s (expected 12s, its CPU unreadable: scan refused)"},
		{name: "without a CPU nobody reads", want: "hang for 1s (expected 12s)"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a unit that printed how far it got and then hangs.
			e := &fakeExec{scripts: map[string]script{"hang": {output: "got as far as step 3\n", hold: make(chan struct{})}}}
			started := make(chan string, 1)
			e.onStart = func(id string) { started <- id }
			r, out, errOut := newRunner(t, 1, e)
			r.Used = tc.used
			ctx, cancel := context.WithCancel(context.Background())
			result := make(chan error)
			go func() {
				_, _, err := r.Run(ctx, []Spec{spec("hang", "s")})
				result <- err
			}()
			<-started
			r.Clock.(*clocktest.Fake).Advance(time.Second)

			// Act
			cancel()
			err := <-result

			// Assert
			want := "with 1 units still running: " + tc.want
			if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), want) {
				t.Fatalf("Run error = %v, want the cancellation, %s", err, want)
			}
			if !strings.Contains(errOut.String(), "ERROR: the run is stopped "+want) {
				t.Fatalf("error log = %q, want the units it was waiting for", errOut.String())
			}
			if !strings.Contains(out.String(), "unit hang [s] output:\ngot as far as step 3\n") {
				t.Fatalf("log = %q, want the stopped unit's output", out.String())
			}
		})
	}
}

func TestLeftRunningNamesTheLongestRunningUnitFirst(t *testing.T) {
	// Arrange
	r, _, _ := newRunner(t, 1, &fakeExec{})
	r.Clock = clocktest.NewFake(t, epoch.Add(time.Minute))
	byID := map[string]Spec{"a": spec("a", "s"), "b": spec("b", "s"), "c": spec("c", "s"), "ended": spec("ended", "s")}
	starts := map[string]time.Time{"a": epoch.Add(50 * time.Second), "b": epoch, "c": epoch.Add(50 * time.Second), "ended": epoch}
	running := map[string]Process{"c": nil, "a": nil, "b": nil}

	// Act
	got, none := r.leftRunning(byID, starts, running), r.leftRunning(byID, starts, nil)

	// Assert
	if want := "b for 1m0s (expected 12s); a for 10s (expected 12s); c for 10s (expected 12s)"; got != want {
		t.Fatalf("left running = %q, want %q", got, want)
	}
	if none != "none" {
		t.Fatalf("nothing left running = %q, want none", none)
	}
}

func TestAStoppedRunNamesTheUnitWaitingForItsCores(t *testing.T) {
	// Arrange: nothing runs yet; the one unit waits for its seats.
	c := newCores(0)
	c.waiting = make(chan string, 1)
	r, out, errOut := newRunnerOn(t, 1, c, &fakeExec{})
	ctx, cancel := context.WithCancel(context.Background())
	c.cutWith(ctx)
	result := make(chan error)
	go func() {
		_, _, err := r.Run(ctx, []Spec{spec("u", "s")})
		result <- err
	}()
	<-c.waiting

	// Act
	cancel()
	err := <-result

	// Assert
	if want := "with 0 units still running: none; unit u waited for its cores"; !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), want) || !strings.Contains(errOut.String(), want) {
		t.Fatalf("Run error = %v, log %q; want %q", err, errOut, want)
	}
	if want := "unit u waited to start when the run was stopped, and never did"; !strings.Contains(out.String(), want) {
		t.Fatalf("log = %q, want the wait's own end told: %q", out, want)
	}
}

func TestReportStoppedShowsWhatTheUnitPrinted(t *testing.T) {
	// Arrange: a unit that cannot be waited on, whose suite trims its output.
	r, out, errOut := newRunner(t, 1, &fakeExec{})
	s := spec("u", "s")
	s.Display = func(b []byte, passed bool) []byte {
		return []byte(fmt.Sprintf("trimmed, passed %v: %s", passed, b))
	}

	// Act
	r.reportStopped(s, completion{id: "u", err: errors.New("wait refused"), output: bytes.NewBufferString("step 3")})

	// Assert
	if want := "unit u [s] output:\ntrimmed, passed false: step 3\n[zettel-tests] unit u (s) was stopped with the run, so it has no verdict\n"; !strings.Contains(runline.Unstamped(out.String()), want) {
		t.Fatalf("log = %q, want %q", out, want)
	}
	if want := "ERROR: unit u (s) could not be waited on as the run was stopped: wait refused"; !strings.Contains(errOut.String(), want) {
		t.Fatalf("error log = %q, want %q", errOut, want)
	}
}

// saidCut is a run's context that is cut once cut is set, and whose Done never
// closes: the runner learns of the cut from the answered hold alone, where a
// real context would race the two.
type saidCut struct {
	context.Context
	cut atomic.Bool
}

func (c *saidCut) Err() error {
	if c.cut.Load() {
		return context.Canceled
	}
	return nil
}

// cutCores cuts the run as a unit waits for its cores, and answers the hold
// with err, or grants it for a nil one and records what was given back.
type cutCores struct {
	ctx *saidCut
	err error
	// unpicked fails the ask before a unit was picked.
	unpicked bool
	released []string
}

func (c *cutCores) Leave() error { return nil }

func (c *cutCores) Ended(string, float64) error { return nil }

func (c *cutCores) Next(a cores.Ask) (cores.Grant, error) {
	c.ctx.cut.Store(true)
	if c.unpicked {
		return cores.Grant{}, c.err
	}
	u, _ := a.Seats()
	if c.err != nil {
		return cores.Grant{Unit: u}, c.err
	}
	return cores.Grant{Unit: u, Release: func() error { c.released = append(c.released, u.ID); return nil }}, nil
}

func TestRunStartsNothingOnAnAnswerThatCameWithTheCut(t *testing.T) {
	cutShort := fmt.Errorf("hold a seat for u: %w", seats.ErrCut)
	tests := []struct {
		name     string
		err      error
		unpicked bool
		// wantOut and wantErr are what the run's log and its error log say.
		wantOut, wantErr string
		wantReleased     []string
	}{
		{name: "the wait the cut ended", err: cutShort, wantOut: "unit u waited to start when the run was stopped, and never did: hold a seat for u: "},
		{name: "the trim the cut ended", err: fmt.Errorf("trim the cache, as %w: %w", ErrStopped, errors.New("signal: killed")), wantOut: "unit u waited to start when the run was stopped, and never did: trim the cache, as the run was stopped: signal: killed"},
		{name: "a failure beside the cut", err: errors.Join(cutShort, errors.New("ledger refused")), wantErr: "ERROR: unit u waited to start when the run was stopped, and its wait failed: hold a seat for u: "},
		{name: "the seats themselves", wantOut: "unit u got its cores as the run was stopped, so they go back and it never started", wantReleased: []string{"u"}},
		{name: "a wait the cut ended with no unit picked", unpicked: true, err: cutShort},
		{name: "a failure beside the cut with no unit picked", unpicked: true, err: errors.Join(cutShort, errors.New("ledger refused")), wantErr: "ERROR: the run's wait for cores failed as it was stopped: hold a seat for u: "},
		{name: "no unit that may be asked for", unpicked: true, err: cores.ErrNoUnit},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			ctx := &saidCut{Context: context.Background()}
			e := &fakeExec{}
			r, out, errOut := newRunner(t, 1, e)
			c := &cutCores{ctx: ctx, err: tc.err, unpicked: tc.unpicked}
			r.Cores = c

			// Act
			results, _, err := r.Run(ctx, []Spec{spec("u", "s")})

			// Assert
			if want := "with 0 units still running: none; unit u waited for its cores"; !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), want) {
				t.Fatalf("Run error = %v, want the cancellation, %s", err, want)
			}
			if len(results) != 0 || len(e.started) != 0 {
				t.Fatalf("results %v, started %v; want a unit that never ran reported nowhere", results, e.started)
			}
			if !slices.Equal(c.released, tc.wantReleased) {
				t.Fatalf("released %v, want %v", c.released, tc.wantReleased)
			}
			if !strings.Contains(out.String(), tc.wantOut) || !strings.Contains(errOut.String(), tc.wantErr) {
				t.Fatalf("log = %q, errors %q; want %q and %q", out, errOut, tc.wantOut, tc.wantErr)
			}
			if got := strings.Contains(errOut.String(), "waited to start") || strings.Contains(errOut.String(), "wait for cores failed"); got != (tc.wantErr != "") {
				t.Fatalf("error log = %q; want a failed wait there, and only that", errOut)
			}
		})
	}
}

// budgetCores hands out a budget of cores, as the host does while its CPU
// governor is off, on a clock that stands still.
type budgetCores struct {
	mu     sync.Mutex
	budget float64
	held   map[string]sched.Holding
	most   float64
	// gone tells an ask that waits that cores were given back.
	gone chan struct{}
	// waits, when set, is told the head each time an ask begins to wait.
	waits func(head string)
}

func newBudgetCores(budget float64) *budgetCores {
	return &budgetCores{budget: budget, held: map[string]sched.Holding{}, gone: make(chan struct{}, 1)}
}

// put holds cores until give, for a unit of another run that states no end.
func (c *budgetCores) put(id string, cores float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.held[id] = sched.Holding{Cores: cores, Ends: math.Inf(1)}
}

func (c *budgetCores) give(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.held, id)
	select {
	case c.gone <- struct{}{}:
	default:
	}
}

func (c *budgetCores) pick(a cores.Ask) (sched.Unit, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	room := sched.Room{Budget: c.budget}
	total := 0.0
	for _, h := range c.held {
		room.Held = append(room.Held, h)
		total += h.Cores
	}
	u, _, ok := a.Budget(room, 0)
	if ok {
		c.held[u.ID] = sched.Holding{Cores: u.Cost(), Ends: u.Est}
		c.most = max(c.most, total+u.Cost())
	}
	return u, ok
}

func (c *budgetCores) Leave() error { return nil }

func (c *budgetCores) Ended(string, float64) error { return nil }

func (c *budgetCores) Next(a cores.Ask) (cores.Grant, error) {
	for {
		if u, ok := c.pick(a); ok {
			return cores.Grant{Unit: u, Release: func() error { c.give(u.ID); return nil }}, nil
		}
		if c.waits != nil {
			c.waits(a.Head())
		}
		select {
		case <-c.gone:
		case <-a.Changed:
		}
	}
}

func TestRunStartsWhatFitsTheBudgetWhateverItsSlots(t *testing.T) {
	// Arrange: eight units of half a core and two slots each, on four cores
	// and eleven slots, each running until all eight do.
	var specs []Spec
	scripts := map[string]script{}
	together := make(chan struct{})
	for i := range 8 {
		s := spec(fmt.Sprintf("u%d", i), "s")
		s.Slots, s.Unit.Cores = 2, 0.5
		specs = append(specs, s)
		scripts[s.ID] = script{hold: together}
	}
	e := &fakeExec{scripts: scripts}
	var started atomic.Int32
	e.onStart = func(string) {
		if started.Add(1) == int32(len(specs)) {
			close(together)
		}
	}
	r, _, _ := newRunner(t, 11, e)
	c := newBudgetCores(4)
	r.Cores, r.Plan = c, sched.CoreBudget(4)

	// Act
	results, _, err := r.Run(context.Background(), specs)

	// Assert
	if err != nil || len(results) != len(specs) || c.most != 4 {
		t.Fatalf("Run = %d results, %v, %v cores at most; want all eight side by side on 4", len(results), err, c.most)
	}
}

func TestRunWeighsAUnitThatBecameReadyWhileItsHeadWaits(t *testing.T) {
	// Arrange: another run holds one of four cores, so "wide" cannot start,
	// and "small" becomes ready only once "first" has ended.
	wide, first, small := spec("wide", "s"), spec("first", "s"), spec("small", "s", "first")
	wide.Est, wide.Unit.Cores = 100, 4
	waiting := make(chan struct{})
	e := &fakeExec{scripts: map[string]script{"first": {hold: waiting}}}
	c := newBudgetCores(4)
	c.put("theirs", 1)
	var once sync.Once
	c.waits = func(head string) {
		if head == "wide" {
			// The head waits with its first still running.
			once.Do(func() { close(waiting) })
		}
	}
	e.onStart = func(id string) {
		if id == "small" {
			c.give("theirs")
		}
	}
	r, _, _ := newRunner(t, 4, e)
	r.Cores, r.Plan = c, sched.CoreBudget(4)

	// Act
	_, _, err := r.Run(context.Background(), []Spec{wide, first, small})

	// Assert
	if want := []string{"first", "small", "wide"}; err != nil || !slices.Equal(e.started, want) {
		t.Fatalf("started %v, %v; want %v", e.started, err, want)
	}
}

func TestRunFailsTheNextUnitOnAnAskThatFailedBeforeAnyWasPicked(t *testing.T) {
	// Arrange
	e := &fakeExec{}
	r, _, errOut := newRunner(t, 1, e)
	r.Cores.(*fakeCores).nextErr = errors.New("the ledger's directory is gone")
	first := spec("first", "a")
	first.Est = 9

	// Act
	results, suites, err := r.Run(context.Background(), []Spec{first, spec("second", "b")})

	// Assert
	if err != nil || len(results) != 2 || !slices.Equal(e.started, []string{"second"}) {
		t.Fatalf("results %+v, started %v, %v; want the first unit failed and the second run", results, e.started, err)
	}
	if suiteByName(suites, "a").Outcome != Failed || suiteByName(suites, "b").Outcome != Passed {
		t.Fatalf("suites = %+v; want a failed and b passed", suites)
	}
	if !strings.Contains(errOut.String(), "the ledger's directory is gone") {
		t.Fatalf("error log = %q; want the ask's failure", errOut)
	}
}

// killRecorder is a process that records its kill.
type killRecorder struct{ killed bool }

func (p *killRecorder) Wait() (int, Usage, error) { panic("killUnit waits on what it is given") }
func (p *killRecorder) Kill()                     { p.killed = true }

func TestKillUnitLetsAUnitsOwnEndStand(t *testing.T) {
	// Arrange: the unit ended by itself after the decision to kill it.
	r, _, errOut := newRunner(t, 1, &fakeExec{})
	ended := completion{id: "u", output: bytes.NewBufferString("ok\n")}
	waited := make(chan completion, 1)
	waited <- ended
	p := &killRecorder{}

	// Act
	got := r.killUnit(spec("u", "s"), p, waited, "hung")

	// Assert
	if got.timedOut || p.killed || got.output.String() != "ok\n" || errOut.Len() != 0 {
		t.Fatalf("completion = %+v (%q), killed %v, errors %q; want the unit's own end", got, got.output, p.killed, errOut)
	}
}

func TestARunWithNothingToAskForLeavesItsPlace(t *testing.T) {
	// Arrange: the second unit waits for the first, which ends only once the run
	// has given up its place.
	first, second := spec("first", "s"), spec("second", "s")
	second.Deps = []string{"first"}
	left := make(chan struct{})
	c := newCores(4)
	c.onLeave = sync.OnceFunc(func() { close(left) })
	r, _, _ := newRunnerOn(t, 4, c, &fakeExec{scripts: map[string]script{"first": {hold: left}}})

	// Act
	results, _, err := r.Run(context.Background(), []Spec{first, second})

	// Assert
	if err != nil || len(results) != 2 || c.leaves < 2 {
		t.Fatalf("Run = %d results, %v, leaving %d times; want both units, and the place given up as the first ran and at the end", len(results), err, c.leaves)
	}
}

func TestAPlaceTheRunCannotLeaveIsSaidAndFailsNoUnit(t *testing.T) {
	// Arrange
	c := newCores(4)
	c.leaveErr = errors.New("answered EIO")
	r, _, errOut := newRunnerOn(t, 4, c, &fakeExec{})

	// Act
	results, _, err := r.Run(context.Background(), []Spec{spec("u", "s")})

	// Assert
	if err != nil || len(results) != 1 || results[0].Outcome != Passed || !strings.Contains(errOut.String(), "the run could not leave the line for the host's cores, so others may wait until it ends: answered EIO") {
		t.Fatalf("Run = %+v, %v with the error log %q; want u passed and the failure said", results, err, errOut)
	}
}

// wideSpec is a unit that runs 3 abreast on a budget of 6 cores and 6 on one of
// 12.
func wideSpec() Spec {
	s := spec("m:build", "m")
	s.Env = []string{"GOFLAGS=-p=2", "GOMAXPROCS=2"}
	for _, n := range []int{3, 6} {
		w := Width{Wider: sched.Wider{Budget: float64(2 * n), Abreast: n, Est: 60 / float64(n), Cores: float64(n) / 2}, Env: []string{fmt.Sprintf("GOFLAGS=-p=%d", n)},
			Bound: time.Duration(n) * time.Hour, Expected: time.Duration(n) * time.Minute, ExpectedCPU: float64(n), CoresMeasured: true}
		s.Widths, s.Wider = append(s.Widths, w), append(s.Wider, w.Wider)
	}
	return s
}

func TestSpecAsItsGrant(t *testing.T) {
	tests := []struct {
		name    string
		abreast int
		wantEnv []string
		bound   time.Duration
		cores   float64
	}{
		{"on core seats", 0, []string{"GOFLAGS=-p=2", "GOMAXPROCS=2"}, time.Minute, 1},
		{"on the lower budget", 3, []string{"GOFLAGS=-p=2", "GOMAXPROCS=2", "GOFLAGS=-p=3"}, 3 * time.Hour, 1.5},
		{"on the higher", 6, []string{"GOFLAGS=-p=2", "GOMAXPROCS=2", "GOFLAGS=-p=6"}, 6 * time.Hour, 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s := wideSpec()

			// Act
			got := s.As(sched.Unit{ID: s.ID, Abreast: tt.abreast})

			// Assert
			if got.Abreast != tt.abreast || !reflect.DeepEqual(got.Env, tt.wantEnv) || got.Bound != tt.bound || got.Cores != tt.cores || got.CoresMeasured != (tt.abreast > 0) {
				t.Fatalf("As(%d abreast) = %+v, want env %v, bound %v and %v cores", tt.abreast, got, tt.wantEnv, tt.bound, tt.cores)
			}
			if !reflect.DeepEqual(s, wideSpec()) {
				t.Fatalf("As changed the spec it read: %+v", s)
			}
		})
	}
}

func TestSpecAsAWidthItHasNoPinsForPanics(t *testing.T) {
	defer func() {
		// Assert
		if r := fmt.Sprint(recover()); !strings.Contains(r, "unit m:build was given the cores to work on 5 packages at a time") {
			t.Fatalf("recovered %q, want the width it has no pins for", r)
		}
	}()

	// Act
	wideSpec().As(sched.Unit{ID: "m:build", Abreast: 5})
}

// startedSpecs keeps each spec it starts.
type startedSpecs struct {
	*fakeExec
	specs []Spec
}

func (e *startedSpecs) Start(s Spec, out *bytes.Buffer) (Process, error) {
	e.specs = append(e.specs, s)
	return e.fakeExec.Start(s, out)
}

func TestRunStartsAUnitAtTheWidthItsCoresAreFor(t *testing.T) {
	tests := []struct {
		name  string
		cores Cores
		want  int
		said  string
	}{
		{"on core seats", newCores(1 << 20), 0, ""},
		{"on a budget of 6", newBudgetCores(6), 3, "unit m:build (m) works on 3 packages at a time, for 1.5 cores"},
		{"on a budget of 12", newBudgetCores(12), 6, "unit m:build (m) works on 6 packages at a time, for 3.0 cores"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			e := &fakeExec{scripts: map[string]script{"m:build": {}}}
			r, out, _ := newRunner(t, 11, e)
			started := &startedSpecs{fakeExec: e}
			r.Exec, r.Cores = started, tt.cores
			want := wideSpec().As(sched.Unit{Abreast: tt.want})

			// Act
			results, _, err := r.Run(context.Background(), []Spec{wideSpec()})

			// Assert
			if err != nil || len(started.specs) != 1 || len(results) != 1 {
				t.Fatalf("Run = %v, %v having started %v; want the one unit run", results, err, started.specs)
			}
			got := started.specs[0]
			if env := append(slices.Clone(want.Env), cores.UnitEnvEntry(r.Pid, "m:build")); !reflect.DeepEqual(got.Env, env) {
				t.Errorf("started with %v, want %v", got.Env, env)
			}
			if s := results[0].Spec; s.Abreast != tt.want || s.Bound != want.Bound || s.Cores != want.Cores {
				t.Errorf("the result is of %+v, want the unit as it ran, %d abreast", s, tt.want)
			}
			if text := out.String(); !strings.Contains(text, tt.said) || (tt.said == "") == strings.Contains(text, "packages at a time") {
				t.Errorf("log = %q, want %q", text, tt.said)
			}
		})
	}
}

func TestRunRefusesAUnitWhoseWidthsAreNotWhatItsCoresAreGivenBy(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Spec)
		want   string
	}{
		{"cores for a width with no pins", func(s *Spec) { s.Widths = s.Widths[:1] }, "may be given cores for 2 wider ways to run and has pins for 1"},
		{"pins for another width", func(s *Spec) { s.Widths[1].Abreast = 5 }, "and has pins for"},
		{"a width with no time limit", func(s *Spec) { s.Widths[1].Bound = 0 }, "has no time limit working on 6 packages at a time"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			e := &fakeExec{scripts: map[string]script{"m:build": {}}}
			r, _, _ := newRunner(t, 11, e)
			s := wideSpec()
			tt.change(&s)

			// Act
			_, _, err := r.Run(context.Background(), []Spec{s})

			// Assert
			if err == nil || !strings.Contains(err.Error(), "unit m:build (m) ") || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Run = %v, want %q", err, tt.want)
			}
			if len(e.started) != 0 {
				t.Fatalf("started = %v, want nothing run", e.started)
			}
		})
	}
}

func TestRunStatesWhatEachUnitUsedAsItEnds(t *testing.T) {
	refused := errors.New("the ledger is read-only")
	cases := []struct {
		name   string
		script script
		endErr error
		want   Outcome
		// wantLog is the error logged, empty for none.
		wantLog string
	}{
		{name: "a unit that passed", script: script{usage: Usage{CPU: 0.4}}, want: Passed},
		{name: "a unit that failed, as one that passed", script: script{usage: Usage{CPU: 0.4}, exit: 1}, want: Failed},
		{name: "a statement that fails is said and fails no unit", script: script{usage: Usage{CPU: 0.4}}, endErr: refused, want: Passed,
			wantLog: "unit u ended after 0.400s of CPU, but stating it failed, so what the host's core readings missed of it stays missing: the ledger is read-only"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			c := newCores(1)
			c.endErr = tc.endErr
			r, _, errOut := newRunnerOn(t, 1, c, &fakeExec{scripts: map[string]script{"u": tc.script}})

			// Act
			results, _, err := r.Run(context.Background(), []Spec{spec("u", "s")})

			// Assert
			if err != nil || len(results) != 1 || results[0].Outcome != tc.want {
				t.Fatalf("Run = %+v, %v; want u %v", results, err, tc.want)
			}
			if want := map[string]float64{"u": 0.4}; !maps.Equal(c.ended, want) {
				t.Fatalf("stated %v; want %v", c.ended, want)
			}
			if got := errOut.String(); !strings.Contains(got, tc.wantLog) || tc.wantLog == "" && strings.Contains(got, "stating it failed") {
				t.Fatalf("errors %q; want %q", got, tc.wantLog)
			}
		})
	}
}
