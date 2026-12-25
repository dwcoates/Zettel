package classifier

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/clock"
	"zettel/daemon/internal/clock/clocktest"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/headless"
	"zettel/daemon/internal/ids"
)

// scriptedProcess is a waiting process that answers as scripted. It ends when
// it is asked or discarded, or when the test calls die.
type scriptedProcess struct {
	answer string
	err    error

	asked []string
	// until is the deadline each question carried.
	until     []time.Time
	discarded int
	ended     chan struct{}
	once      sync.Once
}

func (p *scriptedProcess) Ask(ctx context.Context, prompt string) (headless.Response, error) {
	p.asked = append(p.asked, prompt)
	until, _ := ctx.Deadline()
	p.until = append(p.until, until)
	p.die()
	return headless.Response{Text: p.answer}, p.err
}

func (p *scriptedProcess) Discard() {
	p.discarded++
	p.die()
}

func (p *scriptedProcess) Ended() <-chan struct{} { return p.ended }

func (p *scriptedProcess) die() { p.once.Do(func() { close(p.ended) }) }

// scriptedPreparer is a headless.Preparer that keeps what it was asked. A run
// answers answer and err; Prepare hands over next, or a process of its own, or
// refuses with refuse.
type scriptedPreparer struct {
	answer string
	err    error
	next   *scriptedProcess
	refuse error

	ran []headless.Request
	// until is the deadline each run carried.
	until    []time.Time
	prepared []headless.Request
	started  []*scriptedProcess
}

func (r *scriptedPreparer) Bin() string { return "fake-claude" }

func (r *scriptedPreparer) Run(ctx context.Context, req headless.Request) (headless.Response, error) {
	r.ran = append(r.ran, req)
	until, _ := ctx.Deadline()
	r.until = append(r.until, until)
	return headless.Response{Text: r.answer}, r.err
}

func (r *scriptedPreparer) Prepare(req headless.Request) (headless.Prepared, error) {
	r.prepared = append(r.prepared, req)
	if r.refuse != nil {
		return nil, r.refuse
	}
	p := r.next
	if p == nil {
		p = &scriptedProcess{}
	}
	r.next = nil
	p.ended = make(chan struct{})
	r.started = append(r.started, p)
	return p, nil
}

// readyJudge builds a judge over a scripted runner and a clock the test moves.
func readyJudge(t *testing.T) (*vendorJudge, *scriptedPreparer, *clocktest.Manual, *dlog.TestLogger) {
	t.Helper()
	runner, sched, log := &scriptedPreparer{}, clocktest.NewManual(time.Unix(0, 0)), dlog.NewTestLogger()
	return newVendorJudge(permissiveGuard(t), runner, "unused", log, sched), runner, sched, log
}

// TestTypingKeepsOneProcessReady walks one slot through what starts, keeps and
// stops the process in it.
func TestTypingKeepsOneProcessReady(t *testing.T) {
	type step struct {
		do func(*vendorJudge, *clocktest.Manual)
		// started and stopped are the totals once it is done.
		started, stopped int
	}
	edit := func(ws ids.WorkspaceID, turn ids.TurnID) func(*vendorJudge, *clocktest.Manual) {
		return func(j *vendorJudge, _ *clocktest.Manual) { j.Prepare(ws, turn) }
	}
	closes := func(turn ids.TurnID) func(*vendorJudge, *clocktest.Manual) {
		return func(j *vendorJudge, _ *clocktest.Manual) { j.Unprepare(turn) }
	}
	pass := func(d time.Duration) func(*vendorJudge, *clocktest.Manual) {
		return func(_ *vendorJudge, c *clocktest.Manual) { c.Advance(d) }
	}
	closing := func(j *vendorJudge, _ *clocktest.Manual) { j.Close() }
	tests := []struct {
		name  string
		steps []step
	}{
		{name: "the first edit starts it and the next keep it", steps: []step{{edit("a", "t1"), 1, 0}, {edit("a", "t1"), 1, 0}}},
		{name: "an edit elsewhere takes the one slot over", steps: []step{
			{edit("a", "t1"), 1, 0}, {edit("b", "t2"), 1, 0}, {closes("t1"), 1, 0}, {closes("t2"), 1, 1}}},
		{name: "it is stopped once nobody typed for the bound", steps: []step{
			{edit("a", "t1"), 1, 0}, {pass(readyIdleBound - time.Millisecond), 1, 0}, {pass(time.Millisecond), 1, 1}}},
		{name: "an edit starts the bound over", steps: []step{
			{edit("a", "t1"), 1, 0}, {pass(readyIdleBound - time.Second), 1, 0}, {edit("a", "t1"), 1, 0},
			{pass(readyIdleBound - time.Second), 1, 0}, {pass(time.Second), 1, 1}}},
		{name: "typing again after the bound starts another", steps: []step{
			{edit("a", "t1"), 1, 0}, {pass(readyIdleBound), 1, 1}, {edit("a", "t1"), 2, 1}}},
		{name: "another turn's close leaves it", steps: []step{{edit("a", "t1"), 1, 0}, {closes("t9"), 1, 0}}},
		{name: "a close with none waiting does nothing", steps: []step{{closes("t1"), 0, 0}}},
		{name: "closing stops it and starts no other", steps: []step{{edit("a", "t1"), 1, 0}, {closing, 1, 1}, {edit("a", "t2"), 1, 1}}},
		{name: "closing with none waiting does nothing", steps: []step{{closing, 0, 0}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			j, runner, sched, _ := readyJudge(t)
			for i, s := range tt.steps {
				// Act
				s.do(j, sched)

				// Assert
				stopped := 0
				for _, p := range runner.started {
					stopped += p.discarded
				}
				if len(runner.started) != s.started || stopped != s.stopped {
					t.Fatalf("after step %d: %d started and %d stopped, want %d and %d", i+1, len(runner.started), stopped, s.started, s.stopped)
				}
			}
		})
	}
}

