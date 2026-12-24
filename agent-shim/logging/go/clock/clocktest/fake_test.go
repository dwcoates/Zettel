package clocktest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"zettel/logging/clock"
)

// received answers whether c holds a value, and takes it.
func received(c <-chan time.Time) (time.Time, bool) {
	select {
	case at := <-c:
		return at, true
	default:
		return time.Time{}, false
	}
}

func TestFakeStandsStillUntilAdvanced(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)

	// Act.
	before := c.Now()
	c.Advance(time.Hour)

	// Assert.
	if !before.Equal(epoch) || !c.Now().Equal(epoch.Add(time.Hour)) {
		t.Fatalf("Now = %v then %v, want the start and an hour on", before, c.Now())
	}
}

func TestFakeAdvanceNeverRunsBackwards(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	defer func() {
		// Assert.
		if recover() == nil {
			t.Fatal("Advance took a negative length")
		}
	}()

	// Act.
	c.Advance(-time.Second)
}

func TestFakeChannelWaitsFireOnceDue(t *testing.T) {
	arms := []struct {
		name string
		arm  func(clock.Source) <-chan time.Time
	}{
		{"After", func(c clock.Source) <-chan time.Time { return c.After(time.Minute) }},
		{"NewTimer", func(c clock.Source) <-chan time.Time { return c.NewTimer(time.Minute).C }},
		{"NewTicker", func(c clock.Source) <-chan time.Time { return c.NewTicker(time.Minute).C }},
	}
	tests := []struct {
		name    string
		advance time.Duration
		want    bool
	}{
		{"short of due", time.Minute - 1, false},
		{"at due", time.Minute, true},
		{"past due", time.Minute + time.Second, true},
	}
	for _, a := range arms {
		for _, tt := range tests {
			t.Run(a.name+" "+tt.name, func(t *testing.T) {
				// Arrange.
				c := NewFake(t, epoch)
				due := a.arm(c)

				// Act.
				c.Advance(tt.advance)

				// Assert: the value is the instant the wait fell due.
				if at, got := received(due); got != tt.want || (got && !at.Equal(epoch.Add(time.Minute))) {
					t.Fatalf("received %v at %v, want %v at the due instant", got, at, tt.want)
				}
			})
		}
	}
}

func TestFakeChannelWaitOfNoLengthIsOverAtOnce(t *testing.T) {
	for _, d := range []time.Duration{0, -time.Second} {
		t.Run(d.String(), func(t *testing.T) {
			// Arrange.
			c := NewFake(t, epoch)

			// Act.
			_, after := received(c.After(d))
			_, timer := received(c.NewTimer(d).C)

			// Assert.
			if !after || !timer || len(c.Armed()) != 0 {
				t.Fatalf("After %v, NewTimer %v, armed %v; want both over", after, timer, c.Armed())
			}
		})
	}
}

func TestFakeAdvanceEndsWaitsInTheOrderTheyFallDue(t *testing.T) {
	// Arrange: armed out of order, with a tie, and with one armed on the way.
	c := NewFake(t, epoch)
	var order []string
	ran := func(name string) func() {
		return func() { order = append(order, fmt.Sprintf("%s@%s", name, c.Now().Sub(epoch))) }
	}
	c.AfterFunc(3*time.Second, ran("third"))
	c.AfterFunc(time.Second, func() {
		ran("first")()
		c.AfterFunc(time.Second, ran("armed on the way"))
		c.AfterFunc(time.Hour, ran("armed past the end"))
	})
	c.AfterFunc(2*time.Second, ran("tie, armed first"))
	c.AfterFunc(3*time.Second, ran("third's tie"))

	// Act.
	c.Advance(10 * time.Second)

	// Assert.
	want := []string{"first@1s", "tie, armed first@2s", "armed on the way@2s", "third@3s", "third's tie@3s"}
	if !reflect.DeepEqual(order, want) || !c.Now().Equal(epoch.Add(10*time.Second)) {
		t.Fatalf("ran %q and stands %s on, want %q and 10s", order, c.Now().Sub(epoch), want)
	}
}

func TestFakeCallbackAlreadyDueRunsInTheNextAdvance(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	ran := false
	c.AfterFunc(-time.Second, func() { ran = true })
	early := ran

	// Act.
	c.Advance(0)

	// Assert.
	if early || !ran || !c.Now().Equal(epoch) {
		t.Fatalf("ran as armed %v, after Advance(0) %v, clock at %v; want only the second, with no time gone", early, ran, c.Now())
	}
}

