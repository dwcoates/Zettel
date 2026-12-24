package headless

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/logging/clock"
	"zettel/logging/clock/clocktest"
)

const standbyIdle = 10 * time.Second

// waitingProcess is a prepared process that only waits: it ends when it is
// discarded, or when the test calls die.
type waitingProcess struct {
	configDir string
	discarded int
	ended     chan struct{}
	once      sync.Once
}

func (p *waitingProcess) Ask(context.Context, string) (Response, error) {
	panic("no standby test asks its process")
}
func (p *waitingProcess) Discard()               { p.discarded++; p.die() }
func (p *waitingProcess) Ended() <-chan struct{} { return p.ended }
func (p *waitingProcess) die()                   { p.once.Do(func() { close(p.ended) }) }

// standbyFixture is a standby over processes that only wait and a clock the
// test moves.
type standbyFixture struct {
	*Standby[string]
	clock   *clocktest.Fake
	log     *dlog.TestLogger
	refuse  error
	started []*waitingProcess
	asked   int
}

func newStandbyFixture(t *testing.T, wrap func(clock.Scheduler) clock.Scheduler) *standbyFixture {
	f := &standbyFixture{clock: clocktest.NewFake(t, time.Unix(0, 0)), log: dlog.NewTestLogger()}
	var sched clock.Scheduler = f.clock
	if wrap != nil {
		sched = wrap(sched)
	}
	f.Standby = NewStandby[string](StandbyConfig{
		Op: "test.standby", Idle: standbyIdle, IdleReason: "idle", Clock: sched, Log: f.log,
		Prepare: func(configDir string) (Prepared, error) {
			f.asked++
			if f.refuse != nil {
				return nil, f.refuse
			}
			p := &waitingProcess{configDir: configDir, ended: make(chan struct{})}
			f.started = append(f.started, p)
			return p, nil
		},
	})
	return f
}

// discarded is how many of the processes started were ended unasked.
func (f *standbyFixture) discarded() int {
	n := 0
	for _, p := range f.started {
		n += p.discarded
	}
	return n
}

// TestStandbyKeepsAtMostOneProcess walks one slot through what starts, keeps,
// hands over and stops the process in it.
func TestStandbyKeepsAtMostOneProcess(t *testing.T) {
	type step struct {
		do func(*standbyFixture)
		// started and stopped are the totals once it is done.
		started, stopped int
	}
	start := func(owner, configDir string) func(*standbyFixture) {
		return func(f *standbyFixture) { f.Start(owner, configDir, nil) }
	}
	drop := func(owner string) func(*standbyFixture) {
		return func(f *standbyFixture) { f.Drop(owner, "dropped") }
	}
	pass := func(d time.Duration) func(*standbyFixture) {
		return func(f *standbyFixture) { f.clock.Advance(d) }
	}
	take := func(want bool) func(*standbyFixture) {
		return func(f *standbyFixture) {
			if got := f.Take(); (got != nil) != want {
				t.Errorf("Take = %v, want a process: %v", got, want)
			}
		}
	}
	takeFor := func(owner, configDir string, want bool) func(*standbyFixture) {
		return func(f *standbyFixture) {
			if got := f.TakeFor(owner, configDir); (got != nil) != want {
				t.Errorf("TakeFor(%s, %s) = %v, want a process: %v", owner, configDir, got, want)
			}
		}
	}
	closing := func(f *standbyFixture) { f.Close() }
	tests := []struct {
		name  string
		steps []step
	}{
		{name: "a second start of one owner keeps it", steps: []step{{start("a", "r"), 1, 0}, {start("a", "r"), 1, 0}}},
		{name: "another owner of the same root takes it over", steps: []step{
			{start("a", "r"), 1, 0}, {start("b", "r"), 1, 0}, {drop("a"), 1, 0}, {takeFor("a", "r", false), 1, 0}, {takeFor("b", "r", true), 1, 0}}},
		{name: "one billing another root is not handed over", steps: []step{
			{start("a", "r"), 1, 0}, {takeFor("a", "q", false), 1, 0}, {takeFor("a", "r", true), 1, 0}}},
		{name: "an owner of another root gets its own", steps: []step{
			{start("a", "r"), 1, 0}, {start("b", "q"), 2, 1}, {takeFor("b", "q", true), 2, 1}}},
		{name: "its owner's drop stops it", steps: []step{{start("a", "r"), 1, 0}, {drop("a"), 1, 1}, {take(false), 1, 1}}},
		{name: "a drop with none waiting does nothing", steps: []step{{drop("a"), 0, 0}}},
		{name: "it is stopped at the bound", steps: []step{
			{start("a", "r"), 1, 0}, {pass(standbyIdle - time.Millisecond), 1, 0}, {pass(time.Millisecond), 1, 1}}},
		{name: "a start begins the bound again", steps: []step{
			{start("a", "r"), 1, 0}, {pass(standbyIdle - time.Second), 1, 0}, {start("a", "r"), 1, 0},
			{pass(standbyIdle - time.Second), 1, 0}, {pass(time.Second), 1, 1}}},
		{name: "a start after the bound starts another", steps: []step{
			{start("a", "r"), 1, 0}, {pass(standbyIdle), 1, 1}, {start("a", "r"), 2, 1}}},
		{name: "a taken one is out of the bound's reach", steps: []step{
			{start("a", "r"), 1, 0}, {take(true), 1, 0}, {pass(standbyIdle), 1, 0}, {take(false), 1, 0}}},
		{name: "closing stops it and starts no other", steps: []step{{start("a", "r"), 1, 0}, {closing, 1, 1}, {start("b", "r"), 1, 1}}},
		{name: "closing with none waiting does nothing", steps: []step{{closing, 0, 0}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newStandbyFixture(t, nil)
			for i, s := range tt.steps {
				// Act
				s.do(f)

				// Assert
				if len(f.started) != s.started || f.discarded() != s.stopped {
					t.Fatalf("after step %d: %d started and %d stopped, want %d and %d", i+1, len(f.started), f.discarded(), s.started, s.stopped)
				}
			}
		})
	}
}

