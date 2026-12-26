package vitestmeasure

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"zettel/testrun/internal/redundancy/measure"
	"zettel/testrun/internal/redundancy/proc"
)

// hired is a worker of a fake vitest whose one file, a, holds the tests one
// and two.
func hired(t *testing.T, ctx context.Context, does func(test string, faults []int, served int) string) (*worker, *atomic.Int64) {
	t.Helper()
	w, open, err := hiredWith(t, ctx, nil, does)
	if err != nil {
		t.Fatal(err)
	}
	return w, open
}

// hiredWith is hired for the core seats given, answering why it could not be.
func hiredWith(t *testing.T, ctx context.Context, seats *proc.Holder, does func(test string, faults []int, served int) string) (*worker, *atomic.Int64, error) {
	t.Helper()
	f := &vitest{t: t, n: 9, layout: "{}", own: map[string]string{DefaultConfigFile: "node"}, tests: map[string][]string{"a": {"one", "two"}}, changes: map[string][]int{"one": {9}}, loads: map[string][]int{"a": {1}}, does: does}
	shared := &crewWide{}
	dir := t.TempDir()
	w, err := hire(ctx, ctx, f.Exec, shared, seats, "worker.mjs", filepath.Join(dir, "1"), plan{Package: "/p", Config: DefaultConfigFile, Layout: filepath.Join(dir, "layout.json")}, nil)
	return w, &shared.open, err
}

// node and page are the places of a config's test files.
var node, page = place{DefaultConfigFile, "node"}, place{DefaultConfigFile, "jsdom"}

func pass(string, []int, int) string { return "pass" }

func TestAWorkerServesVisitAfterVisit(t *testing.T) {
	// Arrange
	w, open := hired(t, context.Background(), pass)

	// Act
	loaded, err := w.visit(context.Background(), request{File: "/p/a", Tests: []string{}}, time.Minute)
	marked := w.marked
	whole, errWhole := w.visit(context.Background(), request{File: "/p/a", Trace: true}, time.Minute)
	spent := time.Duration(open.Load())
	gone := w.retire()

	// Assert
	if w.at.environment != "node" {
		t.Errorf("a worker started for its config's own environment is of %+v", w.at)
	}
	if err != nil || loaded.Lost || len(loaded.Tests) != 0 || marked {
		t.Errorf("loading (%v): %+v, marked %t", err, loaded, marked)
	}
	if errWhole != nil || len(whole.Tests) != 2 || whole.Last != "two" || !w.marked {
		t.Errorf("the whole file (%v): %+v", errWhole, whole)
	}
	changed, err := whole.Changed.set(9)
	if err != nil || changed.Len() != 2 || !changed.Has(0) || !changed.Has(8) {
		t.Errorf("it changed %v (%v)", changed, err)
	}
	if _, err := whole.Changed.set(17); err == nil {
		t.Error("a trace of 9 faults passes for one of 17")
	}
	if spent != 6*time.Millisecond || open.Load() != 0 {
		t.Errorf("the visits cost %s, and once it ended %d", spent, open.Load())
	}
	if _, err := os.Stat(w.dir); gone != nil || !errors.Is(err, os.ErrNotExist) || w.alive() {
		t.Errorf("it retired (%v), leaving %v", gone, err)
	}
}