func TestFakeStop(t *testing.T) {
	arms := []struct {
		name string
		arm  func(clock.Source, *int) (stop func() bool)
	}{
		{"a timer", func(c clock.Source, _ *int) func() bool { return c.NewTimer(time.Minute).Stop }},
		{"a callback", func(c clock.Source, ran *int) func() bool {
			return c.AfterFunc(time.Minute, func() { *ran++ }).Stop
		}},
	}
	for _, a := range arms {
		t.Run(a.name+" that is going", func(t *testing.T) {
			// Arrange.
			c := NewFake(t, epoch)
			ran := 0
			stop := a.arm(c, &ran)

			// Act.
			first, second := stop(), stop()
			c.Advance(time.Hour)

			// Assert.
			if !first || second || ran != 0 || len(c.Armed()) != 0 {
				t.Fatalf("Stop = %v then %v, ran %d, armed %v; want true, false, never, nothing", first, second, ran, c.Armed())
			}
		})
	}
	t.Run("a callback that ran", func(t *testing.T) {
		// Arrange.
		c := NewFake(t, epoch)
		callback := c.AfterFunc(time.Minute, func() {})
		c.Advance(time.Minute)

		// Act and Assert.
		if callback.Stop() {
			t.Fatal("Stop said a callback that ran was still going")
		}
	})
}

// A real timer's Stop and Reset leave no value of the earlier wait behind, and
// answer that it was still going when nobody had received it.
func TestFakeStopAndResetTakeBackAValueNobodyReceived(t *testing.T) {
	tests := []struct {
		name     string
		received bool
		end      func(clock.Timer) bool
		want     bool
	}{
		{"Stop, not received", false, clock.Timer.Stop, true},
		{"Stop, received", true, clock.Timer.Stop, false},
		{"Reset, not received", false, func(tm clock.Timer) bool { return tm.Reset(time.Hour) }, true},
		{"Reset, received", true, func(tm clock.Timer) bool { return tm.Reset(time.Hour) }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			c := NewFake(t, epoch)
			timer := c.NewTimer(time.Minute)
			c.Advance(time.Minute)
			if tt.received {
				<-timer.C
			}

			// Act.
			active := tt.end(timer)

			// Assert.
			if _, stale := received(timer.C); stale || active != tt.want {
				t.Fatalf("a stale value %v, active %v; want none and %v", stale, active, tt.want)
			}
		})
	}
}

func TestFakeResetStartsTheWaitAgainFromNow(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	timer := c.NewTimer(time.Minute)
	c.Advance(30 * time.Second)

	// Act.
	timer.Reset(time.Minute)
	c.Advance(time.Minute - 1)
	_, early := received(timer.C)
	c.Advance(1)
	at, fired := received(timer.C)

	// Assert.
	if early || !fired || !at.Equal(epoch.Add(90*time.Second)) {
		t.Fatalf("early %v, fired %v at %v; want one fire 90s on", early, fired, at)
	}
}

func TestFakeTicker(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	ticker := c.NewTicker(time.Second)
	var ticks []time.Duration
	take := func() {
		if at, ok := received(ticker.C); ok {
			ticks = append(ticks, at.Sub(epoch))
		}
	}

	// Act: a tick each second; three seconds nobody received leave one tick;
	// a new period starts from the reset; a stop ends it.
	c.Advance(time.Second)
	take()
	c.Advance(time.Second)
	take()
	c.Advance(3 * time.Second)
	take()
	take()
	c.Advance(time.Second)
	ticker.Reset(10 * time.Second)
	c.Advance(9 * time.Second)
	take()
	c.Advance(time.Second)
	take()
	ticker.Stop()
	c.Advance(time.Hour)
	take()

	// Assert.
	want := []time.Duration{time.Second, 2 * time.Second, 3 * time.Second, 16 * time.Second}
	if !reflect.DeepEqual(ticks, want) || len(c.Armed()) != 0 {
		t.Fatalf("ticks at %v with %v armed, want %v and nothing", ticks, c.Armed(), want)
	}
}

func TestFakeTickerRefusesAPeriodThatIsNotPositive(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	defer func() {
		// Assert.
		if recover() == nil {
			t.Fatal("NewTicker took a period of zero")
		}
	}()

	// Act.
	c.NewTicker(0)
}

