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

func TestFakeOnNowRunsAtEveryReadingUntilStopped(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	reads := 0
	c.OnNow(func() { reads++; c.Advance(time.Second) })

	// Act.
	first, second := c.Now(), c.Now()
	c.OnNow(nil)
	c.Now()

	// Assert: the hook may use the clock, and each reading answers the instant
	// it was taken at.
	if reads != 2 || !first.Equal(epoch) || !second.Equal(epoch.Add(time.Second)) {
		t.Fatalf("read %d times, at %s and %s; want twice, at %s and a second on", reads, first, second, epoch)
	}
}

func TestFakeAdvanceNeverRunsBackwards(t *testing.T) {
	for name, back := range map[string]func(*Fake){
		"Advance":   func(c *Fake) { c.Advance(-time.Second) },
		"AdvanceTo": func(c *Fake) { c.AdvanceTo(epoch.Add(-time.Second)) },
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange.
			c := NewFake(t, epoch)
			defer func() {
				// Assert.
				if recover() == nil {
					t.Fatalf("%s ran the clock backwards", name)
				}
			}()

			// Act.
			back(c)
		})
	}
}

func TestFakeSetBackKeepsWhatEveryWaitHasLeft(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	ended := c.After(time.Minute)
	back := epoch.Add(-time.Hour)

	// Act.
	c.SetBack(back)
	c.Advance(time.Minute - time.Nanosecond)
	_, early := received(ended)
	c.Advance(time.Nanosecond)

	// Assert.
	at, fired := received(ended)
	if early || !fired || !at.Equal(back.Add(time.Minute)) {
		t.Fatalf("fired early %v, then %v at %s; want only at %s", early, fired, at, back.Add(time.Minute))
	}
}

func TestFakeSetBackRefusesAnInstantThatIsNotEarlier(t *testing.T) {
	for name, at := range map[string]time.Time{"the same": epoch, "a later one": epoch.Add(time.Second)} {
		t.Run(name, func(t *testing.T) {
			// Arrange.
			c := NewFake(t, epoch)
			defer func() {
				// Assert.
				if recover() == nil {
					t.Fatalf("SetBack took %s", at)
				}
			}()

			// Act.
			c.SetBack(at)
		})
	}
}