func TestAVisitEndsWithItsWorker(t *testing.T) {
	for _, tc := range []struct {
		name             string
		limit            time.Duration
		stalled, refused bool
	}{
		{"dies", time.Minute, false, false},
		{"refused", time.Minute, false, true},
		// Nothing is waited for but the bound itself.
		{"stalls", 50 * time.Millisecond, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			w, _ := hired(t, context.Background(), func(test string, _ []int, _ int) string {
				if test == "two" {
					return tc.name
				}
				return "pass"
			})
			if _, err := w.visit(context.Background(), request{File: "/p/a", Tests: []string{}}, time.Minute); err != nil {
				t.Fatal(err)
			}

			// Act
			v, err := w.visit(context.Background(), request{File: "/p/a"}, tc.limit)

			// Assert
			if err != nil || !v.Lost || v.Stalled != tc.stalled || v.Refused != tc.refused || v.Last != "two" || w.alive() {
				t.Errorf("visit (%v): %+v", err, v)
			}
			if says := v.errors(); !strings.Contains(says, "its worker was lost") || strings.Contains(says, "EPERM") != tc.refused {
				t.Errorf("it says %q", says)
			}
			if err := w.retire(); err != nil {
				t.Errorf("retire: %v", err)
			}
		})
	}
}

// WHAT A STOPPED WORKER PRINTED IS READ, though stopping it is an interrupt: one
// refused something is a weak catch.
func TestAStalledVisitTellsWhatItsWorkerPrinted(t *testing.T) {
	// Arrange
	runs := make(chan struct{})
	tests := &proc.Counter{Name: "x", Procs: 1, Exec: func(ctx context.Context, _ proc.Cmd) (proc.Result, error) {
		close(runs)
		<-ctx.Done()
		return proc.Result{TimedOut: true, Lines: []proc.Line{{Text: "Error: EPERM: operation not permitted"}}}, nil
	}}
	w, err := hire(context.Background(), context.Background(), tests.Run, &crewWide{}, nil, "worker.mjs", filepath.Join(t.TempDir(), "1"), plan{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	<-runs

	// Act: nothing is waited for but the bound itself.
	v, err := w.visit(context.Background(), request{File: "/p/a"}, time.Millisecond)

	// Assert
	if err != nil || !v.Stalled || !v.Refused || !strings.Contains(v.Output, "EPERM") {
		t.Errorf("visit (%v): %+v", err, v)
	}
	if err := w.close(); err != nil {
		t.Error(err)
	}
}

// A WORKER OUTLIVES THE LONGEST VISIT: one hired before so long a visit was asked
// for gives way to one with the time for it.
func TestAWorkerOutlivesTheLongestVisit(t *testing.T) {
	// Arrange
	shared := &crewWide{}
	hireOne := func() *worker {
		f := &vitest{t: t, n: 9, layout: "{}", own: map[string]string{DefaultConfigFile: "node"}, does: pass}
		dir := t.TempDir()
		w, err := hire(context.Background(), context.Background(), f.Exec, shared, nil, "worker.mjs", filepath.Join(dir, "1"), plan{Package: "/p", Config: DefaultConfigFile, Layout: filepath.Join(dir, "layout.json")}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := w.close(); err != nil {
				t.Error(err)
			}
		})
		return w
	}
	first := hireOne()
	serves := []bool{first.serves()}

	// Act
	for _, visit := range []time.Duration{measure.TogetherBound, 2 * time.Hour, time.Second} {
		shared.lasts(visit)
		serves = append(serves, first.serves())
	}
	second := hireOne()

	// Assert
	if want := []bool{true, true, false, false}; !slices.Equal(serves, want) {
		t.Errorf("the first serves: %v, want %v", serves, want)
	}
	if !second.serves() || second.life < 2*crewAge+firstContact+2*time.Hour {
		t.Errorf("the second serves: %t, for %s", second.serves(), second.life)
	}
}

// A WORKER THAT NEVER SERVED SAYS NOTHING OF A FAULT, and neither does an
// interrupt.
func TestAVisitThatIsNoVerdict(t *testing.T) {
	t.Run("the first", func(t *testing.T) {
		// Arrange
		exec := func(context.Context, proc.Cmd) (proc.Result, error) {
			return proc.Result{Exit: 1, Lines: []proc.Line{{Text: "vitest REFUSED TO START"}}}, nil
		}
		w, err := hire(context.Background(), context.Background(), exec, &crewWide{}, nil, "worker.mjs", filepath.Join(t.TempDir(), "1"), plan{}, nil)
		if err != nil {
			t.Fatal(err)
		}

		// Act
		_, err = w.visit(context.Background(), request{File: "/p/a"}, time.Minute)

		// Assert
		if err == nil || !strings.Contains(err.Error(), "ended before it served anything (exit 1)") || !strings.Contains(err.Error(), "REFUSED TO START") {
			t.Errorf("visit: %v", err)
		}
		if err := w.close(); err != nil {
			t.Error(err)
		}
	})
	t.Run("a process that cannot start", func(t *testing.T) {
		// Arrange
		exec := func(context.Context, proc.Cmd) (proc.Result, error) { return proc.Result{}, errors.New("no node") }
		w, err := hire(context.Background(), context.Background(), exec, &crewWide{}, nil, "worker.mjs", filepath.Join(t.TempDir(), "1"), plan{}, nil)
		if err != nil {
			t.Fatal(err)
		}

		// Act
		_, err = w.visit(context.Background(), request{File: "/p/a"}, time.Minute)

		// Assert
		if err == nil || !strings.Contains(err.Error(), "no node") {
			t.Errorf("visit: %v", err)
		}
		if err := w.close(); err != nil {
			t.Error(err)
		}
	})
	t.Run("one that outlived its time", func(t *testing.T) {
		// Arrange
		w, _ := hired(t, context.Background(), func(string, []int, int) string { return "expires" })
		if _, err := w.visit(context.Background(), request{File: "/p/a", Tests: []string{}}, time.Minute); err != nil {
			t.Fatal(err)
		}

		// Act
		_, err := w.visit(context.Background(), request{File: "/p/a"}, time.Minute)

		// Assert
		if err == nil || !strings.Contains(err.Error(), "a worker outlived the 36m0s one may, 2 visits in") {
			t.Errorf("visit: %v", err)
		}
		if err := w.close(); err != nil {
			t.Error(err)
		}
	})
	t.Run("an interrupted one", func(t *testing.T) {
		// Arrange: the interrupt comes while the test runs.
		ctx, interrupt := context.WithCancelCause(context.Background())
		w, _ := hired(t, ctx, func(string, []int, int) string {
			interrupt(errors.New("SIGINT"))
			return "stalls"
		})

		// Act
		_, err := w.visit(ctx, request{File: "/p/a"}, time.Minute)

		// Assert
		if err == nil || !strings.Contains(err.Error(), "SIGINT") {
			t.Errorf("visit: %v", err)
		}
		if err := w.close(); err != nil {
			t.Error(err)
		}
	})
}

// crewOf is a crew whose workers are all of the fake vitest hired has. hires
// counts them, and each refresh is told of.
func crewOf(t *testing.T, jobs int, refresh func() error) (c *crew, hires *atomic.Int64) {
	t.Helper()
	hires = &atomic.Int64{}
	// The workers' directories are removed after the crew is dismissed, since
	// the first of a test's stands before any cleanup of its own.
	t.TempDir()
	c = newCrew(jobs, func(_ context.Context, _ int, at place) (*worker, error) {
		hires.Add(1)
		w, _ := hired(t, context.Background(), pass)
		w.at = at
		return w, nil
	}, refresh)
	t.Cleanup(func() {
		if err := c.dismiss(); err != nil {
			t.Errorf("dismiss: %v", err)
		}
	})
	return c, hires
}

// taken takes a worker and frees it again.
func taken(t *testing.T, c *crew, at place, fresh bool) *worker {
	t.Helper()
	w, err := c.take(context.Background(), at, fresh)
	if err != nil {
		t.Fatal(err)
	}
	c.free(w)
	return w
}

func TestACrewKeepsWhatCanServe(t *testing.T) {
	// Arrange
	c, hires := crewOf(t, 1, func() error { return nil })

	// Act
	first := taken(t, c, node, false)
	same := taken(t, c, node, true) // unmarked, so as good as new
	first.marked = true
	kept := taken(t, c, node, false)
	other := taken(t, c, page, false)
	back := taken(t, c, node, false)
	elsewhere := taken(t, c, place{"vitest.integration.config.ts", "node"}, false)

	// Assert
	if same != first || kept != first || back != first || other == first || elsewhere == first || hires.Load() != 3 {
		t.Errorf("a worker that could serve was replaced, by one of %d", hires.Load())
	}
}

func TestACrewReplacesWhatCannotServe(t *testing.T) {
	for name, tc := range map[string]struct {
		spoil func(*worker)
		fresh bool
	}{
		"one a test ran in, where a fresh one is asked": {func(w *worker) { w.marked = true }, true},
		"one that holds what a visit left":              {func(w *worker) { w.held = "Timeout" }, false},
		"one whose life is nearly over":                 {func(w *worker) { w.since = w.since.Add(-2 * crewAge) }, false},
		"one that is full":                              {func(w *worker) { w.full = true }, false},
		"a dead one":                                    {func(w *worker) { w.kill() }, false},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			c, _ := crewOf(t, 1, func() error { return nil })
			spoilt := taken(t, c, node, false)
			tc.spoil(spoilt)

			// Act
			next := taken(t, c, node, tc.fresh)

			// Assert
			if next == spoilt || spoilt.alive() || !next.serves() {
				t.Errorf("the same serves on: %t, and it lives: %t", next == spoilt, spoilt.alive())
			}
		})
	}
}