func TestFakeAwaitArmed(t *testing.T) {
	t.Run("a wait already armed is answered at once", func(t *testing.T) {
		c := NewFake(t, epoch)
		c.NewTimer(time.Minute)
		c.AwaitArmed(time.Minute)
	})
	t.Run("a wait another goroutine arms is awaited", func(t *testing.T) {
		// Arrange.
		c := NewFake(t, epoch)
		done := make(chan struct{})
		go func() {
			defer close(done)
			<-c.After(time.Minute)
			ctx, cancel := c.WithTimeout(context.Background(), time.Hour)
			defer cancel()
			<-ctx.Done()
		}()

		// Act.
		c.AwaitArmed(time.Minute)
		c.Advance(time.Minute)
		c.AwaitArmed(time.Hour)
		c.Advance(time.Hour)

		// Assert.
		<-done
	})
}

func TestFakeAwaitArmedNamesWhatIsArmedWhenItsBoundPasses(t *testing.T) {
	tests := []struct {
		name string
		arm  func(clock.Source)
		want []string
	}{
		{"nothing", func(clock.Source) {}, []string{"nothing"}},
		{"a stopped wait is not armed", func(c clock.Source) { c.NewTimer(time.Second).Stop() }, []string{"nothing"}},
		{"every other wait, by when it is due", func(c clock.Source) {
			c.NewTicker(time.Hour)
			c.NewTimer(time.Minute)
		}, []string{"timer of 1m0s, due in 1m0s, by ", "; ticker of 1h0m0s, due in 1h0m0s, by "}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			c := NewFake(t, epoch)
			tt.arm(c)

			// Act.
			got, ok := c.awaitArmed(time.Second, time.Millisecond)

			// Assert.
			if ok {
				t.Fatal("awaitArmed found a wait nobody armed")
			}
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Fatalf("named %q, want %q in it", got, want)
				}
			}
		})
	}
}

// fatals is a testing.TB that keeps what Fatalf was told and goes no further.
type fatals struct {
	testing.TB
	said chan string
}

func (f fatals) Helper() {}
func (f fatals) Fatalf(format string, args ...any) {
	f.said <- fmt.Sprintf(format, args...)
}

func TestFakeAwaitArmedFailsItsTest(t *testing.T) {
	// Arrange.
	tb := fatals{TB: t, said: make(chan string, 1)}
	c := NewFake(tb, epoch)
	c.armBound = time.Millisecond

	// Act.
	c.AwaitArmed(time.Second)

	// Assert.
	if got := <-tb.said; !strings.Contains(got, "no wait of 1s was armed within 1ms; armed: nothing") {
		t.Fatalf("said %q, want the wait and what is armed", got)
	}
}

func TestFakeArmedListsWaitsByWhenTheyAreDue(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	c.NewTimer(time.Hour)
	c.AfterFunc(time.Second, func() {})
	c.Advance(time.Millisecond)
	_, cancel := c.WithTimeout(context.Background(), time.Minute)
	stopped := c.NewTimer(time.Millisecond)

	// Act.
	stopped.Stop()
	before := c.Armed()
	cancel()
	after := c.Armed()

	// Assert.
	if want := []time.Duration{time.Second, time.Minute, time.Hour}; !reflect.DeepEqual(before, want) {
		t.Fatalf("Armed = %v, want %v", before, want)
	}
	if want := []time.Duration{time.Second, time.Hour}; !reflect.DeepEqual(after, want) {
		t.Fatalf("Armed after the cancel = %v, want %v", after, want)
	}
}

// contexts are the four ways to make a context that ends a minute on.
var contexts = []struct {
	name  string
	with  func(clock.Source, context.Context) (context.Context, context.CancelFunc)
	cause error
}{
	{"WithTimeout", func(c clock.Source, p context.Context) (context.Context, context.CancelFunc) {
		return c.WithTimeout(p, time.Minute)
	}, context.DeadlineExceeded},
	{"WithTimeoutCause", func(c clock.Source, p context.Context) (context.Context, context.CancelFunc) {
		return c.WithTimeoutCause(p, time.Minute, errBecause)
	}, errBecause},
	{"WithDeadline", func(c clock.Source, p context.Context) (context.Context, context.CancelFunc) {
		return c.WithDeadline(p, c.Now().Add(time.Minute))
	}, context.DeadlineExceeded},
	{"WithDeadlineCause", func(c clock.Source, p context.Context) (context.Context, context.CancelFunc) {
		return c.WithDeadlineCause(p, c.Now().Add(time.Minute), errBecause)
	}, errBecause},
}

var errBecause = errors.New("because")