// TestTheIdleClockOfATakenProcessStopsNothing pins that a process asked its
// question is out of the bound's reach, and so is the next one's own.
func TestTheIdleClockOfATakenProcessStopsNothing(t *testing.T) {
	// Arrange
	j, runner, sched, _ := readyJudge(t)
	j.Prepare("a", "t1")

	// Act
	taken := j.ready.take()
	sched.Advance(readyIdleBound)

	// Assert
	if taken == nil || runner.started[0].discarded != 0 {
		t.Fatalf("take = %v with %d discards, want the process, left alone", taken, runner.started[0].discarded)
	}
}

// TestAnIdleClockThatFiresLateLeavesTheNextProcess pins the bound's callback
// that was already running when its process was taken.
func TestAnIdleClockThatFiresLateLeavesTheNextProcess(t *testing.T) {
	// Arrange
	j, runner, sched, _ := readyJudge(t)
	j.Prepare("a", "t1")
	first := j.ready.held
	j.ready.take()
	sched.Advance(readyIdleBound)
	j.Prepare("a", "t1")

	// Act
	j.ready.idled(first)

	// Assert
	if runner.started[1].discarded != 0 {
		t.Fatal("the first process's clock stopped the second")
	}
}

// TestAProcessThatDiesWaitingIsNotReplacedWithinItsTurn pins that a CLI that
// cannot stay up fails once a turn, not once an edit, and that the next turn
// tries again.
func TestAProcessThatDiesWaitingIsNotReplacedWithinItsTurn(t *testing.T) {
	// Arrange
	j, runner, _, _ := readyJudge(t)
	j.Prepare("a", "t1")
	w := j.ready.held

	// Act: what the process's end calls, called here so its order is known.
	j.ready.ended(w)
	left := j.ready.take()
	j.Prepare("a", "t1")
	within := len(runner.started)
	j.Prepare("a", "t2")

	// Assert
	if left != nil || within != 1 || len(runner.started) != 2 {
		t.Fatalf("take = %v, then %d and %d started; want none waiting, 1 and 2", left, within, len(runner.started))
	}
}

// stopSignal is a scheduler whose timers say when they are stopped.
type stopSignal struct {
	clock.Scheduler
	stopped chan struct{}
}

func (s stopSignal) AfterFunc(d time.Duration, f func()) clock.Timer {
	return signaledTimer{Timer: s.Scheduler.AfterFunc(d, f), stopped: s.stopped}
}

type signaledTimer struct {
	clock.Timer
	stopped chan struct{}
}

func (t signaledTimer) Stop() bool {
	close(t.stopped)
	return t.Timer.Stop()
}