// A WORKER THAT CAN SERVE NOBODY GOES FIRST for one hired.
func TestACrewLetsGoOfWhatCannotServe(t *testing.T) {
	// Arrange: two idle, both used, the later one unable to serve.
	c, hires := crewOf(t, 2, func() error { return nil })
	good, err := c.take(context.Background(), node, false)
	if err != nil {
		t.Fatal(err)
	}
	spoilt, err := c.take(context.Background(), node, false)
	if err != nil {
		t.Fatal(err)
	}
	good.marked, spoilt.marked, spoilt.held = true, true, "TCPServerWrap"
	c.free(good)
	c.free(spoilt)

	// Act
	next := taken(t, c, node, true)

	// Assert
	if spoilt.alive() || !good.alive() || next == good || hires.Load() != 3 {
		t.Errorf("the good one lives: %t, the spoilt one: %t, of %d hired", good.alive(), spoilt.alive(), hires.Load())
	}
}

// A CREW THAT SERVED ITS TIME IS HIRED ANEW, all of it at once: what refresh
// does, it does while no worker lives.
func TestACrewIsHiredAnewTogether(t *testing.T) {
	// Arrange: a job holds one worker of two.
	var held *worker
	var freed atomic.Bool
	refreshes := 0
	c, _ := crewOf(t, 2, func() error {
		if refreshes++; !freed.Load() || held.alive() {
			t.Error("refreshed while a job held its worker")
		}
		return nil
	})
	held, err := c.take(context.Background(), node, false)
	if err != nil {
		t.Fatal(err)
	}
	c.since = time.Now().Add(-crewAge - time.Minute)

	// Act
	next := make(chan *worker)
	go func() {
		w, err := c.take(context.Background(), node, false)
		if err != nil {
			t.Errorf("take: %v", err)
		}
		next <- w
	}()
	freed.Store(true)
	c.free(held)
	w := <-next
	c.free(w)
	again := taken(t, c, node, false)

	// Assert
	if w == held || again != w || refreshes != 1 {
		t.Errorf("refreshed %d times, the old worker serving on: %t", refreshes, w == held)
	}
}