// ended answers whether ctx is over, without waiting for it.
func ended(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return true
	default:
		return false
	}
}

func TestFakeContextEndsAtItsDeadline(t *testing.T) {
	for _, tt := range contexts {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			c := NewFake(t, epoch)
			ctx, cancel := tt.with(c, context.Background())
			defer cancel()
			child, cancelChild := context.WithCancel(ctx)
			defer cancelChild()
			called := make(chan error, 1)
			context.AfterFunc(ctx, func() { called <- ctx.Err() })

			// Act.
			c.Advance(time.Minute - 1)
			early := ended(ctx) || ctx.Err() != nil || ended(child)
			c.Advance(1)

			// Assert: its children end with it, inside the same Advance.
			if early || !ended(ctx) || ctx.Err() != context.DeadlineExceeded || context.Cause(ctx) != tt.cause {
				t.Fatalf("early %v, ended %v, Err %v, cause %v; want DeadlineExceeded because of %v", early, ended(ctx), ctx.Err(), context.Cause(ctx), tt.cause)
			}
			if !ended(child) || child.Err() != context.DeadlineExceeded || context.Cause(child) != tt.cause {
				t.Fatalf("the child ended %v, Err %v, cause %v; want its parent's", ended(child), child.Err(), context.Cause(child))
			}
			if err := <-called; err != context.DeadlineExceeded {
				t.Fatalf("context.AfterFunc's function saw %v, want DeadlineExceeded", err)
			}
		})
	}
}

func TestFakeContextCancelled(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	ctx, cancel := c.WithTimeoutCause(context.Background(), time.Minute, errBecause)
	child, cancelChild := context.WithTimeout(ctx, time.Hour)
	defer cancelChild()

	// Act: the cancel wins over the deadline that passes after it.
	cancel()
	c.Advance(time.Hour)
	cancel()

	// Assert.
	for name, ctx := range map[string]context.Context{"the context": ctx, "its child": child} {
		if !ended(ctx) || ctx.Err() != context.Canceled || context.Cause(ctx) != context.Canceled {
			t.Fatalf("%s ended %v, Err %v, cause %v; want Canceled", name, ended(ctx), ctx.Err(), context.Cause(ctx))
		}
	}
	if len(c.Armed()) != 0 {
		t.Fatalf("%v still armed", c.Armed())
	}
}

// THE FIRST END STANDS, as in a context of the standard library's: a context
// whose parent ended says so, though its own deadline or its cancel came before
// anyone had told it.
func TestFakeContextKeepsItsParentsEndOverALaterOneOfItsOwn(t *testing.T) {
	for _, tt := range []struct {
		name    string
		endWith func(parentClock *Fake, cancelParent context.CancelFunc)
		thenOwn func(c *Fake, cancel context.CancelFunc)
		want    error
	}{
		{"a cancelled parent, then the deadline",
			func(_ *Fake, cancelParent context.CancelFunc) { cancelParent() },
			func(c *Fake, _ context.CancelFunc) { c.Advance(time.Minute) }, context.Canceled},
		{"a parent out of time, then the cancel",
			func(parentClock *Fake, _ context.CancelFunc) { parentClock.Advance(time.Second) },
			func(_ *Fake, cancel context.CancelFunc) { cancel() }, context.DeadlineExceeded},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: each on a clock of its own, so each can end alone.
			parentClock, c := NewFake(t, epoch), NewFake(t, epoch)
			parent, cancelParent := parentClock.WithTimeout(context.Background(), time.Second)
			defer cancelParent()
			ctx, cancel := c.WithTimeout(parent, time.Minute)
			defer cancel()

			// Act.
			tt.endWith(parentClock, cancelParent)
			tt.thenOwn(c, cancel)

			// Assert.
			if ctx.Err() != tt.want || context.Cause(ctx) != tt.want {
				t.Fatalf("Err %v, cause %v; want both %v", ctx.Err(), context.Cause(ctx), tt.want)
			}
		})
	}
}

