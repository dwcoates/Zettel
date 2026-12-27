package clocktest

import (
	"container/heap"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/logging/clock"
	"zettel/logging/clock/census"
)

// Fake is a whole clock.Source that a test drives. It stands still until the
// test calls Advance, so a wait ends only because the test said so, and a test
// of a 30-minute window takes no time.
//
// THE TEST SEES A WAIT BEFORE IT MOVES TIME PAST IT. The code under test often
// waits on a goroutine of its own, so a test that advanced at once could move
// the clock before the wait was there to end. AwaitArmed blocks until it is.
//
// Channels hold what clock.System's hold: a timer or ticker keeps at most one
// value, and none of an earlier wait is received after Stop or Reset. A wait
// of no length is over as it is armed, except a callback, which always runs in
// an Advance.
type Fake struct {
	t testing.TB

	mu sync.Mutex
	// changed is told whenever a wait is asked for.
	changed *sync.Cond
	now     time.Time
	// onNow runs at every reading of the clock (OnNow), nil for nothing.
	onNow func()
	waits waitHeap
	armed int
	// asked is the length of every wait asked for, in order, and read how many
	// of them NextAsked has answered.
	asked []time.Duration
	read  int
	// elapses says which channel waits end as they are asked for (ElapseWhen),
	// nil when none does.
	elapses func(time.Duration) bool
	// expires says which contexts end as they are made (ExpireWhen), nil when
	// none does.
	expires func(time.Duration) bool
	// stopped is every callback Stop took off the clock, in order (RunStopped).
	stopped []func()
	// armBound is the bound of every call that awaits a wait: armBound but in
	// their own tests.
	armBound time.Duration
}

var _ clock.Source = (*Fake)(nil)

// NewFake is a clock standing at now, whose AwaitArmed fails t.
func NewFake(t testing.TB, now time.Time) *Fake {
	f := &Fake{t: t, now: now, armBound: armBound}
	f.changed = sync.NewCond(&f.mu)
	return f
}

// NewElapsing is a clock standing at now on which no wait waits: code that polls
// runs its whole schedule in no time (ElapseWhen).
func NewElapsing(t testing.TB, now time.Time) *Fake {
	f := NewFake(t, now)
	f.ElapseWhen(EveryWait)
	return f
}

// wait is one armed wait: what happens at an instant.
type wait struct {
	kind census.Kind
	// site is the function that armed it, for AwaitArmed's failure.
	site string
	d    time.Duration
	at   time.Time
	// every is a ticker's period, zero for every other wait.
	every time.Duration
	// order breaks the tie of two waits due at one instant: first armed,
	// first fired.
	order int
	// c is the channel of a timer or a ticker, which is sent on under the
	// clock's lock, so a Stop never races a value in. Every other wait has
	// run instead, called without the lock, so a callback may use the clock.
	c   channel
	run func()
	// place is the wait's index in the heap, or -1 when it is not armed.
	place int
}

// waitHeap is the armed waits, the first due on top.
type waitHeap []*wait

func (h waitHeap) Len() int { return len(h) }
func (h waitHeap) Less(i, j int) bool {
	if !h[i].at.Equal(h[j].at) {
		return h[i].at.Before(h[j].at)
	}
	return h[i].order < h[j].order
}
func (h waitHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].place, h[j].place = i, j
}
func (h *waitHeap) Push(x any) {
	w := x.(*wait)
	w.place = len(*h)
	*h = append(*h, w)
}
func (h *waitHeap) Pop() any {
	old := *h
	w := old[len(old)-1]
	old[len(old)-1] = nil
	*h = old[:len(old)-1]
	w.place = -1
	return w
}

// arm starts w, to end d from now; the caller holds mu.
func (f *Fake) arm(w *wait, d time.Duration) {
	f.armed++
	w.site, w.d, w.at, w.order = census.Caller(), d, f.now.Add(d), f.armed
	heap.Push(&f.waits, w)
	f.ask(d)
}

// ask writes down that a wait of length d was asked for; the caller holds mu.
func (f *Fake) ask(d time.Duration) {
	f.asked = append(f.asked, d)
	f.changed.Broadcast()
}

// disarm takes w off the clock, reporting whether it was armed; the caller
// holds mu.
func (f *Fake) disarm(w *wait) bool {
	if w.place < 0 {
		return false
	}
	heap.Remove(&f.waits, w.place)
	return true
}