func TestFakeAdvanceToEndsWhatFallsDueByThen(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	due, later := c.After(time.Minute), c.After(time.Hour)

	// Act.
	c.AdvanceTo(epoch.Add(time.Minute))

	// Assert.
	_, ended := received(due)
	_, early := received(later)
	if !ended || early || !c.Now().Equal(epoch.Add(time.Minute)) {
		t.Fatalf("the minute's wait ended %v, the hour's %v, now %v; want only the minute's", ended, early, c.Now())
	}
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
			got, ok := c.awaitArmed(time.Second, 1, time.Millisecond)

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

func TestFakeAwaitArmedCountAwaitsWaitsStandingTogether(t *testing.T) {
	// Arrange: one of the length stands, one was stopped, and one is of another.
	c := NewFake(t, epoch)
	c.After(time.Second)
	c.NewTimer(time.Second).Stop()
	c.After(time.Minute)

	// Act: only a second standing wait ends this call.
	go c.After(time.Second)
	c.AwaitArmedCount(time.Second, 2)

	// Assert.
	if got, want := c.Armed(), []time.Duration{time.Second, time.Second, time.Minute}; !reflect.DeepEqual(got, want) {
		t.Fatalf("armed %v, want %v", got, want)
	}
}

func TestFakeAwaitArmedCountFailsItsTestNamingTheCount(t *testing.T) {
	// Arrange.
	tb := fatals{TB: t, said: make(chan string, 1)}
	c := NewFake(tb, epoch)
	c.armBound = time.Millisecond
	c.After(time.Second)

	// Act.
	c.AwaitArmedCount(time.Second, 2)

	// Assert.
	if got := <-tb.said; !strings.Contains(got, "fewer than 2 waits of 1s were armed within 1ms; armed: ") {
		t.Fatalf("said %q, want the count, the wait and what is armed", got)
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

func TestFakeNextAskedAnswersEveryWaitInOrder(t *testing.T) {
	// Arrange: waits that ended, were stopped, had no length and still stand.
	c := NewFake(t, epoch)
	c.After(time.Second)
	c.Advance(time.Second)
	c.NewTimer(2 * time.Second).Stop()
	c.After(0)
	c.AfterFunc(3*time.Second, func() {})
	want := []time.Duration{time.Second, 2 * time.Second, 0, 3 * time.Second}

	// Act.
	var got []time.Duration
	for range want {
		got = append(got, c.NextAsked())
	}

	// Assert.
	if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(c.Asked(), want) {
		t.Fatalf("NextAsked answered %v and Asked %v, want %v of both", got, c.Asked(), want)
	}
}

func TestFakeNextAskedBlocksUntilAWaitIsAskedFor(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	c.After(time.Second)
	c.NextAsked()

	// Act: only a wait asked for after the last answer ends this one.
	go c.After(time.Minute)
	got := c.NextAsked()

	// Assert.
	if got != time.Minute {
		t.Fatalf("NextAsked = %s, want the new wait's minute", got)
	}
}

func TestFakeNextAskedFailsNamingWhatIsArmed(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	c.After(time.Hour)
	c.NextAsked()

	// Act.
	_, waits, ok := c.nextAsked(time.Millisecond)

	// Assert.
	if ok || !strings.Contains(waits, "1h0m0s") {
		t.Fatalf("nextAsked = %v naming %q, want a failure naming the hour's wait", ok, waits)
	}
}

func TestFakeNextAskedFailsItsTest(t *testing.T) {
	// Arrange.
	tb := fatals{TB: t, said: make(chan string, 1)}
	c := NewFake(tb, epoch)
	c.armBound = time.Millisecond

	// Act.
	c.NextAsked()

	// Assert.
	if got := <-tb.said; !strings.Contains(got, "no further wait was asked for within 1ms; armed: nothing") {
		t.Fatalf("said %q, want that nothing was asked for and what is armed", got)
	}
}

func TestFakeAwaitAskedPassesOverEveryOtherLength(t *testing.T) {
	// Arrange: a wait of the length that an earlier call answered still stands.
	c := NewFake(t, epoch)
	c.After(time.Minute)
	c.AwaitAsked(time.Minute)

	// Act: only the second minute ends this call.
	go func() {
		c.After(time.Second)
		c.After(time.Minute)
		c.After(time.Hour)
	}()
	c.AwaitAsked(time.Minute)

	// Assert.
	if got := c.NextAsked(); got != time.Hour {
		t.Fatalf("the next wait is of %s, want the hour asked for after the second minute", got)
	}
}

func TestFakeAwaitAskedFailsItsTestNamingTheLength(t *testing.T) {
	// Arrange.
	tb := fatals{TB: t, said: make(chan string, 1)}
	c := NewFake(tb, epoch)
	c.armBound = time.Millisecond
	c.After(time.Hour)

	// Act.
	c.AwaitAsked(time.Second)

	// Assert.
	if got := <-tb.said; !strings.Contains(got, "no further wait of 1s was asked for within 1ms; armed: ") || !strings.Contains(got, "1h0m0s") {
		t.Fatalf("said %q, want the wait and what is armed", got)
	}
}

func TestFakeEndNextEndsEachWaitOfALoop(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	passes := make(chan time.Time)
	go func() {
		for _, d := range []time.Duration{time.Second, time.Minute} {
			passes <- <-c.After(d)
		}
	}()

	// Act.
	c.EndNext()
	first := <-passes
	c.EndNext()
	second := <-passes

	// Assert.
	if !first.Equal(epoch.Add(time.Second)) || !second.Equal(epoch.Add(time.Second+time.Minute)) {
		t.Fatalf("the passes ran at %v and %v, want a second on and a minute after it", first, second)
	}
}

func TestFakeRunStoppedRunsEachStoppedCallbackOnce(t *testing.T) {
	// Arrange: one callback that ended, one stopped twice, one stopped after it,
	// and one that stands.
	tb := fatals{TB: t, said: make(chan string, 1)}
	c := NewFake(tb, epoch)
	var ran []string
	arm := func(d time.Duration, name string) clock.Callback {
		return c.AfterFunc(d, func() { ran = append(ran, name) })
	}
	done := arm(time.Second, "ended")
	c.Advance(time.Second)
	first, second := arm(time.Hour, "first"), arm(time.Minute, "second")
	arm(time.Minute, "standing")
	ran = nil
	stops := []bool{done.Stop(), first.Stop(), first.Stop(), second.Stop()}

	// Act: the second call finds nothing left to run.
	c.RunStopped()
	c.RunStopped()

	// Assert.
	if got := <-tb.said; got != "clocktest: no callback was stopped" {
		t.Fatalf("said %q, want that nothing was stopped", got)
	}
	if want := []string{"first", "second"}; !reflect.DeepEqual(ran, want) || !reflect.DeepEqual(stops, []bool{false, true, false, true}) {
		t.Fatalf("ran %v after stops %v, want %v once each", ran, stops, want)
	}
}

func TestFakeRunStoppedLetsACallbackUseTheClock(t *testing.T) {
	// Arrange: a stopped callback that arms and stops another.
	c := NewFake(t, epoch)
	c.AfterFunc(time.Second, func() { c.AfterFunc(time.Minute, func() {}).Stop() }).Stop()

	// Act.
	c.RunStopped()

	// Assert.
	if got, want := c.Asked(), []time.Duration{time.Second, time.Minute}; !reflect.DeepEqual(got, want) {
		t.Fatalf("asked for %v, want %v", got, want)
	}
}

func TestNewElapsingWaitsForNothing(t *testing.T) {
	// Arrange.
	c := NewElapsing(t, epoch)

	// Act.
	at, ok := received(c.After(time.Hour))

	// Assert.
	if !ok || !at.Equal(epoch.Add(time.Hour)) || !c.Now().Equal(at) {
		t.Fatalf("the wait ended %v at %v with the clock at %v, want an hour on", ok, at, c.Now())
	}
}

func TestFakeElapseWhenNilHoldsEveryWaitAgain(t *testing.T) {
	// Arrange.
	c := NewElapsing(t, epoch)

	// Act.
	c.ElapseWhen(nil)
	_, ok := received(c.After(time.Second))

	// Assert.
	if ok || !c.Now().Equal(epoch) {
		t.Fatalf("the wait ended %v with the clock at %v, want it standing", ok, c.Now())
	}
}

func TestFakeElapseWhenEndsTheWaitsItIsToldTo(t *testing.T) {
	arms := []struct {
		name string
		arm  func(*Fake, time.Duration) <-chan time.Time
	}{
		{"After", func(c *Fake, d time.Duration) <-chan time.Time { return c.After(d) }},
		{"NewTimer", func(c *Fake, d time.Duration) <-chan time.Time { return c.NewTimer(d).C }},
		{"Reset", func(c *Fake, d time.Duration) <-chan time.Time {
			timer := c.NewTimer(time.Hour)
			timer.Reset(d)
			return timer.C
		}},
	}
	for _, a := range arms {
		t.Run(a.name, func(t *testing.T) {
			// Arrange.
			c := NewFake(t, epoch)
			c.ElapseWhen(WaitsOf(time.Second))

			// Act.
			first, second, held := a.arm(c, time.Second), a.arm(c, time.Second), a.arm(c, time.Minute)

			// Assert: each wait ended at its own instant, and the other holds.
			at1, ok1 := received(first)
			at2, ok2 := received(second)
			if !ok1 || !ok2 || !at1.Equal(epoch.Add(time.Second)) || !at2.Equal(epoch.Add(2*time.Second)) {
				t.Fatalf("the elapsing waits ended %v at %v and %v at %v, want a second and two on", ok1, at1, ok2, at2)
			}
			if _, ok := received(held); ok || !c.Now().Equal(epoch.Add(2*time.Second)) {
				t.Fatalf("the held wait ended %v with the clock at %v, want it standing", ok, c.Now())
			}
		})
	}
}

func TestTheWaitsThatElapse(t *testing.T) {
	tests := []struct {
		name string
		ends func(time.Duration) bool
		d    time.Duration
		want bool
	}{
		{"EveryWait ends a wait of any length", EveryWait, 7 * time.Hour, true},
		{"WaitsOf ends its first length", WaitsOf(time.Second, time.Minute), time.Second, true},
		{"WaitsOf ends its last length", WaitsOf(time.Second, time.Minute), time.Minute, true},
		{"WaitsOf holds a length between its own", WaitsOf(time.Second, time.Minute), 2 * time.Second, false},
		{"WaitsOf no length holds every wait", WaitsOf(), time.Second, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got := tt.ends(tt.d)

			// Assert.
			if got != tt.want {
				t.Fatalf("a wait of %s ends at once: %v, want %v", tt.d, got, tt.want)
			}
		})
	}
}

func TestFakeElapseWhenRunsWhatFallsDueOnTheWay(t *testing.T) {
	// Arrange: a callback due before the end of the elapsing wait, which uses
	// the clock itself.
	c := NewFake(t, epoch)
	var ran time.Time
	c.AfterFunc(time.Second, func() { ran = c.Now() })
	c.ElapseWhen(EveryWait)

	// Act.
	c.After(time.Minute)

	// Assert.
	if !ran.Equal(epoch.Add(time.Second)) || !c.Now().Equal(epoch.Add(time.Minute)) {
		t.Fatalf("the callback ran at %v and the clock stands at %v, want a second and a minute on", ran, c.Now())
	}
}

func TestFakeElapseWhenLeavesContextsTickersAndCallbacksStanding(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	c.ElapseWhen(EveryWait)

	// Act.
	ctx, cancel := c.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ticker := c.NewTicker(time.Second)
	c.AfterFunc(time.Second, func() { t.Error("the callback ran") })

	// Assert.
	if _, ticked := received(ticker.C); ticked || ended(ctx) || !c.Now().Equal(epoch) {
		t.Fatalf("ticked %v, ended %v, now %v; want all of it standing", ticked, ended(ctx), c.Now())
	}
}

func TestFakeExpireWhenEndsTheContextsItIsToldTo(t *testing.T) {
	cause := errors.New("the wait ran out")
	makes := []struct {
		name string
		make func(*Fake, time.Duration) (context.Context, context.CancelFunc)
		want error
	}{
		{"WithTimeout", func(c *Fake, d time.Duration) (context.Context, context.CancelFunc) {
			return c.WithTimeout(context.Background(), d)
		}, context.DeadlineExceeded},
		{"WithTimeoutCause", func(c *Fake, d time.Duration) (context.Context, context.CancelFunc) {
			return c.WithTimeoutCause(context.Background(), d, cause)
		}, cause},
		{"WithDeadline", func(c *Fake, d time.Duration) (context.Context, context.CancelFunc) {
			return c.WithDeadline(context.Background(), c.Now().Add(d))
		}, context.DeadlineExceeded},
		{"WithDeadlineCause", func(c *Fake, d time.Duration) (context.Context, context.CancelFunc) {
			return c.WithDeadlineCause(context.Background(), c.Now().Add(d), cause)
		}, cause},
	}
	for _, m := range makes {
		t.Run(m.name, func(t *testing.T) {
			// Arrange.
			c := NewFake(t, epoch)
			c.ExpireWhen(WaitsOf(time.Second))

			// Act.
			over, cancelOver := m.make(c, time.Second)
			defer cancelOver()
			held, cancelHeld := m.make(c, time.Minute)
			defer cancelHeld()

			// Assert.
			if !errors.Is(over.Err(), context.DeadlineExceeded) || !errors.Is(context.Cause(over), m.want) {
				t.Fatalf("the expiring context ended on %v because of %v, want its deadline and %v", over.Err(), context.Cause(over), m.want)
			}
			if ended(held) || !c.Now().Equal(epoch.Add(time.Second)) {
				t.Fatalf("the held context ended %v with the clock at %v, want it standing a second on", ended(held), c.Now())
			}
		})
	}
}

func TestFakeExpireWhenLeavesEveryOtherWaitStanding(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	c.ExpireWhen(EveryWait)

	// Act.
	_, waited := received(c.After(time.Second))
	_, ticked := received(c.NewTicker(time.Second).C)
	c.AfterFunc(time.Second, func() { t.Error("the callback ran") })

	// Assert.
	if waited || ticked || !c.Now().Equal(epoch) {
		t.Fatalf("waited %v, ticked %v, now %v; want all of it standing", waited, ticked, c.Now())
	}
}

func TestFakeExpireWhenNilHoldsEveryContextAgain(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	c.ExpireWhen(EveryWait)

	// Act.
	c.ExpireWhen(nil)
	ctx, cancel := c.WithTimeout(context.Background(), time.Second)
	defer cancel()

	// Assert.
	if ended(ctx) || !c.Now().Equal(epoch) {
		t.Fatalf("the context ended %v with the clock at %v, want it standing", ended(ctx), c.Now())
	}
}

func TestFakeExpireWhenKeepsTheEndOfAParentThatEndedFirst(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	c.ExpireWhen(EveryWait)
	parent, cancelParent := context.WithCancel(context.Background())
	cancelParent()

	// Act.
	ctx, cancel := c.WithTimeout(parent, time.Second)
	defer cancel()

	// Assert.
	if !errors.Is(ctx.Err(), context.Canceled) || !c.Now().Equal(epoch) {
		t.Fatalf("the context ended on %v with the clock at %v, want its parent's end and no time passed", ctx.Err(), c.Now())
	}
}

func TestFakeAwaitStoppedAwaitsACallbackStoppedOnAnotherGoroutine(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	timer := c.AfterFunc(time.Minute, func() {})
	go timer.Stop()

	// Act.
	c.AwaitStopped()

	// Assert.
	if armed := c.Armed(); len(armed) != 0 {
		t.Fatalf("armed = %v, want the stopped callback gone", armed)
	}
}

func TestFakeAwaitStoppedFailsItsTestWhenNothingIsStopped(t *testing.T) {
	// Arrange.
	tb := fatals{TB: t, said: make(chan string, 1)}
	c := NewFake(tb, epoch)
	c.armBound = 0
	c.AfterFunc(time.Minute, func() {})

	// Act.
	go c.AwaitStopped()

	// Assert.
	if said := <-tb.said; !strings.Contains(said, "no callback was stopped within") {
		t.Fatalf("said = %q, want the missing stop named", said)
	}
}

func TestFakeAdvanceCarriesACallbacksPanicToItsCaller(t *testing.T) {
	// Arrange.
	c := NewFake(t, epoch)
	c.AfterFunc(time.Second, func() { panic("boom") })
	var got any

	// Act.
	func() {
		defer func() { got = recover() }()
		c.Advance(time.Second)
	}()

	// Assert: the clock is still usable.
	if got != "boom" || !c.Now().Equal(epoch.Add(time.Second)) {
		t.Fatalf("recovered %v at %s, want the callback's panic at its instant", got, c.Now())
	}
}
