package clock

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"zettel/logging/clock/census"
)

// counted is one call a clock made of the census.
type counted struct {
	kind     census.Kind
	d        time.Duration
	withdraw bool
}

// recording is a census that hands each call to the test.
type recording struct {
	calls chan counted
	sites chan string
}

func (r *recording) Add(kind census.Kind, site string, d time.Duration) error {
	r.sites <- site
	r.calls <- counted{kind: kind, d: d}
	return nil
}

func (r *recording) Withdraw(kind census.Kind, _ string, d time.Duration) error {
	r.calls <- counted{kind: kind, d: d, withdraw: true}
	return nil
}

// underCensus runs the test with every System counting into the census it
// answers.
func underCensus(t *testing.T) *recording {
	t.Helper()
	r := &recording{calls: make(chan counted, 1024), sites: make(chan string, 1024)}
	before := recorder
	recorder = r
	t.Cleanup(func() { recorder = before })
	return r
}

// nothingMore fails the test when the census was called again.
func (r *recording) nothingMore(t *testing.T) {
	t.Helper()
	select {
	case c := <-r.calls:
		t.Fatalf("the census was told %+v, want nothing more", c)
	default:
	}
}

func TestSystemAfterFiresForAnElapsedDuration(t *testing.T) {
	// Act.
	fired := System{}.After(0)

	// Assert: a zero duration has already passed, so the value is ready.
	if at := <-fired; at.IsZero() {
		t.Fatal("After(0) yielded the zero instant")
	}
}

func TestSystemNowIsTheWallClock(t *testing.T) {
	// Arrange.
	before := time.Now()

	// Act.
	got := System{}.Now()

	// Assert.
	if got.Before(before) {
		t.Fatalf("Now() = %v, before the instant %v taken just prior", got, before)
	}
}

func TestSystemTimers(t *testing.T) {
	for _, underRun := range []bool{false, true} {
		t.Run(map[bool]string{false: "in production", true: "under a census"}[underRun], func(t *testing.T) {
			if underRun {
				underCensus(t)
			}

			t.Run("a timer fires, and fires again once reset", func(t *testing.T) {
				timer := System{}.NewTimer(time.Millisecond)
				<-timer.C
				if timer.Reset(time.Millisecond) {
					t.Fatal("Reset said a received timer was still going")
				}
				<-timer.C
				if timer.Stop() {
					t.Fatal("Stop said a received timer was still going")
				}
			})
			t.Run("a stopped timer says it was going, once", func(t *testing.T) {
				timer := System{}.NewTimer(time.Hour)
				if first, second := timer.Stop(), timer.Stop(); !first || second {
					t.Fatalf("Stop = %v then %v, want true then false", first, second)
				}
			})
			t.Run("a ticker ticks, and ticks again once reset", func(t *testing.T) {
				ticker := System{}.NewTicker(time.Millisecond)
				<-ticker.C
				<-ticker.C
				ticker.Stop()
				ticker.Reset(time.Millisecond)
				<-ticker.C
				ticker.Stop()
			})
			t.Run("a callback runs", func(t *testing.T) {
				ran := make(chan struct{})
				System{}.AfterFunc(time.Millisecond, func() { close(ran) })
				<-ran
			})
			t.Run("a stopped callback says it was going", func(t *testing.T) {
				if !(System{}).AfterFunc(time.Hour, func() { t.Error("a stopped callback ran") }).Stop() {
					t.Fatal("Stop said the callback had run")
				}
			})
		})
	}
}

func TestSystemContexts(t *testing.T) {
	because := errors.New("because")
	soon := func() time.Time { return time.Now().Add(time.Millisecond) }
	tests := []struct {
		name  string
		with  func(System, context.Context) (context.Context, context.CancelFunc)
		cause error
	}{
		{"WithTimeout", func(s System, p context.Context) (context.Context, context.CancelFunc) {
			return s.WithTimeout(p, time.Millisecond)
		}, context.DeadlineExceeded},
		{"WithTimeoutCause", func(s System, p context.Context) (context.Context, context.CancelFunc) {
			return s.WithTimeoutCause(p, time.Millisecond, because)
		}, because},
		{"WithDeadline", func(s System, p context.Context) (context.Context, context.CancelFunc) {
			return s.WithDeadline(p, soon())
		}, context.DeadlineExceeded},
		{"WithDeadlineCause", func(s System, p context.Context) (context.Context, context.CancelFunc) {
			return s.WithDeadlineCause(p, soon(), because)
		}, because},
	}
	for _, tt := range tests {
		for _, underRun := range []bool{false, true} {
			t.Run(tt.name+map[bool]string{false: " in production", true: " under a census"}[underRun], func(t *testing.T) {
				// Arrange.
				if underRun {
					underCensus(t)
				}

				// Act.
				ctx, cancel := tt.with(System{}, context.Background())
				defer cancel()
				_, bounded := ctx.Deadline()
				<-ctx.Done()

				// Assert.
				if !bounded || ctx.Err() != context.DeadlineExceeded || context.Cause(ctx) != tt.cause {
					t.Fatalf("bounded %v, Err %v, cause %v; want a deadline, DeadlineExceeded and %v", bounded, ctx.Err(), context.Cause(ctx), tt.cause)
				}
			})
		}
	}
}

