package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"zettel/logging/clock/clocktest"

	"zettel/testrun/gatephases"
	"zettel/testrun/internal/cores"
	"zettel/testrun/internal/events"
	"zettel/testrun/internal/reuse"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/sched"
	"zettel/testrun/internal/seats"
	"zettel/testrun/internal/suites"
	"zettel/testrun/internal/testtimes"
	"zettel/testrun/internal/treestate"
	"zettel/testrun/roster"
	"zettel/testrun/runline"
	"zettel/testrun/testenv"
)

// phasedExec is the harness's executor whose units each first do what WHILE
// names for them.
type phasedExec struct {
	*fakeExec
	while map[string]func()
}

type phasedProc struct {
	run.Process
	while func()
}

func (p phasedProc) Wait() (int, run.Usage, error) {
	if p.while != nil {
		p.while()
	}
	return p.Process.Wait()
}

func (e phasedExec) Start(s run.Spec, out *bytes.Buffer) (run.Process, error) {
	p, err := e.fakeExec.Start(s, out)
	return phasedProc{Process: p, while: e.while[s.ID]}, err
}

// phasedReuser is the harness's reuser, which says what it was asked and calls
// the hooks a test sets.
type phasedReuser struct {
	fakeReuser
	mu       *sync.Mutex
	decided  []string
	recorded []string
	unplaced int
	// decide, when set, answers first for a suite.
	decide func(suite string) error
	// recording, when set, is called as Record begins.
	recording func(units []string)
}