// Now is the instant the clock stands at.
func (f *Fake) Now() time.Time {
	f.mu.Lock()
	now, onNow := f.now, f.onNow
	f.mu.Unlock()
	if onNow != nil {
		onNow()
	}
	return now
}

// OnNow has read run at every later reading of the clock, on the reader's own
// goroutine, so a test tells that the code under test read the time and acts
// while it does; nil stops it.
func (f *Fake) OnNow(read func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onNow = read
}

// Advance moves the clock on by d, ending every wait that falls due on the
// way: one instant at a time, in the order they fall due, with Now standing at
// each one's own instant as it ends. A wait that a callback arms on the way
// ends in the same Advance when it falls due inside it.
//
// Callbacks (AfterFunc) run on the caller's goroutine, so they are done when
// Advance returns. A goroutine woken by a channel or a context is only made
// ready: a test that needs what it does next waits for that, with AwaitArmed
// when it is the goroutine's next wait.
//
// A ticker of a period shorter than d falls due more than once, and a receiver
// that takes none of it meanwhile finds one tick, as it would find a real one.
func (f *Fake) Advance(d time.Duration) {
	if d < 0 {
		panic(fmt.Sprintf("clocktest: a clock never runs backwards, asked to advance %s", d))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moveTo(f.now.Add(d))
}

// run runs w's callback with mu let go, and takes mu again however the callback
// ends: one that panics leaves the panic, never a mutex unlocked twice.
func (f *Fake) run(w *wait) {
	f.mu.Unlock()
	defer f.mu.Lock()
	w.run()
}

// AdvanceTo is Advance to the instant at, which is not before Now.
func (f *Fake) AdvanceTo(at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if at.Before(f.now) {
		panic(fmt.Sprintf("clocktest: a clock never runs backwards, asked to advance from %s to %s", f.now, at))
	}
	f.moveTo(at)
}

// SetBack sets the clock back to the instant at, which is before Now, as a
// machine's wall clock is set back. Every wait standing keeps the time it has
// left, as a real timer counts it on the monotonic clock.
func (f *Fake) SetBack(at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !at.Before(f.now) {
		panic(fmt.Sprintf("clocktest: a clock is set back only to an earlier instant, asked to set %s back to %s", f.now, at))
	}
	back := f.now.Sub(at)
	for _, w := range f.waits {
		w.at = w.at.Add(-back)
	}
	f.now = at
}

// moveTo ends every wait due by the instant target and leaves the clock there,
// or where it stands when that is later. The caller holds mu, which is let go
// around each callback.
func (f *Fake) moveTo(target time.Time) {
	for len(f.waits) > 0 && !f.waits[0].at.After(target) {
		w := heap.Pop(&f.waits).(*wait)
		if w.at.After(f.now) {
			f.now = w.at
		}
		if w.every > 0 {
			w.at = w.at.Add(w.every)
			heap.Push(&f.waits, w)
		}
		if w.c != nil {
			w.c.send(f.now)
			continue
		}
		f.run(w)
	}
	if target.After(f.now) {
		f.now = target
	}
}

// ElapseWhen makes the clock move itself from now on: a wait of After or of a
// Timer whose length ENDS answers true for is over as it is asked for, with the
// clock moved on to its end, as Advance would. Every other wait still waits for
// the test. A loop that polls then runs its whole schedule in no time, each pass
// at its own instant.
//
// ENDS is asked under the clock's lock, so it uses no method of the clock. A
// callback that falls due on the way runs on the goroutine that asked for the
// wait. A context, a ticker and a callback are never ended by ENDS: ExpireWhen
// ends a context. A nil ENDS holds every wait asked for from then on, as a new
// Fake does.
func (f *Fake) ElapseWhen(ends func(d time.Duration) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.elapses = ends
}

// ExpireWhen is ElapseWhen for contexts: one whose time ENDS answers true for
// has ended as it is made, with the clock moved on to its deadline. It is for
// code that makes the context and waits on it in one call, which leaves the test
// no moment to advance the clock in. A nil ENDS holds every context made from
// then on.
func (f *Fake) ExpireWhen(ends func(d time.Duration) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.expires = ends
}

// EveryWait is the ElapseWhen of a clock on which no wait ever waits.
func EveryWait(time.Duration) bool { return true }

// WaitsOf is the ElapseWhen of a clock on which only the waits of the lengths ds
// are over at once.
func WaitsOf(ds ...time.Duration) func(time.Duration) bool {
	return func(d time.Duration) bool { return slices.Contains(ds, d) }
}

// armBound is how long AwaitArmed waits for the code under test to reach its
// wait. Reaching it is a part of a test, and 999 of 1,000 of the daemon's unit
// tests end whole within 0.62 s in the merge gates (zettel_test_seconds, the
// three days to 2026-12-23); this is three times that.
const armBound = 2 * time.Second

// AwaitArmed blocks until a wait of length d is armed and not stopped, and
// answers at once when one already is. It is an event, never a poll. A wait
// that is not armed within armBound fails the test, naming every wait that is.
// It is called on the test's own goroutine, as every call that may fail a test
// is.
func (f *Fake) AwaitArmed(d time.Duration) {
	f.t.Helper()
	f.AwaitArmedCount(d, 1)
}

// AwaitArmedCount is AwaitArmed for n waits of length d that stand at once.
func (f *Fake) AwaitArmedCount(d time.Duration, n int) {
	f.t.Helper()
	if waits, ok := f.awaitArmed(d, n, f.armBound); !ok {
		what := fmt.Sprintf("no wait of %s was", d)
		if n != 1 {
			what = fmt.Sprintf("fewer than %d waits of %s were", n, d)
		}
		f.t.Fatalf("clocktest: %s armed within %s; armed: %s", what, f.armBound, waits)
	}
}

// awaitArmed is AwaitArmedCount with its bound, answering what is armed when the
// bound passed first.
func (f *Fake) awaitArmed(d time.Duration, n int, bound time.Duration) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	standing := func() bool {
		armed := 0
		for _, w := range f.waits {
			if w.d == d {
				armed++
			}
		}
		return armed >= n
	}
	if !f.await(bound, standing) {
		return f.describe(), false
	}
	return "", true
}

