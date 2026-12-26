package proc

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/testrun/internal/cores"
)

// keptLog keeps every line, an error's marked.
type keptLog struct{ lines []string }

func (l *keptLog) Infof(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}
func (l *keptLog) Errorf(format string, args ...any) {
	l.lines = append(l.lines, "ERROR: "+fmt.Sprintf(format, args...))
}

// seatsOf are Seats whose holder is hold, on a clock standing at the start.
func seatsOf(hold func(string, int, float64) (func() error, error)) *Seats {
	now := time.Unix(0, 0)
	return &Seats{Hold: hold, Pid: 7, Log: noLog{}, Now: func() time.Time { return now }}
}

func TestEveryProcessHoldsTheSeatsOfItsCoresWhileItRuns(t *testing.T) {
	cases := []struct {
		name         string
		procs, width int
		cores        float64
	}{
		{"one core", 1, 1, 1},
		{"a seat's cores", 2, 1, 2},
		{"more than a seat's", 3, 2, 3},
		{"the most one may use", WideProcs, cores.FirstUnitSeats, 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			var order []string
			s := seatsOf(func(id string, width int, uses float64) (func() error, error) {
				order = append(order, fmt.Sprintf("hold %s %d %g", id, width, uses))
				return func() error { order = append(order, "release"); return nil }, nil
			})
			var env []string
			c := &Counter{Name: "x", Procs: tc.procs, Seats: s, Exec: func(_ context.Context, cmd Cmd) (Result, error) {
				order, env = append(order, "run"), cmd.Env
				return Result{}, nil
			}}

			// Act
			_, err := c.Run(context.Background(), Cmd{Path: "/bin/go", Env: []string{"A=1"}})

			// Assert
			want := []string{fmt.Sprintf("hold redundancy:go#1 %d %g", tc.width, tc.cores), "run", "release"}
			if err != nil || !slices.Equal(order, want) {
				t.Fatalf("%q (%v), want %q", order, err, want)
			}
			marks := []string{cores.NestedEnv + "=7", cores.UnitEnvEntry(7, "redundancy:go#1"), "A=1", fmt.Sprintf("GOMAXPROCS=%d", tc.procs)}
			if !slices.Equal(env, marks) {
				t.Fatalf("env %q, want %q", env, marks)
			}
		})
	}
}

// A PROCESS THAT SERVES MANY RUNS holds its seats for each alone, always under
// the name its environment carries.
func TestAHolderHoldsItsSeatsAnewUnderOneName(t *testing.T) {
	// Arrange
	var order []string
	s := seatsOf(func(id string, width int, _ float64) (func() error, error) {
		order = append(order, fmt.Sprintf("hold %s %d", id, width))
		return func() error { order = append(order, "release"); return nil }, nil
	})
	h, err := s.Holder("/bin/node", 3)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	for range 2 {
		release, err := h.Hold(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if err := release(0, 0); err != nil {
			t.Fatal(err)
		}
	}

	// Assert
	if want := []string{"hold redundancy:node#1 2", "release", "hold redundancy:node#1 2", "release"}; !slices.Equal(order, want) {
		t.Errorf("%q, want %q", order, want)
	}
	if want := []string{cores.NestedEnv + "=7", cores.UnitEnvEntry(7, "redundancy:node#1")}; !slices.Equal(h.Env(), want) {
		t.Errorf("env %q, want %q", h.Env(), want)
	}
}

// A PROCESS THAT SERVES MANY RUNS IS CHARGED BY ITS HOLDS, those of every process
// of its kind together, each hold what had ended as it asked.
func TestAHoldIsChargedWhatTheEndedHoldsOfItsKindUsed(t *testing.T) {
	const second = time.Second
	type step struct {
		// by is which holder, taking its seats, or giving them back having used cpu.
		by   string
		back bool
		cpu  time.Duration
		wall time.Duration
	}
	take := func(by string) step { return step{by: by} }
	give := func(by string, cpu, wall time.Duration) step { return step{by, true, cpu, wall} }
	for name, tc := range map[string]struct {
		steps []step
		want  []float64
	}{
		"one process's own": {[]step{
			take("a"), give("a", second, 2*second), take("a"), give("a", second, 2*second), take("a"), give("a", second, 2*second),
			take("a"), give("a", 5*second, 2*second), take("a"),
		}, []float64{2, 2, 2, 0.5, 1}},
		"several that overlap": {[]step{
			take("a"), take("b"), take("c"), give("b", second, 2*second), give("a", second, 2*second), take("a"),
			give("c", second, 2*second), take("b"), give("a", 5*second, 2*second), take("c"),
		}, []float64{2, 2, 2, 2, 0.5, 1}},
		"one whose use is not known says nothing": {[]step{
			take("a"), give("a", second, 2*second), take("a"), give("a", second, 2*second), take("a"), give("a", 0, 0), take("a"),
		}, []float64{2, 2, 2, 2}},
		"another width is another kind": {[]step{
			take("a"), give("a", second, 2*second), take("a"), give("a", second, 2*second), take("a"), give("a", second, 2*second), take("wide"),
		}, []float64{2, 2, 2, 3}},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			var held []float64
			s := seatsOf(func(_ string, _ int, uses float64) (func() error, error) {
				held = append(held, uses)
				return func() error { return nil }, nil
			})
			holders, release := map[string]*Holder{}, map[string]func(cpu, wall time.Duration) error{}
			for by, procs := range map[string]int{"a": 2, "b": 2, "c": 2, "wide": 3} {
				h, err := s.Holder("/bin/node", procs)
				if err != nil {
					t.Fatal(err)
				}
				holders[by] = h
			}

			// Act
			for _, step := range tc.steps {
				var err error
				if step.back {
					err = release[step.by](step.cpu, step.wall)
				} else {
					release[step.by], err = holders[step.by].Hold(context.Background())
				}
				if err != nil {
					t.Fatal(err)
				}
			}

			// Assert
			if !slices.Equal(held, tc.want) {
				t.Errorf("held %v, want %v", held, tc.want)
			}
		})
	}
}