// TestSystemAllocatesWhatTimeDoes pins that production pays nothing for the
// clock: what System adds to the standard library is one check.
func TestSystemAllocatesWhatTimeDoes(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name         string
		system, time func()
	}{
		{"NewTimer", func() { System{}.NewTimer(time.Hour).Stop() }, func() { time.NewTimer(time.Hour).Stop() }},
		{"NewTicker", func() { System{}.NewTicker(time.Hour).Stop() }, func() { time.NewTicker(time.Hour).Stop() }},
		{"AfterFunc", func() { System{}.AfterFunc(time.Hour, func() {}).Stop() }, func() { time.AfterFunc(time.Hour, func() {}).Stop() }},
		{"WithTimeout", func() { _, c := System{}.WithTimeout(ctx, time.Hour); c() }, func() { _, c := context.WithTimeout(ctx, time.Hour); c() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got, want := testing.AllocsPerRun(100, tt.system), testing.AllocsPerRun(100, tt.time)

			// Assert.
			if got > want {
				t.Fatalf("%v allocations, want the standard library's %v", got, want)
			}
		})
	}
}

func TestTheCensusCountsAWaitThatReachesItsEnd(t *testing.T) {
	const d = 2 * time.Millisecond
	tests := []struct {
		name string
		wait func(System)
		want census.Kind
	}{
		{"a timer", func(s System) { <-s.NewTimer(d).C }, census.Timer},
		{"a timer stopped after it was received", func(s System) { timer := s.NewTimer(d); <-timer.C; timer.Stop() }, census.Timer},
		{"a channel nobody can stop", func(s System) { <-s.After(d) }, census.After},
		{"a callback", func(s System) { ran := make(chan struct{}); s.AfterFunc(d, func() { close(ran) }); <-ran }, census.AfterFunc},
		{"a timeout", func(s System) {
			ctx, cancel := s.WithTimeout(context.Background(), d)
			<-ctx.Done()
			cancel()
		}, census.Timeout},
		{"a timeout sooner than its parent's", func(s System) {
			parent, cancelParent := context.WithTimeout(context.Background(), time.Hour)
			defer cancelParent()
			ctx, cancel := s.WithTimeout(parent, d)
			<-ctx.Done()
			cancel()
		}, census.Timeout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			r := underCensus(t)

			// Act.
			tt.wait(System{})

			// Assert.
			if got := <-r.calls; got != (counted{kind: tt.want, d: d}) {
				t.Fatalf("the census was told %+v, want one %s of %s", got, tt.want, d)
			}
			if site := <-r.sites; !strings.HasPrefix(site, "zettel/logging/") && site != "testing.tRunner" {
				t.Fatalf("site = %q, want a function", site)
			}
			r.nothingMore(t)
		})
	}
}

func TestTheCensusCountsADeadline(t *testing.T) {
	// Arrange.
	r := underCensus(t)

	// Act.
	ctx, cancel := System{}.WithDeadline(context.Background(), time.Now().Add(2*time.Millisecond))
	defer cancel()
	<-ctx.Done()

	// Assert: its length is what was left as it was armed.
	if got := <-r.calls; got.kind != census.Deadline || got.d <= 0 || got.d > 2*time.Millisecond {
		t.Fatalf("the census was told %+v, want a deadline of up to 2ms", got)
	}
}

// overParent is a context that ended at a deadline it never told anyone of.
type overParent struct{ context.Context }

func (overParent) Err() error                  { return context.DeadlineExceeded }
func (overParent) Deadline() (time.Time, bool) { return time.Time{}, false }

func TestTheCensusCountsNothingOfAWaitEndedBeforeItsEnd(t *testing.T) {
	ended := func(parent context.Context) func(System) {
		return func(s System) {
			ctx, cancel := s.WithTimeout(parent, time.Hour)
			<-ctx.Done()
			cancel()
		}
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	late, cancelLate := context.WithTimeout(context.Background(), 0)
	defer cancelLate()
	closed := make(chan struct{})
	close(closed)
	tests := []struct {
		name string
		wait func(System)
	}{
		{"a timer stopped", func(s System) { s.NewTimer(time.Hour).Stop() }},
		{"a callback stopped", func(s System) { s.AfterFunc(time.Hour, func() {}).Stop() }},
		{"a ticker stopped", func(s System) { s.NewTicker(time.Hour).Stop() }},
		{"a timeout cancelled", func(s System) { _, cancel := s.WithTimeout(context.Background(), time.Hour); cancel(); cancel() }},
		{"a timeout whose parent was cancelled", ended(cancelled)},
		{"a timeout whose parent's came first", ended(late)},
		{"a timeout whose parent hid its own", ended(doneParent{overParent{context.Background()}, closed})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			r := underCensus(t)

			// Act.
			tt.wait(System{})

			// Assert.
			r.nothingMore(t)
		})
	}
}