// NextAsked blocks until a wait is asked for that no earlier NextAsked has
// answered, and answers its length. Waits are answered one by one in the order
// they were asked for, whatever became of them since, so a test of a loop knows
// which of its passes it is looking at where AwaitArmed would answer for the one
// before. It counts a wait of every kind, and a channel wait of no length too.
// None within armBound fails the test, as AwaitArmed does.
func (f *Fake) NextAsked() time.Duration {
	f.t.Helper()
	d, waits, ok := f.nextAsked(f.armBound)
	if !ok {
		f.t.Fatalf("clocktest: no further wait was asked for within %s; armed: %s", f.armBound, waits)
	}
	return d
}

// nextAsked is NextAsked with its bound, answering what is armed when the bound
// passed first.
func (f *Fake) nextAsked(bound time.Duration) (time.Duration, string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.await(bound, func() bool { return len(f.asked) > f.read }) {
		return 0, f.describe(), false
	}
	f.read++
	return f.asked[f.read-1], "", true
}

// AwaitAsked is NextAsked for a wait of length d, passing over every other
// length on the way. A wait the code under test walked away from stays armed
// when it is an After, and AwaitArmed answers for that one; this answers for the
// next. None within armBound fails the test, naming d.
func (f *Fake) AwaitAsked(d time.Duration) {
	f.t.Helper()
	if waits, ok := f.awaitAsked(d, f.armBound); !ok {
		f.t.Fatalf("clocktest: no further wait of %s was asked for within %s; armed: %s", d, f.armBound, waits)
	}
}

// awaitAsked is AwaitAsked with its bound, answering what is armed when the
// bound passed first.
func (f *Fake) awaitAsked(d, bound time.Duration) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.await(bound, func() bool {
		for f.read < len(f.asked) {
			f.read++
			if f.asked[f.read-1] == d {
				return true
			}
		}
		return false
	}) {
		return f.describe(), false
	}
	return "", true
}

// EndNext moves the clock on by what NextAsked answers, which ends that wait: a
// loop's next pass, whatever its length.
func (f *Fake) EndNext() {
	f.t.Helper()
	f.Advance(f.NextAsked())
}