// WHAT GOES WRONG AS A WORKER ENDS IS SAID, though it was stopped, and a stop
// alone is nothing wrong.
func TestAWorkerSaysWhatItsEndFailed(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"stopped, its run says so":          {context.Canceled, ""},
		"what is left could not be removed": {errors.New("directory not empty"), "directory not empty"},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			exec := func(ctx context.Context, _ proc.Cmd) (proc.Result, error) {
				<-ctx.Done()
				return proc.Result{}, tc.err
			}
			w, err := hire(context.Background(), context.Background(), exec, &crewWide{}, nil, "worker.mjs", filepath.Join(t.TempDir(), "1"), plan{}, nil)
			if err != nil {
				t.Fatal(err)
			}

			// Act
			err = w.close()

			// Assert
			if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("close: %v, want %q", err, tc.want)
			}
		})
	}
}

// WHAT FAILS A JOB LEAVES ITS SEAT to the others, which would wait for good.
func TestACrewSaysWhatFailed(t *testing.T) {
	t.Run("no worker can be hired", func(t *testing.T) {
		// Arrange
		c := newCrew(1, func(context.Context, int, place) (*worker, error) { return nil, errors.New("no more") }, func() error { return nil })

		// Act and assert
		for range 2 {
			if _, err := c.take(context.Background(), node, false); err == nil || !strings.Contains(err.Error(), "no more") {
				t.Errorf("take: %v", err)
			}
		}
	})
	t.Run("the crew cannot be hired anew", func(t *testing.T) {
		// Arrange
		c, _ := crewOf(t, 2, func() error { return errors.New("no ports") })
		c.since = time.Now().Add(-crewAge - time.Minute)

		// Act
		_, err := c.take(context.Background(), node, false)

		// Assert
		if err == nil || !strings.Contains(err.Error(), "no ports") || len(c.seats) != 2 {
			t.Errorf("take: %v, leaving %d seats of 2", err, len(c.seats))
		}
	})
}