// doneParent gives a context the channel that says it is over.
type doneParent struct {
	context.Context
	done chan struct{}
}

func (p doneParent) Done() <-chan struct{} { return p.done }

func TestATimerNobodyReceivedIsWithdrawnAsItIsStopped(t *testing.T) {
	// Arrange: the wait has been counted, and nothing received its value.
	r := underCensus(t)
	timer := System{}.NewTimer(2 * time.Millisecond)
	added := <-r.calls

	// Act.
	stopped := timer.Stop()

	// Assert.
	want := counted{kind: census.Timer, d: 2 * time.Millisecond, withdraw: true}
	if got := <-r.calls; !stopped || added.withdraw || got != want {
		t.Fatalf("Stop = %v, the census was told %+v then %+v; want the count withdrawn", stopped, added, got)
	}
}

func TestAResetTimerIsCountedByItsNewLength(t *testing.T) {
	tests := []struct {
		name     string
		first    time.Duration
		received bool
		want     []counted
	}{
		{name: "reset while it was going", first: time.Hour, want: []counted{{kind: census.Timer, d: 3 * time.Millisecond}}},
		{name: "reset after it was received", first: 2 * time.Millisecond, received: true,
			want: []counted{{kind: census.Timer, d: 2 * time.Millisecond}, {kind: census.Timer, d: 3 * time.Millisecond}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			r := underCensus(t)
			timer := System{}.NewTimer(tt.first)
			if tt.received {
				<-timer.C
			}

			// Act.
			timer.Reset(3 * time.Millisecond)
			<-timer.C

			// Assert.
			var got []counted
			for range tt.want {
				got = append(got, <-r.calls)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("the census was told %+v, want %+v", got, tt.want)
			}
			r.nothingMore(t)
		})
	}
}

func TestTheCensusCountsEveryTickUntilTheTickerStops(t *testing.T) {
	// Arrange.
	r := underCensus(t)
	ticker := System{}.NewTicker(time.Millisecond)

	// Act: three ticks, then a new period, then the end.
	first := []counted{<-r.calls, <-r.calls, <-r.calls}
	ticker.Reset(2 * time.Millisecond)
	for got := <-r.calls; got.d != 2*time.Millisecond; got = <-r.calls {
		if got.d != time.Millisecond {
			t.Fatalf("the census was told %+v, want a tick of either period", got)
		}
	}
	ticker.Stop()
	control := ticker.control.(*countedTicker)

	// Assert.
	want := counted{kind: census.Ticker, d: time.Millisecond}
	if !reflect.DeepEqual(first, []counted{want, want, want}) {
		t.Fatalf("the census was told %+v, want three ticks of 1ms", first)
	}
	control.beat.mu.Lock()
	defer control.beat.mu.Unlock()
	if control.beat.timer.Stop() {
		t.Fatal("a stopped ticker's beat was still going")
	}
}

// failing is a census that cannot be written.
type failing struct{}

var errCensus = errors.New("no space")

func (failing) Add(census.Kind, string, time.Duration) error      { return errCensus }
func (failing) Withdraw(census.Kind, string, time.Duration) error { return errCensus }

func TestACensusThatCannotBeWrittenEndsTheProcess(t *testing.T) {
	// Arrange: a mark run here, not on its timer's goroutine, so its panic is
	// this test's to catch.
	m := newMark(failing{}, census.Timer, time.Hour, always)
	defer m.timer.Stop()
	var panicked any

	// Act.
	func() {
		defer func() { panicked = recover() }()
		m.count()
	}()

	// Assert.
	if panicked != errCensus {
		t.Fatalf("panicked %v, want the census's own error", panicked)
	}
}

func TestAKilledProcessLeavesItsCounts(t *testing.T) {
	for _, mode := range []string{childExits, childHangs} {
		t.Run(mode, func(t *testing.T) {
			// Arrange.
			path := filepath.Join(t.TempDir(), "census")
			cmd := exec.Command(os.Args[0])
			cmd.Env = append(os.Environ(), childMode+"="+mode, census.Env+"="+path)
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}

			// Act: the child says its callback ran, or has left already.
			line, _ := bufio.NewReader(out).ReadString('\n')
			if mode == childHangs {
				if line != "ran\n" {
					t.Errorf("the child said %q, want that its callback ran", line)
				}
				if err := cmd.Process.Kill(); err != nil {
					t.Errorf("kill the child: %v", err)
				}
			}
			waitErr := cmd.Wait()

			// Assert.
			if killed := waitErr != nil; killed != (mode == childHangs) {
				t.Fatalf("the child ended with %v", waitErr)
			}
			got, err := census.Read(path)
			// The site is the runtime's: this package's own functions are never
			// where a wait was armed (TestTheSiteIsWhoCalledTheClock).
			want := []census.Count{{Kind: census.AfterFunc, Site: "main.main", Fires: 1, Waited: time.Millisecond, Longest: time.Millisecond}}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("Read = %+v, %v; want %+v", got, err, want)
			}
		})
	}
}