// RunStopped runs each callback a Stop took off the clock, once, in the order
// they were stopped and on the caller's goroutine: a real timer's callback may
// have begun to run as Stop was called, and gets its turn only later. Code whose
// callback checks that it still counts is tested with it. That Stop answered
// true, where one that lost the race answers false. It fails the test when no
// callback was stopped since the last call, as the test would prove nothing.
func (f *Fake) RunStopped() {
	f.t.Helper()
	f.mu.Lock()
	stopped := f.stopped
	f.stopped = nil
	f.mu.Unlock()
	if len(stopped) == 0 {
		f.t.Fatalf("clocktest: no callback was stopped")
	}
	for _, run := range stopped {
		run()
	}
}

// AwaitStopped blocks until a callback stands stopped that no RunStopped has
// run: the code under test, on a goroutine of its own, has let its wait go. It
// fails the test when none is within its bound.
func (f *Fake) AwaitStopped() {
	f.t.Helper()
	if waits, ok := f.awaitStopped(f.armBound); !ok {
		f.t.Fatalf("clocktest: no callback was stopped within %s; armed: %s", f.armBound, waits)
	}
}

// awaitStopped is AwaitStopped with its bound, answering what is armed when the
// bound passed first.
func (f *Fake) awaitStopped(bound time.Duration) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.await(bound, func() bool { return len(f.stopped) > 0 }) {
		return f.describe(), false
	}
	return "", true
}

// Asked is the length of every wait asked for so far, in order, whether it is
// still armed, ended or stopped.
func (f *Fake) Asked() []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

// await blocks until holds answers true, asking again at each wait the code
// under test asks for, and answers false when bound passed first. The caller
// holds mu.
func (f *Fake) await(bound time.Duration, holds func() bool) bool {
	late := false
	// The bound is real time: it is the one thing here the test does not
	// drive, since it is what ends a test whose code never arms the wait.
	timer := time.AfterFunc(bound, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		late = true
		f.changed.Broadcast()
	})
	defer timer.Stop()
	for !holds() {
		if late {
			return false
		}
		f.changed.Wait()
	}
	return true
}

// Armed is the length of every armed wait, in the order they fall due.
func (f *Fake) Armed() []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []time.Duration
	for _, w := range f.inOrder() {
		out = append(out, w.d)
	}
	return out
}

// inOrder is the armed waits in the order they fall due; the caller holds mu.
func (f *Fake) inOrder() []*wait {
	return slices.SortedFunc(slices.Values(f.waits), func(a, b *wait) int {
		if c := a.at.Compare(b.at); c != 0 {
			return c
		}
		return a.order - b.order
	})
}

// describe names every armed wait; the caller holds mu.
func (f *Fake) describe() string {
	if len(f.waits) == 0 {
		return "nothing"
	}
	var out []string
	for _, w := range f.inOrder() {
		out = append(out, fmt.Sprintf("%s of %s, due in %s, by %s", w.kind, w.d, w.at.Sub(f.now), w.site))
	}
	return strings.Join(out, "; ")
}

// channel is the one-value channel a timer or a ticker sends on.
type channel chan time.Time

// send leaves at for the receiver, unless a value already waits there.
func (c channel) send(at time.Time) {
	select {
	case c <- at:
	default:
	}
}

// drain takes back a value nobody received, reporting whether there was one.
func (c channel) drain() bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// After is a channel that receives once the clock has moved d.
func (f *Fake) After(d time.Duration) <-chan time.Time {
	return f.newTimer(census.After, d).C
}

// NewTimer is a timer that fires once the clock has moved d.
func (f *Fake) NewTimer(d time.Duration) clock.Timer { return f.newTimer(census.Timer, d) }

func (f *Fake) newTimer(kind census.Kind, d time.Duration) clock.Timer {
	c := make(channel, 1)
	t := &fakeTimer{f: f, c: c, w: &wait{kind: kind, c: c, place: -1}}
	f.mu.Lock()
	defer f.mu.Unlock()
	t.start(d)
	return clock.TimerOf(c, t)
}

// fakeTimer is one timer of a Fake.
type fakeTimer struct {
	f *Fake
	c channel
	w *wait
}