// ending is a context that ends, with cause, as it is waited on for the nth time.
type ending struct {
	context.Context
	n     int
	end   context.CancelCauseFunc
	cause error
}

func (e *ending) Done() <-chan struct{} {
	if e.n--; e.n == 0 {
		e.end(e.cause)
	}
	return e.Context.Done()
}

// A JOB THAT NEED NOT GO ON WAITS NO LONGER, for a place in the crew or for
// core seats: another failed, and the measurement ends with why.
func TestAWaitForAWorkerEndsWithItsJob(t *testing.T) {
	failed := errors.New("another job failed")
	for name, tc := range map[string]struct {
		jobs int
		// aged says the crew is due to be hired anew, for which take waits for
		// every place there is.
		aged bool
		// wait is the one that cannot be granted, with one place held.
		wait int
	}{"for a place": {1, false, 1}, "for every place, holding some": {3, true, 3}} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			c, _ := crewOf(t, tc.jobs, func() error { return nil })
			w, err := c.take(context.Background(), node, false)
			if err != nil {
				t.Fatal(err)
			}
			if tc.aged {
				c.since = time.Now().Add(-crewAge - time.Minute)
			}
			ctx, end := context.WithCancelCause(context.Background())
			job := &ending{ctx, tc.wait, end, failed}

			// Act
			_, err = c.take(job, node, false)

			// Assert
			if !errors.Is(err, failed) || job.n != 0 || len(c.seats) != tc.jobs-1 {
				t.Errorf("take: %v, with %d waits to go, leaving %d places, want %d", err, job.n, len(c.seats), tc.jobs-1)
			}
			c.free(w)
		})
	}
	t.Run("for core seats", func(t *testing.T) {
		// Arrange: the job ends as the pool is asked, which gives none until then.
		ctx, end := context.WithCancelCause(context.Background())
		over := make(chan struct{})
		p := &pool{taking: func(int) error { end(failed); <-over; return errors.New("too late") }}
		c := seatedCrew(t, p)

		// Act
		_, err := c.take(ctx, node, false)
		close(over)

		// Assert
		if !errors.Is(err, failed) || !strings.Contains(err.Error(), "waited for core seats") || len(c.seats) != 1 {
			t.Errorf("take: %v, leaving %d places of 1", err, len(c.seats))
		}
	})
}