func TestNoSeatsHoldNothing(t *testing.T) {
	// Act
	h, err := (*Seats)(nil).Holder("/bin/node", 1)
	release, errHold := h.Hold(context.Background())

	// Assert
	if err != nil || errHold != nil || len(h.Env()) != 0 || release(time.Second, time.Second) != nil {
		t.Errorf("a holder of no seats: %v, %v, env %q", err, errHold, h.Env())
	}
}

func TestAProcessThatCannotHoldItsSeatsNeverStarts(t *testing.T) {
	broken := errors.New("the pool is gone")
	cases := []struct {
		name  string
		procs int
		want  string
	}{
		{"its seats cannot be taken", 2, "the pool is gone"},
		{"it would use more cores than one may", WideProcs + 1, "go would use 5 cores; one process of a measurement may use at most 4"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			ran := false
			c := &Counter{Name: "x", Procs: tc.procs,
				Seats: seatsOf(func(string, int, float64) (func() error, error) { return nil, broken }),
				Exec:  func(context.Context, Cmd) (Result, error) { ran = true; return Result{}, nil }}

			// Act
			_, err := c.Run(context.Background(), Cmd{Path: "/bin/go"})

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.want) || ran {
				t.Fatalf("err %v, ran %t; want %q", err, ran, tc.want)
			}
		})
	}
}

func TestSeatsThatWillNotGoBackAreAnError(t *testing.T) {
	// Arrange: the process fails too.
	c := &Counter{Name: "x", Procs: 2,
		Seats: seatsOf(func(string, int, float64) (func() error, error) {
			return func() error { return errors.New("cannot unlock") }, nil
		}),
		Exec: func(context.Context, Cmd) (Result, error) { return Result{}, errors.New("no such command") }}

	// Act
	_, err := c.Run(context.Background(), Cmd{Path: "/bin/go"})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "no such command") || !strings.Contains(err.Error(), "give back the core seats of /bin/go: cannot unlock") {
		t.Fatalf("err = %v, want both", err)
	}
}

// ran is one process of a measurement: what it runs, on how many cores, and how
// it ends.
type ran struct {
	path  string
	args  []string
	procs int
	res   Result
	err   error
}

// usedFor is a test's process on two cores that used cpu seconds of CPU in wall.
func usedFor(cpu, wall float64) ran {
	seconds := func(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }
	return ran{path: "/bin/shop.test", args: []string{"-test.v"}, procs: 2, res: Result{CPU: seconds(cpu), Wall: seconds(wall)}}
}

// of is p run as another program, told args, on procs cores.
func (p ran) of(procs int, path string, args ...string) ran {
	p.path, p.args, p.procs = path, args, procs
	return p
}