func (f *phasedReuser) Decide(s roster.Suite, u suites.Units, mode reuse.Mode, sandboxErr error) (reuse.SuiteVerdict, error) {
	if f.decide != nil {
		if err := f.decide(s.Name); err != nil {
			return reuse.SuiteVerdict{}, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.decided = append(f.decided, s.Name)
	return f.fakeReuser.Decide(s, u, mode, sandboxErr)
}

func (f *phasedReuser) Unplaced(v []reuse.SuiteVerdict) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unplaced++
	return f.fakeReuser.Unplaced(v)
}

func (f *phasedReuser) Record(mode reuse.Mode, v []reuse.SuiteVerdict, units []run.Result) error {
	var ids []string
	for _, u := range units {
		ids = append(ids, u.Spec.ID)
	}
	if f.recording != nil {
		f.recording(ids)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recorded = append(f.recorded, ids...)
	return f.fakeReuser.Record(mode, v, units)
}

// phased is a run of two phases over a checkout of two files, whose reuse layer
// for a second planning is FRESH.
type phased struct {
	harness
	repo         string
	reuse, fresh *phasedReuser
	while        map[string]func()
	stream       *bytes.Buffer
	// built are the suites planned, in the order asked; layouts what each was
	// last planned with.
	mu      *sync.Mutex
	built   *[]string
	layouts map[string]suites.Layout
}

// phasedArgs run store and then daemon and ert.
var phasedArgs = []string{"--suites", "ert,store,daemon", "--first", "store"}

func newPhased(t *testing.T, exits map[string]int) phased {
	t.Helper()
	h := newHarness(t, exits, nil)
	repo := t.TempDir()
	files := []string{"a.go", "tools/test/runner/run.go"}
	if err := os.MkdirAll(filepath.Join(repo, "tools", "test", "runner"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(repo, f), []byte("package x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	take := func() (treestate.State, error) { return treestate.Take(repo, files) }
	before, err := take()
	if err != nil {
		t.Fatal(err)
	}
	planning, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	mu := &sync.Mutex{}
	p := phased{harness: h, repo: repo, while: map[string]func(){}, stream: &bytes.Buffer{}, mu: mu, built: &[]string{}, layouts: map[string]suites.Layout{},
		reuse: &phasedReuser{fakeReuser: *h.reuser, mu: mu}, fresh: &phasedReuser{fakeReuser: *h.reuser, mu: mu}}
	build := h.deps.Build
	p.deps.Build = func(l suites.Layout, s roster.Suite) (suites.Units, error) {
		mu.Lock()
		*p.built = append(*p.built, s.Name)
		p.layouts[s.Name] = l
		mu.Unlock()
		return build(l, s)
	}
	p.deps.Work = t.TempDir()
	p.deps.IgnoredList = "/ignored"
	p.deps.Exec = phasedExec{fakeExec: h.exec, while: p.while}
	p.deps.Events = events.New(p.stream, h.deps.Log)
	layer := func(r Reuser, work string) Layer {
		return Layer{Reuse: r, IgnoredList: filepath.Join(work, "ignored.json")}
	}
	p.deps.Phases = &Phases{
		Began: h.deps.Clock.Now(), Before: before, Now: take, Planning: planning, Stop: stop,
		Layer:    func(work string) Layer { return layer(p.reuse, work) },
		Afresh:   func(work string) (Layer, error) { return layer(p.fresh, work), nil },
		Capacity: func() (sched.Capacity, error) { return h.deps.Plan, nil },
	}
	return p
}

// waitForCores is a listing of the planning that waits for cores nobody gives
// up: it says on WAITING that it does, and is cut with the planning.
func (p phased) waitForCores(waiting chan<- struct{}) error {
	close(waiting)
	<-p.deps.Phases.Planning.Done()
	return fmt.Errorf("list the module: %w", seats.ErrCut)
}

func (p phased) write(t *testing.T, file, body string) func() {
	return func() {
		if err := os.WriteFile(filepath.Join(p.repo, file), []byte(body), 0o644); err != nil {
			t.Error(err)
		}
	}
}

// ended is the run's one ended event, its last, and how many plans it stated.
func (p phased) ended(t *testing.T) (planned, passed, failed int, runFailures []string) {
	t.Helper()
	evs := eventsOf(t, p.stream)
	for _, ev := range evs {
		if ev.GetPlanned() != nil {
			planned++
		}
	}
	end := evs[len(evs)-1].GetEnded()
	if end == nil {
		t.Fatalf("the run's last event = %v, want its end", evs[len(evs)-1])
	}
	for _, ev := range evs[:len(evs)-1] {
		if ev.GetEnded() != nil {
			t.Fatalf("the run ended twice: %v", evs)
		}
	}
	if end.GetPassed() != nil {
		return planned, int(end.GetPassed().GetPassedUnits()), 0, nil
	}
	return planned, int(end.GetFailed().GetPassedUnits()), int(end.GetFailed().GetFailedUnits()), end.GetFailed().GetRunFailures()
}

// failingPushOf refuses the report of GATE alone.
func failingPushOf(gate string) func(context.Context, testtimes.Target, testtimes.Report, time.Time) error {
	return func(_ context.Context, _ testtimes.Target, report testtimes.Report, _ time.Time) error {
		if report.Run.Gate == gate {
			return errors.New("the store is down")
		}
		return nil
	}
}

const passedLine = "[zettel-tests] first phase passed: store; the other 2 suites run now\n"

func TestARunOfTwoPhasesRunsTheOthersOnceTheFirstPassed(t *testing.T) {
	// Arrange
	p := newPhased(t, nil)

	// Act
	code := p.run(t, phasedArgs...)

	// Assert
	if code != 0 || len(p.exec.ran) != 3 || p.exec.ran[0] != "store" {
		t.Fatalf("exit = %d, ran %v, stderr:\n%s\nwant 0 with store before the others", code, p.exec.ran, p.errOut)
	}
	out := runline.Unstamped(p.out.String())
	if strings.Count(out, "[zettel-tests] all Zettel test suites passed")+strings.Count(out, "[zettel-tests] selected Zettel suites passed: ert store daemon\n") != 1 {
		t.Fatalf("stdout does not close once over every suite:\n%s", out)
	}
	before, after, found := strings.Cut(out, passedLine)
	if !found || strings.Contains(before, "ert: starting") || strings.Count(before, "plan: ") != 1 || strings.Count(after, "plan: ") != 1 {
		t.Fatalf("stdout does not hold the second plan until the first phase passed:\n%s", out)
	}
	if strings.Contains(out, "planned again") {
		t.Fatalf("a plan that stands was made again:\n%s", out)
	}
	if planned, passed, _, _ := p.ended(t); planned != 2 || passed != 3 {
		t.Fatalf("%d plans and %d passed units stated, want 2 and 3", planned, passed)
	}
	if want := []string{"store"}; !slices.Equal(p.reuse.recorded[:1], want) || len(p.reuse.recorded) != 3 {
		t.Fatalf("recorded %v, want store's pass first and all three", p.reuse.recorded)
	}
	if p.reuse.unplaced != 1 {
		t.Fatalf("the placement check ran %d times, want once", p.reuse.unplaced)
	}
	if p.layouts["store"].Work == p.layouts["ert"].Work {
		t.Fatalf("both phases keep their files in %s", p.layouts["ert"].Work)
	}
}

func TestTheOthersArePlannedWhileTheFirstUnitsRun(t *testing.T) {
	// Arrange: store's unit ends only once a suite of the others was decided.
	p := newPhased(t, nil)
	decided := make(chan struct{})
	p.reuse.decide = func(suite string) error {
		if suite == "daemon" {
			close(decided)
		}
		return nil
	}
	p.while["store"] = func() { <-decided }

	// Act
	code := p.run(t, phasedArgs...)

	// Assert
	if code != 0 || len(p.exec.ran) != 3 {
		t.Fatalf("exit = %d, ran %v; want all three", code, p.exec.ran)
	}
}

func TestTheFirstPhaseIsRecordedWhileTheOthersRun(t *testing.T) {
	// Arrange: the first phase's recording goes on until a unit of the others
	// has started, and that unit ends only once the recording began.
	p := newPhased(t, nil)
	began, started := make(chan struct{}), make(chan struct{})
	p.reuse.recording = func(units []string) {
		if slices.Contains(units, "store") {
			close(began)
			<-started
		}
	}
	p.while["daemon"] = func() { close(started); <-began }

	// Act
	code := p.run(t, phasedArgs...)

	// Assert
	if code != 0 || len(p.reuse.recorded) != 3 {
		t.Fatalf("exit = %d, recorded %v; want all three", code, p.reuse.recorded)
	}
}

func TestAFirstPhaseThatDoesNotPassEndsTheRun(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(p *phased)
		exits   map[string]int
		// wantOut and wantErr are lines the run says.
		wantOut, wantErr string
		wantFailed       int
		wantRunFailures  int
		// wantBuilt are the suites it planned, nil when that depends on how far
		// the planning came.
		wantBuilt []string
	}{
		{name: "a failed unit", exits: map[string]int{"store": 1}, wantErr: "failure summary, 1 of 1 suites failed", wantFailed: 1},
		{name: "a suite that cannot be planned", arrange: func(p *phased) {
			build := p.deps.Build
			p.deps.Build = func(l suites.Layout, s roster.Suite) (suites.Units, error) {
				u, err := build(l, s)
				if s.Name == "store" {
					err = errors.New("no go.mod")
				}
				return u, err
			}
		}, wantErr: "store could not be planned: no go.mod", wantFailed: 1, wantRunFailures: 1, wantBuilt: []string{"store"}},
		{name: "a file no suite reads", arrange: func(p *phased) { p.reuse.fakeReuser.unplaced = []string{"stray.txt"} },
			wantErr: "placement: 1 file(s) are read by no suite", wantRunFailures: 1, wantBuilt: []string{"store"}},
		{name: "files whose placement could not be told", arrange: func(p *phased) {
			p.reuse.fakeReuser.unplacedErr = &reuse.MissingInputError{Path: "bin/gone.sh", Err: fs.ErrNotExist}
		}, wantErr: "placement: which files no suite reads could not be told: ", wantRunFailures: 1, wantBuilt: []string{"store"}},
		{name: "a failed unit beside a planning that failed for one suite and was stopped for another", exits: map[string]int{"store": 1}, arrange: func(p *phased) {
			// daemon's failure and ert's wait for a seat no one gives up both
			// stand before store's unit fails and stops the planning.
			waiting, failed := make(chan struct{}), make(chan struct{})
			p.reuse.decide = func(suite string) error {
				switch suite {
				case "daemon":
					defer close(failed)
					return errors.New("git is gone")
				case "ert":
					return p.waitForCores(waiting)
				}
				return nil
			}
			p.while["store"] = func() { <-failed; <-waiting }
		}, wantOut: "the suites that did not run would not all have been planned either: git is gone\n", wantErr: "failure summary", wantFailed: 1},
		{name: "a failed unit beside a suite that could not be built", exits: map[string]int{"store": 1}, arrange: func(p *phased) {
			waiting := make(chan struct{})
			build, failed := p.deps.Build, make(chan struct{})
			p.deps.Build = func(l suites.Layout, s roster.Suite) (suites.Units, error) {
				if s.Name == "daemon" {
					defer close(failed)
					return suites.Units{}, errors.New("bad source")
				}
				return build(l, s)
			}
			p.reuse.decide = func(suite string) error {
				if suite != "ert" {
					return nil
				}
				return p.waitForCores(waiting)
			}
			p.while["store"] = func() { <-failed; <-waiting }
		}, wantOut: "the suites that did not run would not all have been planned either: bad source\n", wantErr: "failure summary", wantFailed: 1},
		{name: "a failed unit beside a planning that failed", exits: map[string]int{"store": 1}, arrange: func(p *phased) {
			failed := make(chan struct{})
			p.reuse.decide = func(suite string) error {
				if suite == "daemon" {
					defer close(failed)
					return errors.New("git is gone")
				}
				return nil
			}
			p.while["store"] = func() { <-failed }
		}, wantOut: "the suites that did not run would not all have been planned either: ", wantErr: "failure summary", wantFailed: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := newPhased(t, tc.exits)
			if tc.arrange != nil {
				tc.arrange(&p)
			}

			// Act
			code := p.run(t, phasedArgs...)

			// Assert
			if code != 1 || slices.Contains(p.exec.ran, "daemon") || slices.Contains(p.exec.ran, "ert") {
				t.Fatalf("exit = %d, ran %v; want 1 and nothing of the others", code, p.exec.ran)
			}
			out := p.out.String()
			if strings.Contains(out, "first phase passed") || strings.Count(out, "plan: ") != 1 {
				t.Fatalf("stdout speaks of the others' plan:\n%s", out)
			}
			if !strings.Contains(out, tc.wantOut) || !strings.Contains(p.errOut.String(), tc.wantErr) {
				t.Fatalf("want stdout %q and stderr %q, got:\n%s\n%s", tc.wantOut, tc.wantErr, out, p.errOut)
			}
			planned, _, failed, runFailures := p.ended(t)
			if planned != 1 || failed != tc.wantFailed || len(runFailures) != tc.wantRunFailures {
				t.Fatalf("ended with %d plans, %d failed units and run failures %v; want 1, %d and %d of them", planned, failed, runFailures, tc.wantFailed, tc.wantRunFailures)
			}
			if tc.wantBuilt != nil && !slices.Equal(*p.built, tc.wantBuilt) {
				t.Fatalf("planned %v, want %v", *p.built, tc.wantBuilt)
			}
		})
	}
}

func TestAFailedFirstUnitCutsThePlanningsWaitForASeat(t *testing.T) {
	// Arrange: the others' planning waits for a seat no one gives up, and
	// store's unit fails once it does.
	p := newPhased(t, map[string]int{"store": 1})
	waiting := make(chan struct{})
	p.reuse.decide = func(suite string) error {
		if suite != "daemon" {
			return nil
		}
		return p.waitForCores(waiting)
	}
	p.while["store"] = func() { <-waiting }

	// Act
	code := p.run(t, phasedArgs...)

	// Assert
	if code != 1 || strings.Contains(p.out.String(), "would not all have been planned") {
		t.Fatalf("exit = %d, stdout:\n%s\nwant 1, and nothing said of a planning that was only stopped", code, p.out)
	}
}

// listingFails is a planning in which daemon's units cannot be listed.
func listingFails(suite string) error {
	if suite == "daemon" {
		return errors.New("go list timed out")
	}
	return nil
}

func TestTheOthersArePlannedAgainWhenTheirPlanCannotStand(t *testing.T) {
	cases := []struct {
		name     string
		arrange  func(t *testing.T, p *phased)
		wantOut  string
		wantCode int
		wantRan  int
	}{
		{name: "a changed file", wantRan: 3, wantOut: "the other suites are planned again: 1 path(s) of the checkout changed while the first ones ran: a.go",
			arrange: func(t *testing.T, p *phased) { p.while["store"] = p.write(t, "a.go", "package changed") }},
		{name: "a file made beside the sources", wantRan: 3, wantOut: "planned again: 1 path(s) of the checkout changed while the first ones ran: tools/test/runner/",
			arrange: func(t *testing.T, p *phased) { p.while["store"] = p.write(t, "tools/test/runner/ignored", "x") }},
		{name: "a planning that failed as a whole", wantRan: 3, wantOut: "planned again: planning them beside the first ones failed: deciding which units an earlier run's pass covers failed: go list timed out",
			arrange: func(_ *testing.T, p *phased) { p.reuse.decide = listingFails }},
		{name: "a changed file beside a planning that failed", wantRan: 3, wantOut: "planning the other suites beside the first ones had failed too: deciding which units an earlier run's pass covers failed: go list timed out",
			arrange: func(t *testing.T, p *phased) {
				p.while["store"] = p.write(t, "a.go", "package changed")
				p.reuse.decide = listingFails
			}},
		{name: "a capacity that could not be read", wantRan: 3, wantOut: "planned again: planning them beside the first ones failed: plan the other suites on the cores the tests may hold: answered EIO",
			arrange: func(_ *testing.T, p *phased) {
				read, failed := p.deps.Phases.Capacity, false
				p.deps.Phases.Capacity = func() (sched.Capacity, error) {
					if !failed {
						failed = true
						return sched.Capacity{}, errors.New("answered EIO")
					}
					return read()
				}
			}},
		{name: "a suite that could not be planned", wantRan: 3, wantOut: "planned again: planning them beside the first ones failed: daemon could not be planned: vitest list took too long",
			arrange: func(_ *testing.T, p *phased) {
				build, tried := p.deps.Build, false
				p.deps.Build = func(l suites.Layout, s roster.Suite) (suites.Units, error) {
					if s.Name == "daemon" && !tried {
						tried = true
						return suites.Units{}, errors.New("vitest list took too long")
					}
					return build(l, s)
				}
			}},
		{name: "a suite that can never be planned", wantRan: 2, wantCode: 1, wantOut: "planned again: planning them beside the first ones failed: daemon could not be planned: bad source",
			arrange: func(_ *testing.T, p *phased) {
				build := p.deps.Build
				p.deps.Build = func(l suites.Layout, s roster.Suite) (suites.Units, error) {
					if s.Name == "daemon" {
						return suites.Units{}, errors.New("bad source")
					}
					return build(l, s)
				}
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := newPhased(t, nil)
			tc.arrange(t, &p)

			// Act
			code := p.run(t, phasedArgs...)

			// Assert
			if code != tc.wantCode || len(p.exec.ran) != tc.wantRan {
				t.Fatalf("exit = %d, ran %v, stderr:\n%s\nwant %d and %d units", code, p.exec.ran, p.errOut, tc.wantCode, tc.wantRan)
			}
			if !strings.Contains(p.out.String(), tc.wantOut) {
				t.Fatalf("stdout lacks %q:\n%s", tc.wantOut, p.out)
			}
			if p.fresh.unplaced != 1 || !slices.Contains(p.fresh.decided, "ert") {
				t.Fatalf("the second planning decided %v and checked placement %d times; want it whole, by the fresh reuse layer", p.fresh.decided, p.fresh.unplaced)
			}
			again := p.layouts["ert"]
			if again.Work != filepath.Join(p.deps.Work, "again") || again.IgnoredList != filepath.Join(again.Work, "ignored.json") {
				t.Fatalf("the second planning's layout = %+v, want its own directory and list", again)
			}
			if !slices.Contains(p.reuse.recorded, "store") || !slices.Contains(p.fresh.recorded, "ert") {
				t.Fatalf("recorded %v and %v; want each phase by the reuse layer that planned it", p.reuse.recorded, p.fresh.recorded)
			}
		})
	}
}

func TestARunThatCannotGoOnToTheOthersEndsFailed(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(t *testing.T, p *phased)
		want    string
	}{
		{name: "the runner's own sources changed", want: "the runner's own sources changed while the first suites ran (tools/test/runner/run.go), so it cannot plan the others",
			arrange: func(t *testing.T, p *phased) {
				p.while["store"] = p.write(t, "tools/test/runner/run.go", "package changed")
			}},
		{name: "a checkout whose state cannot be read", want: "read the checkout's state once the first suites passed: too many open files",
			arrange: func(_ *testing.T, p *phased) {
				p.deps.Phases.Now = func() (treestate.State, error) { return treestate.State{}, errors.New("too many open files") }
			}},
		{name: "the runner's own sources changed beside a planning that failed", want: "the runner's own sources changed while the first suites ran (tools/test/runner/run.go), so it cannot plan the others; planning the other suites beside the first ones had failed too: deciding which units an earlier run's pass covers failed: go list timed out",
			arrange: func(t *testing.T, p *phased) {
				p.while["store"] = p.write(t, "tools/test/runner/run.go", "package changed")
				p.reuse.decide = listingFails
			}},
		{name: "a checkout whose state cannot be read beside a planning that failed", want: "read the checkout's state once the first suites passed: too many open files; planning the other suites beside the first ones had failed too: deciding which units an earlier run's pass covers failed: go list timed out",
			arrange: func(_ *testing.T, p *phased) {
				p.deps.Phases.Now = func() (treestate.State, error) { return treestate.State{}, errors.New("too many open files") }
				p.reuse.decide = listingFails
			}},
		{name: "a checkout that cannot be read afresh", want: "read the checkout afresh to plan the other suites again: no worktrees",
			arrange: func(t *testing.T, p *phased) {
				p.while["store"] = p.write(t, "a.go", "package changed")
				p.deps.Phases.Afresh = func(string) (Layer, error) { return Layer{}, errors.New("no worktrees") }
			}},
		{name: "a capacity that can never be read", want: "plan the other suites on the cores the tests may hold: answered EIO",
			arrange: func(_ *testing.T, p *phased) {
				p.deps.Phases.Capacity = func() (sched.Capacity, error) { return sched.Capacity{}, errors.New("answered EIO") }
			}},
		{name: "a second planning that fails as a whole", want: "deciding which units an earlier run's pass covers failed: git is gone",
			arrange: func(t *testing.T, p *phased) {
				gone := func(suite string) error {
					if suite == "daemon" {
						return errors.New("git is gone")
					}
					return nil
				}
				p.reuse.decide, p.fresh.decide = gone, gone
			}},
		{name: "a unit in both phases", want: "both phases of the run planned the unit(s) store",
			arrange: func(_ *testing.T, p *phased) {
				build := p.deps.Build
				p.deps.Build = func(l suites.Layout, s roster.Suite) (suites.Units, error) {
					u, err := build(l, s)
					if s.Name == "ert" {
						u.Atomic[0].ID = "store"
					}
					return u, err
				}
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := newPhased(t, nil)
			tc.arrange(t, &p)

			// Act
			code := p.run(t, phasedArgs...)

			// Assert
			if code != 1 || !slices.Equal(p.exec.ran, []string{"store"}) {
				t.Fatalf("exit = %d, ran %v; want 1 with store alone", code, p.exec.ran)
			}
			if !strings.Contains(p.errOut.String(), "ERROR: "+tc.want) {
				t.Fatalf("stderr lacks %q:\n%s", tc.want, p.errOut)
			}
			planned, passed, _, runFailures := p.ended(t)
			if planned != 1 || passed != 1 || len(runFailures) != 1 || !strings.Contains(runFailures[0], tc.want) {
				t.Fatalf("ended with %d plans, %d passed units and run failures %v; want store's pass and the cause", planned, passed, runFailures)
			}
			if !slices.Equal(p.reuse.recorded, []string{"store"}) {
				t.Fatalf("recorded %v, want store's pass", p.reuse.recorded)
			}
		})
	}
}

func TestAFirstPhaseThatCannotBeRecordedFailsTheRunAtItsEnd(t *testing.T) {
	// Arrange
	p := newPhased(t, nil)
	p.deps.Metrics = testtimes.Target{Root: "/m", Trigger: "merge_queue", Merge: "lease-1", Workspace: "ws", Gate: "main", GateFirst: "rules"}
	p.deps.Admission = noAdmission
	p.deps.PushTimes = failingPushOf("rules")

	// Act
	code := p.run(t, phasedArgs...)

	// Assert
	want := "recording this run's test times in the metrics store failed: the store is down"
	if code != 1 || len(p.exec.ran) != 3 || strings.Count(p.errOut.String(), "ERROR: "+want) != 1 {
		t.Fatalf("exit = %d, ran %v, stderr:\n%s\nwant 1 once every unit ran, and the cause said once", code, p.exec.ran, p.errOut)
	}
	if strings.Contains(p.out.String(), "suites passed: ") {
		t.Fatalf("a failed run says its suites passed:\n%s", p.out)
	}
	if _, passed, _, runFailures := p.ended(t); passed != 3 || !slices.Equal(runFailures, []string{want}) {
		t.Fatalf("ended with %d passed units and run failures %v", passed, runFailures)
	}
}

func TestEachPhasePushesItsOwnReport(t *testing.T) {
	// Arrange
	p := newPhased(t, nil)
	calls := withTestTimes(&p.harness, testtimes.Target{Root: "/m", Trigger: "merge_queue", Merge: "lease-1", Workspace: "ws", Gate: "main", GateFirst: "rules"}, nil)

	// Act
	code := p.run(t, phasedArgs...)

	// Assert
	if code != 0 || len(*calls) != 2 {
		t.Fatalf("exit = %d, %d reports; want one for each phase", code, len(*calls))
	}
	got := map[string][]string{}
	for _, c := range *calls {
		for _, u := range c.report.Units {
			got[c.report.Run.Gate] = append(got[c.report.Run.Gate], u.ID)
		}
		slices.Sort(got[c.report.Run.Gate])
	}
	if !slices.Equal(got["rules"], []string{"store"}) || !slices.Equal(got["main"], []string{"daemon", "ert"}) {
		t.Fatalf("units reported by gate = %v, want store under rules and the others under main", got)
	}
}

func TestEachPhaseIsPlannedOnWhatHoldsTheTestsThen(t *testing.T) {
	// Arrange: the governor is turned off once the run has started.
	p := newPhased(t, nil)
	p.deps.Phases.Capacity = func() (sched.Capacity, error) { return sched.CoreBudget(12), nil }

	// Act
	code := p.run(t, phasedArgs...)

	// Assert
	before, after, _ := strings.Cut(runline.Unstamped(p.out.String()), passedLine)
	if code != 0 || !strings.Contains(before, "plan: 1 units on 4 core slots") || !strings.Contains(after, "plan: 2 units on 12.0 cores") {
		t.Fatalf("exit = %d, stdout:\n%s\nwant the first phase planned on the seats and the second on the budget", code, p.out)
	}
}

func TestEachPhaseSaysItsOwnUseOfTheCores(t *testing.T) {
	// Arrange
	p := newPhased(t, nil)
	var mu sync.Mutex
	var asked [][]cores.Span
	p.deps.CoreUses = func(spans ...cores.Span) ([]cores.Use, error) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, spans)
		return unknownUses(spans...)
	}

	// Planning and recording each take time, as the units do.
	clk := p.deps.Clock.(*clocktest.Fake)
	p.reuse.decide = func(string) error { clk.Advance(time.Second); return nil }
	p.reuse.recording = func([]string) { clk.Advance(time.Second) }

	// Act
	code := p.run(t, phasedArgs...)

	// Assert
	if code != 0 || len(asked) != 2 {
		t.Fatalf("exit = %d, uses read %d times; want once for each phase", code, len(asked))
	}
	first, rest := asked[0], asked[1]
	if first[1].From.After(rest[1].From) {
		first, rest = rest, first
	}
	// The spans are the planning, the tests, the recording and the whole.
	for name, spans := range map[string][]cores.Span{"first": first, "second": rest} {
		planning, tests, recording, whole := spans[0], spans[1], spans[2], spans[3]
		if !planning.From.Before(planning.To) || planning.To != tests.From || !tests.From.Before(tests.To) || tests.To != recording.From || !recording.From.Before(recording.To) || whole != (cores.Span{From: planning.From, To: recording.To}) {
			t.Errorf("the %s phase's spans = %v, want its planning, tests and recording one after another", name, spans)
		}
	}
	if !first[0].From.Equal(p.deps.Phases.Began) {
		t.Errorf("the first phase's planning began at %v, want from when the checkout was made ready, %v", first[0].From, p.deps.Phases.Began)
	}
	if rest[0].From.Before(first[0].From) || !rest[0].From.Before(first[1].To) || rest[1].From.Before(first[1].To) {
		t.Errorf("the second phase planned over %v and ran over %v, the first ran over %v; want it planned beside the first's units and run after them", rest[0], rest[1], first[1])
	}
}