// A SEAT IS FRESH only while every worker it had was.
func TestASeatRemembersWhereItRan(t *testing.T) {
	// Arrange
	c, _ := crewOf(t, 1, func() error { return nil })
	taken(t, c, node, false).marked = true

	// Act
	s, err := c.seat(context.Background(), node, false)
	if err != nil {
		t.Fatal(err)
	}
	mixed := s.fresh()
	err = s.change(context.Background(), true)
	changed := s.fresh()
	s.leave()
	s.leave()
	only, errOnly := c.seat(context.Background(), node, true)

	// Assert
	if err != nil || errOnly != nil {
		t.Fatal(err, errOnly)
	}
	if mixed || changed || !only.fresh() {
		t.Errorf("fresh with a used worker: %t, once changed: %t, with a new one: %t", mixed, changed, only.fresh())
	}
	only.leave()
	if len(c.seats) != 1 {
		t.Errorf("%d seats of 1 are free", len(c.seats))
	}
}

// pool is a measurement's core seats: held says how often each process holds
// its own now, and most how many times seats were taken.
type pool struct {
	held map[string]int
	most int
	// taking runs as a process is given its seats, and giving as it gives them back.
	taking, giving func(n int) error
}

func (p *pool) seats() *proc.Seats {
	p.held = map[string]int{}
	return &proc.Seats{Log: quiet(), Now: time.Now, Hold: func(id string, _ int, _ float64) (func() error, error) {
		p.most++
		if p.taking != nil {
			if err := p.taking(p.most); err != nil {
				return nil, err
			}
		}
		p.held[id]++
		return func() error {
			p.held[id]--
			if p.giving != nil {
				return p.giving(p.most)
			}
			return nil
		}, nil
	}}
}

// seatedCrew is a crew of one job whose workers hold p's seats.
func seatedCrew(t *testing.T, p *pool) *crew {
	t.Helper()
	seats := p.seats()
	return newCrew(1, func(ctx context.Context, _ int, at place) (*worker, error) {
		h, err := seats.Holder(nodeProgram, 1)
		if err != nil {
			t.Fatal(err)
		}
		w, _, err := hiredWith(t, ctx, h, pass)
		if err == nil {
			w.at = at
		}
		return w, err
	}, func() error { return nil })
}

// A WORKER HOLDS CORE SEATS ONLY WHILE IT SERVES, under one name for its whole
// life: one that kept them while idle would keep a merge gate waiting.
func TestAWorkerHoldsItsCoreSeatsOnlyWhileItServes(t *testing.T) {
	// Arrange
	p := &pool{}
	c := seatedCrew(t, p)

	// Act
	var serving, idle []int
	for range 2 {
		w, err := c.take(context.Background(), node, false)
		if err != nil {
			t.Fatal(err)
		}
		serving = append(serving, p.held["redundancy:node#1"])
		c.free(w)
		idle = append(idle, p.held["redundancy:node#1"])
	}
	err := c.dismiss()

	// Assert
	if err != nil || !slices.Equal(serving, []int{1, 1}) || !slices.Equal(idle, []int{0, 0}) || len(p.held) != 1 {
		t.Errorf("held %v serving and %v idle, by %v (%v)", serving, idle, p.held, err)
	}
}

