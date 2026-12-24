package publish

// A TOPIC IS RETIRED WHEN ITS OWNER HAS NOTHING MORE TO PUBLISH ON IT: the
// workspace it publishes for is another daemon's for good. It is retired WITH
// ITS LAST SUBSCRIBER, never under one, so an owner can drop what it holds for
// the topic knowing nobody is still reading it. The last subscriber's leaving
// and the retirement are one step under the topic's lock, so no subscription
// can fall between the two: one made before it holds the retirement off, and
// one made after it is refused by a closed channel.

// retirement is a publication's standing on the way out. It is guarded by the
// lock of the Topic or Events it belongs to.
type retirement struct {
	// then is what the owner asked to run once the publication has retired,
	// nil until it asks and again once it has been handed out.
	then func()
	// retired is set the moment the publication has retired.
	retired bool
}

// ask records the owner's wish to retire. Asking twice is a defect in the
// owner, which would run what the retirement releases twice.
func (r *retirement) ask(then func()) {
	if r.retired || r.then != nil {
		panic("publish: a publication is retired once")
	}
	r.then = then
}

// takeIfIdle retires the publication when its owner asked and SUBSCRIBERS is
// zero, and answers what to run once the lock is released, nil when it did not
// retire now.
func (r *retirement) takeIfIdle(subscribers int) func() {
	if r.then == nil || subscribers > 0 {
		return nil
	}
	then := r.then
	r.then, r.retired = nil, true
	return then
}

// run calls THEN when there is one. It is called with the publication's lock
// released, since what an owner releases takes the owner's own lock.
func run(then func()) {
	if then != nil {
		then()
	}
}

// refuse ends S's delivery before it began: its channel is closed with nothing
// on it.
func refuse[T any](s *Mailbox[T]) <-chan T {
	s.endAll()
	close(s.out)
	return s.out
}

// RetireWhenIdle retires the topic with its last subscriber, at once when it
// has none, and then calls THEN once, with no lock held. Until then the topic
// publishes and is subscribed to as before. Once retired it holds no value,
// keeps none it is handed, and closes the channel of whoever subscribes.
func (t *Topic[T]) RetireWhenIdle(then func()) {
	t.mu.Lock()
	t.retirement.ask(then)
	now := t.retireIfIdleLocked()
	t.mu.Unlock()
	run(now)
}

// retireIfIdleLocked retires the topic if it may retire now, forgetting its
// latest value, and answers what to run once t.mu is released.
func (t *Topic[T]) retireIfIdleLocked() func() {
	then := t.retirement.takeIfIdle(len(t.subs))
	if then != nil {
		t.latest, t.has = *new(T), false
	}
	return then
}

// Retired reports whether the topic has retired. It never un-retires.
func (t *Topic[T]) Retired() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.retirement.retired
}

// NewRetired answers a topic already retired: what an owner answers for a
// subject it has released, so a caller is refused as it would be on the topic
// that was dropped.
func NewRetired[T any]() *Topic[T] {
	t := &Topic[T]{}
	t.RetireWhenIdle(func() {})
	return t
}

// RetireWhenIdle is Topic.RetireWhenIdle for events: once retired, an event
// reaches nobody and whoever subscribes is handed a closed channel.
func (e *Events[T]) RetireWhenIdle(then func()) {
	e.mu.Lock()
	e.retirement.ask(then)
	now := e.retirement.takeIfIdle(len(e.subs))
	e.mu.Unlock()
	run(now)
}

// Retired reports whether the events have retired. They never un-retire.
func (e *Events[T]) Retired() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.retirement.retired
}