// start arms the timer, or fires it when d has already passed or the clock moves
// itself past it (ElapseWhen); the caller holds the clock's lock.
func (t *fakeTimer) start(d time.Duration) {
	if d <= 0 {
		t.f.ask(d)
		t.c.send(t.f.now)
		return
	}
	t.f.arm(t.w, d)
	if t.f.elapses != nil && t.f.elapses(d) {
		t.f.moveTo(t.w.at)
	}
}

// end stops the timer, reporting whether it was still going: armed, or fired
// with nobody having received it. The caller holds the clock's lock.
func (t *fakeTimer) end() bool {
	armed := t.f.disarm(t.w)
	return t.c.drain() || armed
}

func (t *fakeTimer) Stop() bool {
	t.f.mu.Lock()
	defer t.f.mu.Unlock()
	return t.end()
}

func (t *fakeTimer) Reset(d time.Duration) bool {
	t.f.mu.Lock()
	defer t.f.mu.Unlock()
	active := t.end()
	t.start(d)
	return active
}

// NewTicker is a ticker that ticks each time the clock moves d.
func (f *Fake) NewTicker(d time.Duration) clock.Ticker {
	c := make(channel, 1)
	t := &fakeTicker{f: f, c: c, w: &wait{kind: census.Ticker, c: c, place: -1}}
	t.Reset(d)
	return clock.TickerOf(c, t)
}

// fakeTicker is one ticker of a Fake.
type fakeTicker struct {
	f *Fake
	c channel
	w *wait
}

func (t *fakeTicker) Stop() {
	t.f.mu.Lock()
	defer t.f.mu.Unlock()
	t.f.disarm(t.w)
	t.c.drain()
}

func (t *fakeTicker) Reset(d time.Duration) {
	if d <= 0 {
		// As time.NewTicker and Ticker.Reset do.
		panic(fmt.Sprintf("clocktest: a ticker's period is positive, got %s", d))
	}
	t.f.mu.Lock()
	defer t.f.mu.Unlock()
	t.f.disarm(t.w)
	t.c.drain()
	t.w.every = d
	t.f.arm(t.w, d)
}

// AfterFunc runs fn, on the goroutine that calls Advance, once the clock has
// moved d. One already due runs in the next Advance, of any length, so fn
// never runs under a lock its scheduler holds.
func (f *Fake) AfterFunc(d time.Duration, fn func()) clock.Callback {
	w := &wait{kind: census.AfterFunc, run: fn, place: -1}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.arm(w, max(d, 0))
	return callback{f: f, w: w}
}

// callback is one scheduled function of a Fake.
type callback struct {
	f *Fake
	w *wait
}

func (c callback) Stop() bool {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	if !c.f.disarm(c.w) {
		return false
	}
	c.f.stopped = append(c.f.stopped, c.w.run)
	c.f.changed.Broadcast()
	return true
}

// WithTimeout is a context that ends once the clock has moved d.
func (f *Fake) WithTimeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return f.bounded(parent, census.Timeout, func(time.Time) time.Duration { return d }, nil)
}

// WithTimeoutCause is WithTimeout with the cause of the timeout.
func (f *Fake) WithTimeoutCause(parent context.Context, d time.Duration, cause error) (context.Context, context.CancelFunc) {
	return f.bounded(parent, census.Timeout, func(time.Time) time.Duration { return d }, cause)
}

// WithDeadline is a context that ends once the clock stands at at.
func (f *Fake) WithDeadline(parent context.Context, at time.Time) (context.Context, context.CancelFunc) {
	return f.bounded(parent, census.Deadline, at.Sub, nil)
}

// WithDeadlineCause is WithDeadline with the cause of the passed deadline.
func (f *Fake) WithDeadlineCause(parent context.Context, at time.Time, cause error) (context.Context, context.CancelFunc) {
	return f.bounded(parent, census.Deadline, at.Sub, cause)
}