func TestATwoPhaseRunCutWhileItIsFirstPlannedStatesNoPlan(t *testing.T) {
	// Arrange
	p := newPhased(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.reuse.decide = func(string) error { cancel(); return nil }
	a, err := ParseArgs(append([]string{"--module", p.module}, phasedArgs...))
	if err != nil {
		t.Fatal(err)
	}

	// Act
	code := Run(ctx, p.deps, a)

	// Assert
	evs := eventsOf(t, p.stream)
	want := "the run was interrupted before it was planned: context canceled: its suites are not planned further"
	if code != 130 || len(p.exec.ran) != 0 || len(evs) != 1 || evs[0].GetAborted().GetDetail() != want {
		t.Fatalf("exit = %d, ran %v, events %v; want 130 and an abort saying %q", code, p.exec.ran, evs, want)
	}
}

func TestACutRunOfTwoPhasesEndsInterrupted(t *testing.T) {
	cases := []struct {
		name string
		// at is the unit whose run the cut meets.
		at      string
		wantRan []string
	}{
		{name: "in its first phase", at: "store", wantRan: []string{"store"}},
		{name: "in its second", at: "daemon", wantRan: []string{"store", "daemon"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: one slot, so nothing starts beside the unit that is cut.
			p := newPhased(t, nil)
			p.deps.Slots, p.deps.Plan = 1, sched.SeatPool(1)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			p.while[tc.at] = cancel
			a, err := ParseArgs([]string{"--module", p.module, "--suites", "store,daemon", "--first", "store"})
			if err != nil {
				t.Fatal(err)
			}

			// Act
			code := Run(ctx, p.deps, a)

			// Assert
			if code != 130 || !slices.Equal(p.exec.ran, tc.wantRan) {
				t.Fatalf("exit = %d, ran %v; want 130 and %v", code, p.exec.ran, tc.wantRan)
			}
			if !strings.Contains(p.errOut.String(), "ERROR: the run was interrupted: ") {
				t.Fatalf("stderr:\n%s", p.errOut)
			}
			if _, _, _, runFailures := p.ended(t); len(runFailures) != 1 {
				t.Fatalf("run failures = %v, want the cut", runFailures)
			}
		})
	}
}

func TestARunCutBetweenItsPhasesSaysWhatPlanningTheOthersMet(t *testing.T) {
	// Arrange: planning the others fails once the first phase has passed, as
	// the run is cut.
	p := newPhased(t, nil)
	passed := make(chan struct{})
	p.reuse.recording = func([]string) { close(passed) }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.reuse.decide = func(suite string) error {
		if suite != "daemon" {
			return nil
		}
		<-passed
		cancel()
		return errors.New("go list timed out")
	}
	a, err := ParseArgs([]string{"--module", p.module, "--suites", "store,daemon", "--first", "store"})
	if err != nil {
		t.Fatal(err)
	}

	// Act
	code := Run(ctx, p.deps, a)

	// Assert
	want := "the suites that did not run would not all have been planned either: deciding which units an earlier run's pass covers failed: go list timed out"
	if code != 130 || !slices.Equal(p.exec.ran, []string{"store"}) || !strings.Contains(p.out.String(), want) {
		t.Fatalf("exit = %d, ran %v, stdout:\n%s\nwant 130 after store alone, saying %q", code, p.exec.ran, p.out, want)
	}
}

func TestAProfilingRunOfTwoPhasesProfilesBoth(t *testing.T) {
	// Arrange
	p := newPhased(t, nil)
	logs := t.TempDir()
	p.deps.RunLog = filepath.Join(logs, "test-all.log")

	// Act
	code := p.run(t, append([]string{"--profile"}, phasedArgs...)...)

	// Assert
	if code != 0 {
		t.Fatalf("exit = %d, stderr:\n%s", code, p.errOut)
	}
	for _, unit := range []string{"store", "daemon", "ert"} {
		want := testenv.ProfileDir + "=" + filepath.Join(logs, "profiles", unit)
		if !slices.Contains(p.exec.env[unit], want) {
			t.Fatalf("%s's env = %q, want %s", unit, p.exec.env[unit], want)
		}
	}
}

func TestNamePathsBoundsWhatALineNames(t *testing.T) {
	// Arrange
	many := strings.Split(strings.Repeat("a ", maxNamedPaths+3), " ")[:maxNamedPaths+3]

	// Act
	few, most := namePaths([]string{"a", "b"}), namePaths(many)

	// Assert
	if few != "a, b" || !strings.HasSuffix(most, " and 3 more") {
		t.Fatalf("namePaths = %q and %q", few, most)
	}
}

// moduleDir is a replace line of testrun's go.mod.
var moduleDir = regexp.MustCompile(`(?m)^replace \S+ => (\S+)$`)

func TestRunnerModulesAreTheModulesTheRunnerIsBuiltFrom(t *testing.T) {
	// Arrange
	body, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"tools/test/runner/"}
	for _, m := range moduleDir.FindAllStringSubmatch(string(body), -1) {
		want = append(want, filepath.Join("tools", "test", "runner", m[1])+"/")
	}
	got := slices.Clone(RunnerModules)

	// Act
	slices.Sort(got)
	slices.Sort(want)

	// Assert
	if !slices.Equal(got, want) {
		t.Fatalf("RunnerModules = %v, want testrun and what its go.mod takes from this repository: %v", got, want)
	}
}