// TestStandbyStartsItsProcessOnTheRootNamed pins whose account is billed.
func TestStandbyStartsItsProcessOnTheRootNamed(t *testing.T) {
	// Arrange
	f := newStandbyFixture(t, nil)

	// Act
	f.Start("a", "/work-root", nil)

	// Assert
	if len(f.started) != 1 || f.started[0].configDir != "/work-root" {
		t.Fatalf("started %+v, want one process on /work-root", f.started)
	}
}

// TestAStandbyBoundThatFiresLateLeavesTheNextProcess pins the bound's callback
// that was already running when its process was taken.
func TestAStandbyBoundThatFiresLateLeavesTheNextProcess(t *testing.T) {
	// Arrange
	f := newStandbyFixture(t, nil)
	f.Start("a", "r", nil)
	first := f.held
	f.Take()
	f.clock.Advance(standbyIdle)
	f.Start("a", "r", nil)

	// Act
	f.idled(first)

	// Assert
	if f.discarded() != 0 {
		t.Fatal("the first process's clock stopped the second")
	}
}

// TestAStandbyProcessThatDiesWaitingIsNotReplacedForItsOwner pins that a CLI
// that cannot stay up fails once an owner, not once a start, and that the next
// owner tries again.
func TestAStandbyProcessThatDiesWaitingIsNotReplacedForItsOwner(t *testing.T) {
	// Arrange
	f := newStandbyFixture(t, nil)
	f.Start("a", "r", nil)
	w := f.held

	// Act: what the process's end calls, called here so its order is known.
	f.ended(w)
	left := f.Take()
	f.Start("a", "r", nil)
	within := len(f.started)
	f.Start("b", "r", nil)

	// Assert
	if left != nil || within != 1 || len(f.started) != 2 {
		t.Fatalf("Take = %v, then %d and %d started; want none waiting, 1 and 2", left, within, len(f.started))
	}
}

// stopSignal is a scheduler whose timers say when they are stopped.
type stopSignal struct {
	clock.Scheduler
	stopped chan struct{}
}

func (s stopSignal) AfterFunc(d time.Duration, f func()) clock.Callback {
	return signaledTimer{Callback: s.Scheduler.AfterFunc(d, f), stopped: s.stopped}
}

type signaledTimer struct {
	clock.Callback
	stopped chan struct{}
}

func (t signaledTimer) Stop() bool {
	close(t.stopped)
	return t.Callback.Stop()
}