// A PROCESS IS CHARGED WHAT ITS KIND USED, never the width it may use while
// nothing uses it.
func TestAProcessIsChargedWhatTheEndedOnesOfItsKindUsed(t *testing.T) {
	timedOut, cut := usedFor(20, 10), usedFor(0, 1000)
	timedOut.res.TimedOut = true
	cut.err = errors.New("its output cannot be read")
	cases := []struct {
		name string
		runs []ran
		// want is each run's width and cores.
		want []string
	}{
		{"the first ones at their procs, the next at what those used", []ran{usedFor(1, 2), usedFor(1, 2), usedFor(1, 2), usedFor(1, 2)}, []string{"1 2", "1 2", "1 2", "1 0.5"}},
		{"each counts for as long as it ran", []ran{usedFor(1, 1), usedFor(1, 1), usedFor(1, 2), usedFor(1, 1)}, []string{"1 2", "1 2", "1 2", "1 0.75"}},
		{"never more than its procs", []ran{usedFor(9, 2), usedFor(9, 2), usedFor(9, 2), usedFor(1, 2)}, []string{"1 2", "1 2", "1 2", "1 2"}},
		{"never less than the budget's least", []ran{usedFor(0.1, 100), usedFor(0.1, 100), usedFor(0.1, 100), usedFor(1, 2)}, []string{"1 2", "1 2", "1 2", "1 0.25"}},
		{"one ended at its time limit counts", []ran{usedFor(5, 45), usedFor(5, 45), timedOut, usedFor(1, 2)}, []string{"1 2", "1 2", "1 2", "1 0.3"}},
		{"one that could not be run to its end does not", []ran{usedFor(1, 2), usedFor(1, 2), cut, usedFor(1, 2), usedFor(1, 2)}, []string{"1 2", "1 2", "1 2", "1 2", "1 0.5"}},
		{"a build is not averaged with a test", []ran{
			usedFor(1, 2), usedFor(1, 2), usedFor(1, 2),
			usedFor(6, 2).of(4, "go", "test"), usedFor(6, 2).of(4, "go", "test"), usedFor(6, 2).of(4, "go", "test"),
			usedFor(6, 2).of(4, "go", "test"), usedFor(1, 2),
		}, []string{"1 2", "1 2", "1 2", "2 4", "2 4", "2 4", "2 3", "1 0.5"}},
		{"one program on another width is another kind", []ran{
			usedFor(1, 2).of(2, "go", "test"), usedFor(1, 2).of(2, "go", "test"), usedFor(1, 2).of(2, "go", "test"), usedFor(1, 2).of(4, "go", "test"),
		}, []string{"1 2", "1 2", "1 2", "2 4"}},
		{"one program told to do other work is another kind", []ran{
			usedFor(1, 2).of(2, "npx", "vitest", "run"), usedFor(1, 2).of(2, "npx", "vitest", "run"), usedFor(1, 2).of(2, "npx", "vitest", "run"),
			usedFor(1, 2).of(2, "npx", "stryker", "run"),
		}, []string{"1 2", "1 2", "1 2", "1 2"}},
		{"what flags alone tell a program is no other kind", []ran{
			usedFor(1, 2).of(2, "shop.test", "-test.run=^A$"), usedFor(1, 2).of(2, "shop.test", "-test.run=^B$"), usedFor(1, 2).of(2, "shop.test"),
			usedFor(1, 2).of(2, "shop.test", "-test.run=^C$"),
		}, []string{"1 2", "1 2", "1 2", "1 0.5"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			var got []string
			s := seatsOf(func(_ string, width int, uses float64) (func() error, error) {
				got = append(got, fmt.Sprintf("%d %.4g", width, uses))
				return func() error { return nil }, nil
			})
			var next ran
			c := &Counter{Name: "x", Procs: 1, Seats: s, Exec: func(context.Context, Cmd) (Result, error) { return next.res, next.err }}

			// Act
			for _, next = range tc.runs {
				if _, err := c.RunWide(context.Background(), Cmd{Path: next.path, Args: next.args}, next.procs); !errors.Is(err, next.err) {
					t.Fatal(err)
				}
			}

			// Assert
			if !slices.Equal(got, tc.want) {
				t.Fatalf("held %q, want %q", got, tc.want)
			}
		})
	}
}

// PROCESSES THAT RUN AT ONCE each hold what had ended when they asked.
func TestProcessesThatRunAtOnceAreEachChargedByWhatHadEnded(t *testing.T) {
	// Arrange: no process of a round ends before all of it runs.
	const round = 8
	var mu sync.Mutex
	var held []float64
	s := seatsOf(func(_ string, _ int, uses float64) (func() error, error) {
		mu.Lock()
		defer mu.Unlock()
		held = append(held, uses)
		return func() error { return nil }, nil
	})
	var running *sync.WaitGroup
	c := &Counter{Name: "x", Procs: 2, Seats: s, Exec: func(context.Context, Cmd) (Result, error) {
		running.Done()
		running.Wait()
		return Result{CPU: time.Second, Wall: 2 * time.Second}, nil
	}}

	// Act
	for range 2 {
		running = &sync.WaitGroup{}
		running.Add(round)
		errs := make(chan error, round)
		for range round {
			go func() {
				_, err := c.Run(context.Background(), Cmd{Path: "p"})
				errs <- err
			}()
		}
		for range round {
			if err := <-errs; err != nil {
				t.Fatal(err)
			}
		}
	}

	// Assert
	want := append(slices.Repeat([]float64{2}, round), slices.Repeat([]float64{0.5}, round)...)
	if !slices.Equal(held, want) {
		t.Fatalf("held %v, want %v", held, want)
	}
}