// A WORKER IS CHARGED WHAT ITS HOLDS USED: what it used between two counts to the
// later, and all of it once it is gone, though no visit told.
func TestAWorkerIsChargedWhatItUsed(t *testing.T) {
	// Arrange: each hold lasts an hour, and the process uses ten in all.
	var held []float64
	seats := &proc.Seats{Log: quiet(), Now: time.Now, Hold: func(_ string, _ int, uses float64) (func() error, error) {
		held = append(held, uses)
		return func() error { return nil }, nil
	}}
	h, err := seats.Holder(nodeProgram, 4)
	if err != nil {
		t.Fatal(err)
	}
	runs := make(chan struct{})
	tests := &proc.Counter{Name: "x", Procs: 1, Exec: func(ctx context.Context, _ proc.Cmd) (proc.Result, error) {
		close(runs)
		<-ctx.Done()
		return proc.Result{CPU: 10 * time.Hour}, nil
	}}
	w, err := hire(context.Background(), context.Background(), tests.Run, &crewWide{}, h, "worker.mjs", filepath.Join(t.TempDir(), "1"), plan{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	<-runs
	serve := func(cpu time.Duration) {
		w.cpu += cpu
		w.serving = time.Now().Add(-time.Hour)
		if err := w.release(); err != nil {
			t.Fatal(err)
		}
	}
	again := func() {
		if err := w.hold(context.Background()); err != nil {
			t.Fatal(err)
		}
	}

	// Act
	for range 3 {
		serve(time.Hour) // 3 hours of CPU in 3
		again()
	}
	serve(0)
	w.cpu += 3 * time.Hour // between two holds
	again()
	serve(0) // 6 in 5
	again()
	w.kill()
	serve(0) // 10 in 6
	again()
	err = errors.Join(w.release(), w.close())

	// Assert
	want := []float64{4, 4, 4, 1, 0.75, 1.2, 10. / 6}
	near := func(a, b float64) bool { return a-b < 0.01 && b-a < 0.01 }
	if err != nil || !slices.EqualFunc(held, want, near) {
		t.Errorf("held %.3v, want %.3v (%v)", held, want, err)
	}
}

// A WAIT FOR SEATS MAY OUTLAST A WORKER, which then serves nobody.
func TestAWorkerWhoseTimeRanOutWaitingGivesWay(t *testing.T) {
	// Arrange
	p := &pool{}
	c := seatedCrew(t, p)
	first := taken(t, c, node, false)
	p.taking = func(n int) error {
		if n == 2 {
			first.since = time.Now().Add(-2*crewAge - time.Minute)
		}
		return nil
	}

	// Act
	second, err := c.take(context.Background(), node, false)
	if err != nil {
		t.Fatal(err)
	}

	// Assert
	if second == first || first.alive() || p.held["redundancy:node#1"] != 0 || p.held["redundancy:node#2"] != 1 {
		t.Errorf("the same worker %t, the first alive %t, held %v", second == first, first.alive(), p.held)
	}
	c.free(second)
	if err := c.dismiss(); err != nil {
		t.Error(err)
	}
}

// SEATS THAT CANNOT BE HAD, OR GIVEN BACK, are said to who asks next, and the
// job's own place in the crew stays free for it.
func TestACrewSaysWhatItsCoreSeatsFailed(t *testing.T) {
	refuse := func(at int, why string) func(int) error {
		return func(n int) error {
			if n == at {
				return errors.New(why)
			}
			return nil
		}
	}
	for _, tc := range []struct {
		name string
		pool *pool
		// served is how many jobs are served first.
		served int
		want   string
	}{
		{"none for a worker to be hired", &pool{taking: refuse(1, "no pool")}, 0, "no pool"},
		{"none for an idle one", &pool{taking: refuse(2, "no pool")}, 1, "no pool"},
		{"they do not go back", &pool{giving: refuse(1, "cannot unlock")}, 1, "give back the core seats of node: cannot unlock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			c := seatedCrew(t, tc.pool)
			for range tc.served {
				taken(t, c, node, false)
			}

			// Act
			_, err := c.take(context.Background(), node, false)
			free := len(c.seats)
			w, again := c.take(context.Background(), node, false)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.want) || free != 1 || again != nil {
				t.Fatalf("take: %v, leaving %d of 1 places, then %v", err, free, again)
			}
			c.free(w)
			if err := c.dismiss(); err != nil {
				t.Error(err)
			}
		})
	}
}