// TestAStandbyProcessThatDiesWaitingLeavesTheSlot pins that the end is watched
// for.
func TestAStandbyProcessThatDiesWaitingLeavesTheSlot(t *testing.T) {
	// Arrange: the slot's emptying stops its idle clock, which the test awaits.
	stopped := make(chan struct{})
	f := newStandbyFixture(t, func(s clock.Scheduler) clock.Scheduler { return stopSignal{Scheduler: s, stopped: stopped} })
	f.Start("a", "r", nil)

	// Act
	f.started[0].die()

	// Assert
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the ended process still holds the slot after 5s")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held != nil || f.failed == nil || *f.failed != "a" {
		t.Fatalf("held = %v and failed = %v, want nothing and a", f.held, f.failed)
	}
}

// TestAStandbyRecordsWhatBecameOfItsProcess pins each record, its level and
// that it carries the owner's fields beside its own.
func TestAStandbyRecordsWhatBecameOfItsProcess(t *testing.T) {
	const started = "started a vendor process ahead of its question"
	const stopped = "stopped the vendor process no question reached"
	tests := []struct {
		name   string
		refuse error
		then   func(*standbyFixture)
		// level, message and the one field of the last record.
		level, message, field, value string
		records                      int
	}{
		{name: "started", then: func(*standbyFixture) {}, level: "info", message: started, field: "prompt", value: "p", records: 1},
		{name: "dropped", then: func(f *standbyFixture) { f.Drop("a", "why") }, level: "info", message: stopped, field: "reason", value: "why", records: 2},
		{name: "idle", then: func(f *standbyFixture) { f.clock.Advance(standbyIdle) }, level: "info", message: stopped, field: "reason", value: "idle", records: 2},
		{name: "closed", then: func(f *standbyFixture) { f.Close() }, level: "info", message: stopped, field: "reason", value: "the daemon is exiting", records: 2},
		{name: "forbidden", refuse: &Error{Cause: CauseGuardRefused, Detail: "no"}, then: func(f *standbyFixture) { f.Start("a", "r", nil) },
			level: "debug", message: "vendor calls are forbidden here, so no process is kept ready", field: "cause", value: "guard_refused: no", records: 1},
		{name: "cannot start", refuse: errors.New("too many open files"), then: func(f *standbyFixture) { f.Start("a", "r", nil) },
			level: "error", message: "could not start a vendor process ahead of its question; the question starts its own", field: "cause", value: "too many open files", records: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newStandbyFixture(t, nil)
			f.refuse = tt.refuse

			// Act
			f.Start("a", "r", dlog.Context{"prompt": "p"})
			tt.then(f)

			// Assert
			records := f.log.Records()
			if len(records) != tt.records || f.asked != 1 {
				t.Fatalf("%d records after %d prepares, want %d after 1: %+v", len(records), f.asked, tt.records, records)
			}
			last := records[len(records)-1]
			if last.Level != tt.level || last.Message != tt.message || last.Context[tt.field] != tt.value || last.Context["prompt"] != "p" {
				t.Fatalf("the last record is %+v, want %s %q with %s = %q and the owner's prompt", last, tt.level, tt.message, tt.field, tt.value)
			}
		})
	}
}

// TestAStandbyRefusesAConfigThatLeavesSomethingOut pins each field as required.
func TestAStandbyRefusesAConfigThatLeavesSomethingOut(t *testing.T) {
	whole := StandbyConfig{Op: "op", Prepare: func(string) (Prepared, error) { return nil, nil }, Idle: time.Second,
		IdleReason: "idle", Clock: clocktest.NewFake(t, time.Unix(0, 0)), Log: dlog.NewTestLogger()}
	tests := []struct {
		name string
		drop func(*StandbyConfig)
	}{
		{"op", func(c *StandbyConfig) { c.Op = "" }},
		{"prepare", func(c *StandbyConfig) { c.Prepare = nil }},
		{"idle", func(c *StandbyConfig) { c.Idle = 0 }},
		{"idle reason", func(c *StandbyConfig) { c.IdleReason = "" }},
		{"clock", func(c *StandbyConfig) { c.Clock = nil }},
		{"log", func(c *StandbyConfig) { c.Log = nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			cfg := whole
			tt.drop(&cfg)
			defer func() {
				// Assert
				if recover() == nil {
					t.Fatal("NewStandby took a config with a field left out")
				}
			}()

			// Act
			NewStandby[string](cfg)
		})
	}
}