// TestAProcessThatDiesWaitingLeavesTheSlot pins that the end is watched for.
func TestAProcessThatDiesWaitingLeavesTheSlot(t *testing.T) {
	// Arrange: the slot's emptying stops its idle clock, which the test awaits.
	runner, stopped := &scriptedPreparer{}, make(chan struct{})
	sched := stopSignal{Scheduler: clocktest.NewManual(time.Unix(0, 0)), stopped: stopped}
	j := newVendorJudge(permissiveGuard(t), runner, "unused", dlog.NewTestLogger(), sched)
	j.Prepare("a", "t1")

	// Act
	runner.started[0].die()

	// Assert
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the ended process still holds the slot after 5s")
	}
	j.ready.mu.Lock()
	defer j.ready.mu.Unlock()
	if j.ready.held != nil || j.ready.failed != "t1" {
		t.Fatalf("held = %v and failed = %q, want nothing and t1", j.ready.held, j.ready.failed)
	}
}

// TestAProcessThatCannotBePreparedIsRecordedOnceATurn pins the level each
// refusal earns, and that a refusal starts nothing else for that turn.
func TestAProcessThatCannotBePreparedIsRecordedOnceATurn(t *testing.T) {
	const refused = "vendor calls are forbidden here, so no classifier process is kept ready"
	const failed = "could not start a classifier process ahead of the next prompt; that prompt starts its own"
	tests := []struct {
		name      string
		forbidden bool
		refuse    error
		wantAsked int
		level     string
		message   string
	}{
		{name: "the guard forbids the site", forbidden: true, level: "debug", message: refused},
		{name: "the runner refuses", refuse: errors.New("too many open files"), wantAsked: 1, level: "error", message: failed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			guard := permissiveGuard(t)
			if tt.forbidden {
				guard = forbiddingGuard(t)
			}
			runner, log := &scriptedPreparer{refuse: tt.refuse}, dlog.NewTestLogger()
			j := newVendorJudge(guard, runner, "unused", log, clocktest.NewManual(time.Unix(0, 0)))

			// Act
			j.Prepare("a", "t1")
			j.Prepare("a", "t1")

			// Assert
			records := log.Records()
			if len(runner.prepared) != tt.wantAsked || len(records) != 1 || records[0].Level != tt.level || records[0].Message != tt.message {
				t.Fatalf("the runner was asked %d times with records %+v; want %d and one %s record", len(runner.prepared), records, tt.wantAsked, tt.level)
			}
			if j.ready.take() != nil {
				t.Fatal("a process waits after the refusal")
			}
		})
	}
}

// TestTheReadyProcessIsRecorded pins the records that say why a process was
// started and stopped.
func TestTheReadyProcessIsRecorded(t *testing.T) {
	tests := []struct {
		name string
		stop func(*vendorJudge, *clocktest.Manual)
		want string
	}{
		{name: "idle", stop: func(_ *vendorJudge, c *clocktest.Manual) { c.Advance(readyIdleBound) }, want: "nobody typed for 10s"},
		{name: "the turn closed", stop: func(j *vendorJudge, _ *clocktest.Manual) { j.Unprepare("t1") }, want: "the running turn closed"},
		{name: "the daemon exits", stop: func(j *vendorJudge, _ *clocktest.Manual) { j.Close() }, want: "the daemon is exiting"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			j, _, sched, log := readyJudge(t)

			// Act
			j.Prepare("a", "t1")
			tt.stop(j, sched)

			// Assert
			records := log.Records()
			if len(records) != 2 || records[0].Message != "started a classifier process ahead of the next prompt" ||
				records[1].Message != "stopped the classifier process no prompt asked" || records[1].Context["reason"] != tt.want {
				t.Fatalf("records = %+v, want the start and the stop because %q", records, tt.want)
			}
		})
	}
}

// TestTheProcessStartedInADeadOnesPlaceSharesItsTime pins that one prompt
// waits for one classification's time, however many processes it took.
func TestTheProcessStartedInADeadOnesPlaceSharesItsTime(t *testing.T) {
	// Arrange
	j, runner, _, _ := readyJudge(t)
	dead := &scriptedProcess{err: headless.ErrEndedUnasked}
	runner.next, runner.answer = dead, TokenHold
	j.Prepare("a", "t1")
	latest := time.Now().Add(RunTimeout)

	// Act
	_, process, err := j.ask(context.Background(), "q")

	// Assert
	if err != nil || process != ProcessCold || len(dead.until) != 1 || len(runner.until) != 1 {
		t.Fatalf("ask = %v, %v after %d and %d questions; want a cold answer after one of each", process, err, len(dead.until), len(runner.until))
	}
	if first := dead.until[0]; first.IsZero() || !first.Equal(runner.until[0]) || first.Before(latest) {
		t.Fatalf("deadlines %v and %v, want one, %s from the start", first, runner.until[0], RunTimeout)
	}
}
