package proc

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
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

func TestSeatsSayHowLongTheyWereWaitedFor(t *testing.T) {
	// Arrange: each of two waits takes three seconds.
	now, log := time.Unix(0, 0), &keptLog{}
	s := seatsOf(nil)
	s.Log, s.Now = log, func() time.Time { return now }
	s.Hold = func(string, int, float64) (func() error, error) {
		now = now.Add(3 * time.Second)
		return func() error { return nil }, nil
	}
	c := &Counter{Name: "x", Procs: 2, Seats: s, Exec: func(context.Context, Cmd) (Result, error) { return Result{}, nil }}
	for range 2 {
		if _, err := c.Run(context.Background(), Cmd{Path: "p"}); err != nil {
			t.Fatal(err)
		}
	}

	// Act
	s.Say()

	// Assert
	if want := "redundancy: 2 processes held core seats, having waited 6s for them between them"; !slices.Equal(log.lines, []string{want}) {
		t.Fatalf("log %q, want %q", log.lines, want)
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