// AN INTERRUPT ENDS A WAIT FOR SEATS, and seats that come after go back.
func TestAnInterruptEndsAWaitForSeats(t *testing.T) {
	// Arrange
	asked, grant, back := make(chan struct{}), make(chan struct{}), make(chan struct{})
	log := &keptLog{}
	s := seatsOf(func(string, int, float64) (func() error, error) {
		close(asked)
		<-grant
		return func() error { close(back); return nil }, nil
	})
	s.Log = log
	ran := false
	c := &Counter{Name: "x", Procs: 2, Seats: s, Exec: func(context.Context, Cmd) (Result, error) { ran = true; return Result{}, nil }}
	ctx, cancel := context.WithCancelCause(context.Background())
	go func() {
		<-asked
		cancel(errors.New("terminated received"))
	}()

	// Act
	_, err := c.Run(ctx, Cmd{Path: "/bin/go"})
	close(grant)
	<-back

	// Assert
	if err == nil || !strings.Contains(err.Error(), "go waited for core seats: terminated received") || ran || len(log.lines) != 0 {
		t.Fatalf("err %v, ran %t, log %q", err, ran, log.lines)
	}
}

// A process that asks how the host is holds no seat: it may be what the
// holders wait for.
func TestAProcessThatOnlyAsksHoldsNoSeat(t *testing.T) {
	// Arrange
	c := &Counter{Name: "x", Procs: 2,
		Seats: seatsOf(func(string, int, float64) (func() error, error) { return nil, errors.New("asked for a seat") }),
		Exec:  func(context.Context, Cmd) (Result, error) { return Result{CPU: time.Second}, nil }}

	// Act
	_, err := c.Ask(context.Background(), Cmd{Path: "sysctl"})

	// Assert
	if err != nil || c.Processes != 1 || c.Used() != time.Second {
		t.Fatalf("%v; %d processes, %s", err, c.Processes, c.Used())
	}
}

func TestSeatsSayWhatTheirProcessesWaitedAndUsed(t *testing.T) {
	cases := []struct {
		name string
		res  Result
		want string
	}{
		{"what they used against what they were charged", Result{CPU: time.Second, Wall: 2 * time.Second},
			"redundancy: 4 processes held core seats, having waited 12s for them between them; the 4 holds that ended used 0.50 cores each on average, for which the core budget charges 1.62"},
		{"none whose use is known", Result{},
			"redundancy: 4 processes held core seats, having waited 12s for them between them; no use of them is known"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: each of four waits takes three seconds, and the fourth
			// process is charged what the first three used.
			now, log := time.Unix(0, 0), &keptLog{}
			s := seatsOf(func(string, int, float64) (func() error, error) {
				now = now.Add(3 * time.Second)
				return func() error { return nil }, nil
			})
			s.Log, s.Now = log, func() time.Time { return now }
			c := &Counter{Name: "x", Procs: 2, Seats: s, Exec: func(context.Context, Cmd) (Result, error) { return tc.res, nil }}
			for range 4 {
				if _, err := c.Run(context.Background(), Cmd{Path: "p"}); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			s.Say()

			// Assert
			if !slices.Equal(log.lines, []string{tc.want}) {
				t.Fatalf("log %q, want %q", log.lines, tc.want)
			}
		})
	}
}

func TestASparseLogPassesOneLineAnIntervalAndEveryError(t *testing.T) {
	// Arrange
	now, kept := time.Unix(100, 0), &keptLog{}
	l := &SparseLog{Log: kept, Every: time.Minute, Now: func() time.Time { return now }}

	// Act
	l.Infof("wait %d", 1)
	now = now.Add(59 * time.Second)
	l.Infof("wait %d", 2)
	l.Errorf("broken %d", 1)
	now = now.Add(time.Second)
	l.Infof("wait %d", 3)

	// Assert
	if want := []string{"wait 1", "ERROR: broken 1", "wait 3"}; !slices.Equal(kept.lines, want) {
		t.Fatalf("log %q, want %q", kept.lines, want)
	}
}