// TestEveryFlagTheTestScriptDeclaresIsParsed holds tools/test/test-all.sh.accepts to
// the arguments the script hands on: the merge queue uses a flag because the
// file lists it.
func TestEveryFlagTheTestScriptDeclaresIsParsed(t *testing.T) {
	// Arrange: each flag as the queue would give it.
	argvOf := map[string][]string{gatephases.Flag: {"--module", "/m", gatephases.Flag, "store"}}
	flags, err := gatephases.Flags("../../../../../tools/test/test-all.sh" + gatephases.AcceptsSuffix)
	if err != nil || !slices.Contains(flags, gatephases.Flag) {
		t.Fatalf("the script declares %v (%v), want %s among them", flags, err, gatephases.Flag)
	}
	for _, flag := range flags {
		t.Run(flag, func(t *testing.T) {
			// Act
			_, err := ParseArgs(argvOf[flag])

			// Assert
			if argvOf[flag] == nil || err != nil {
				t.Fatalf("ParseArgs(%v) = %v; every declared flag needs a command line here that parses", argvOf[flag], err)
			}
		})
	}
}

func TestPhasesScratchDirectoryThatCannotBeMadeAbortsTheRun(t *testing.T) {
	for _, name := range []string{"first", "rest"} {
		t.Run(name, func(t *testing.T) {
			// Arrange: a file where the phase's directory belongs.
			p := newPhased(t, nil)
			if err := os.WriteFile(filepath.Join(p.deps.Work, name), nil, 0o644); err != nil {
				t.Fatal(err)
			}

			// Act
			code := p.run(t, phasedArgs...)

			// Assert
			evs := eventsOf(t, p.stream)
			want := "create the " + name + " phase's scratch directory"
			if code != 1 || len(p.exec.ran) != 0 || len(evs) != 1 || !strings.Contains(evs[0].GetAborted().GetDetail(), want) {
				t.Fatalf("exit = %d, ran %v, events %v; want an abort naming the directory", code, p.exec.ran, evs)
			}
		})
	}
}