func TestFakeContextEndsWithItsParent(t *testing.T) {
	parents := []struct {
		name  string
		make  func() (context.Context, func())
		err   error
		cause error
	}{
		{"cancelled", func() (context.Context, func()) {
			ctx, cancel := context.WithCancelCause(context.Background())
			return ctx, func() { cancel(errBecause) }
		}, context.Canceled, errBecause},
		{"out of time", func() (context.Context, func()) {
			c := NewFake(t, epoch)
			ctx, cancel := c.WithTimeout(context.Background(), time.Second)
			t.Cleanup(cancel)
			return ctx, func() { c.Advance(time.Second) }
		}, context.DeadlineExceeded, context.DeadlineExceeded},
	}
	for _, tt := range parents {
		t.Run(tt.name+" while it runs", func(t *testing.T) {
			// Arrange.
			c := NewFake(t, epoch)
			parent, end := tt.make()
			ctx, cancel := c.WithTimeout(parent, time.Minute)
			defer cancel()
			child, cancelChild := context.WithCancel(ctx)
			defer cancelChild()

			// Act.
			end()

			// Assert: whoever asks sees it at once; the child is told.
			if !ended(ctx) || ctx.Err() != tt.err || context.Cause(ctx) != tt.cause || len(c.Armed()) != 0 {
				t.Fatalf("ended %v, Err %v, cause %v, armed %v; want %v because of %v", ended(ctx), ctx.Err(), context.Cause(ctx), c.Armed(), tt.err, tt.cause)
			}
			<-child.Done()
			if child.Err() != tt.err || context.Cause(child) != tt.cause {
				t.Fatalf("the child: Err %v, cause %v; want %v because of %v", child.Err(), context.Cause(child), tt.err, tt.cause)
			}
		})
		t.Run(tt.name+" before it was made", func(t *testing.T) {
			// Arrange.
			c := NewFake(t, epoch)
			parent, end := tt.make()
			end()

			// Act.
			ctx, cancel := c.WithTimeout(parent, time.Minute)
			defer cancel()

			// Assert.
			if !ended(ctx) || ctx.Err() != tt.err || context.Cause(ctx) != tt.cause || len(c.Armed()) != 0 {
				t.Fatalf("ended %v, Err %v, cause %v, armed %v; want it over with its parent", ended(ctx), ctx.Err(), context.Cause(ctx), c.Armed())
			}
		})
	}
}

// A goroutine blocked on Done before the parent ends is woken by it, with
// nobody else asking.
func TestFakeContextWakesItsWaiterWhenItsParentEnds(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	parent, cancelParent := context.WithCancel(context.Background())
	ctx, cancel := c.WithTimeout(parent, time.Minute)
	defer cancel()
	done := ctx.Done()

	// Act.
	cancelParent()

	// Assert.
	<-done
}

func TestFakeContextWithNoTimeLeftIsOverAtOnce(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)

	// Act.
	ctx, cancel := c.WithDeadline(context.Background(), epoch)
	defer cancel()

	// Assert.
	if !ended(ctx) || ctx.Err() != context.DeadlineExceeded || len(c.Armed()) != 0 {
		t.Fatalf("ended %v, Err %v, armed %v; want it out of time", ended(ctx), ctx.Err(), c.Armed())
	}
}

func TestFakeContextTellsNoDeadlineOfItsOwn(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	real := time.Now().Add(time.Hour)
	bounded, cancelBounded := context.WithDeadline(context.Background(), real)
	defer cancelBounded()

	// Act.
	unbound, cancelUnbound := c.WithTimeout(context.Background(), time.Minute)
	defer cancelUnbound()
	bound, cancelBound := c.WithTimeout(bounded, time.Minute)
	defer cancelBound()

	// Assert: a deadline is read to be turned into real time, so only a real
	// one is told: the parent's.
	if at, ok := unbound.Deadline(); ok {
		t.Fatalf("Deadline = %v, want none", at)
	}
	if at, ok := bound.Deadline(); !ok || !at.Equal(real) {
		t.Fatalf("Deadline = %v, %v; want the parent's", at, ok)
	}
}

func TestFakeContextCarriesItsParentsValues(t *testing.T) {
	// Arrange.
	type key struct{}
	c := NewFake(t, epoch)

	// Act.
	ctx, cancel := c.WithTimeout(context.WithValue(context.Background(), key{}, "mine"), time.Minute)
	defer cancel()

	// Assert.
	if got := ctx.Value(key{}); got != "mine" {
		t.Fatalf("Value = %v, want the parent's", got)
	}
}

func TestFakeContextFunctionTakenBackNeverRuns(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	ctx, cancel := c.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { t.Error("a function taken back ran") })
	last := make(chan struct{})

	// Act.
	first, second := stop(), stop()
	context.AfterFunc(ctx, func() { close(last) })
	c.Advance(time.Minute)

	// Assert.
	<-last
	if !first || second {
		t.Fatalf("stop = %v then %v, want true then false", first, second)
	}
}