// bounded is a context that ends once the clock has moved what LEFT answers for
// the instant the context is made at.
func (f *Fake) bounded(parent context.Context, kind census.Kind, left func(now time.Time) time.Duration, cause error) (context.Context, context.CancelFunc) {
	if cause == nil {
		cause = context.DeadlineExceeded
	}
	inner, end := context.WithCancelCause(parent)
	c := &fakeContext{f: f, parent: parent, inner: inner, end: end, done: make(chan struct{}), after: map[int]func(){}}
	// Its deadline and its cancel each look at the parent first, since a parent
	// that ended before them is why this context ended, though nobody has told
	// it yet.
	expire := func() {
		if !c.followParent() {
			c.finish(context.DeadlineExceeded, cause)
		}
	}
	cancel := func() {
		if !c.followParent() {
			c.finish(context.Canceled, nil)
		}
	}
	c.w = &wait{kind: kind, run: expire, place: -1}
	if c.followParent() {
		return c, cancel
	}
	f.mu.Lock()
	d := left(f.now)
	if d > 0 {
		f.arm(c.w, d)
	}
	atOnce := f.expires != nil && f.expires(d)
	f.mu.Unlock()
	if d <= 0 {
		expire()
		return c, cancel
	}
	c.follow(context.AfterFunc(parent, func() { c.followParent() }))
	if atOnce {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.moveTo(c.w.at)
	}
	return c, cancel
}

// fakeContext is a context whose deadline is on a Fake.
//
// The standard library offers no way to end one of its contexts with
// DeadlineExceeded but a real timer, so this is a context of its own. inner is
// a real one, ended together with it, and answers Value: that is where
// context.Cause finds the cause. done is its own, which keeps the library from
// hanging this context's children straight onto inner, where they would end
// Canceled; it hangs them on AfterFunc instead, and they take their error from
// Err.
//
// A PARENT'S END IS SEEN AT ONCE by whoever asks this context (Err and Done
// look at the parent first). What hangs from it, its children and the
// functions registered on it, is told a moment later, on a goroutine of the
// library's; until then, or until somebody asks, its wait still reads as armed.
type fakeContext struct {
	f      *Fake
	parent context.Context
	inner  context.Context
	end    context.CancelCauseFunc
	w      *wait
	done   chan struct{}

	mu  sync.Mutex
	err error
	// unfollow stops watching the parent.
	unfollow func() bool
	after    map[int]func()
	next     int
}

var _ context.Context = (*fakeContext)(nil)

// Deadline answers the PARENT'S deadline, and never the fake's own. What reads
// a deadline turns it into real time: a dialer sets it on the socket, an http
// transport on a timer, connect sends what is left of it as a header the
// server waits by. An instant of a clock that stands still would end them at
// once, or never. Without it they wait for the context itself to end, which is
// the test's to say.
func (c *fakeContext) Deadline() (time.Time, bool) { return c.parent.Deadline() }

func (c *fakeContext) Done() <-chan struct{} {
	c.followParent()
	return c.done
}

func (c *fakeContext) Err() error {
	c.followParent()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *fakeContext) Value(key any) any { return c.inner.Value(key) }

func (c *fakeContext) String() string { return fmt.Sprintf("%v.clocktest(%s)", c.parent, c.w.kind) }

// AfterFunc runs fn once the context has ended, and the function it answers
// takes fn back. The library asks for it by this name (context.AfterFunc's
// documentation) to end a context's children.
func (c *fakeContext) AfterFunc(fn func()) (stop func() bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		go fn()
		return func() bool { return false }
	}
	id := c.next
	c.next++
	c.after[id] = fn
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, waiting := c.after[id]
		delete(c.after, id)
		return waiting
	}
}

// followParent ends the context when its parent has ended, reporting whether
// the parent has.
func (c *fakeContext) followParent() bool {
	err := c.parent.Err()
	if err == nil {
		return false
	}
	c.finish(err, context.Cause(c.parent))
	return true
}

// follow keeps what stops watching the parent, or calls it when the context
// ended meanwhile.
func (c *fakeContext) follow(unfollow func() bool) {
	c.mu.Lock()
	c.unfollow = unfollow
	ended := c.err != nil
	c.mu.Unlock()
	if ended {
		unfollow()
	}
}

// finish ends the context once, with err as its error and cause as its cause.
func (c *fakeContext) finish(err, cause error) {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return
	}
	c.err = err
	// inner first: whoever sees done closed may ask for the cause.
	c.end(cause)
	close(c.done)
	unfollow, after := c.unfollow, c.after
	c.after = nil
	c.mu.Unlock()
	if unfollow != nil {
		unfollow()
	}
	c.f.mu.Lock()
	c.f.disarm(c.w)
	c.f.mu.Unlock()
	for _, fn := range after {
		fn()
	}
}
