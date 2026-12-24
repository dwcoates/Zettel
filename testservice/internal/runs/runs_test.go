package runs

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	sharedlogging "zettel/logging"
	"zettel/logging/childgroup"
	"zettel/logging/recordlog"
)

// waitBound bounds every wait a test makes on a run: each run here writes a
// line or two and ends within milliseconds (measured 2026-11-16: 10-30ms per
// case), so a wait past it is a hang, said by name rather than outliving
// the suite.
const waitBound = 5 * time.Second

// await waits for CH, failing the test with WHAT past waitBound.
func (h *harness) await(ch <-chan []Event, what string) []Event {
	h.t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(waitBound):
		files, _ := filepath.Glob(filepath.Join(h.root, "*", "*"))
		h.reg.mu.Lock()
		live := len(h.reg.live)
		h.reg.mu.Unlock()
		stacks := make([]byte, 1<<20)
		stacks = stacks[:runtime.Stack(stacks, true)]
		h.t.Fatalf("waited %v for %s; %d runs live, files %v; the registry logged:\n%s\ngoroutines:\n%s", waitBound, what, live, files, h.log.String(), stacks)
		return nil
	}
}

func await[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(waitBound):
		t.Fatalf("waited %v for %s", waitBound, what)
		var zero T
		return zero
	}
}

// harness is a registry on a private root, with its log captured.
type harness struct {
	t    *testing.T
	root string
	log  *bytes.Buffer
	reg  *Registry
	now  time.Time
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, root: t.TempDir(), log: &bytes.Buffer{}, now: time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)}
	h.open()
	return h
}

func (h *harness) logger() *recordlog.Logger {
	return recordlog.New("tests", h.log, &bytes.Buffer{}, sharedlogging.FixedWindow(sharedlogging.LevelDebug), func() time.Time { return h.now })
}

func (h *harness) open() {
	h.t.Helper()
	reg, err := Open(h.root, h.logger(), func() time.Time { return h.now })
	if err != nil {
		h.t.Fatalf("Open: %v", err)
	}
	h.reg = reg
	h.t.Cleanup(func() { h.endRuns(reg) })
}

// endRuns kills every run REG still holds live and waits until each end is
// recorded. It runs before the root is removed: a run's end is written after
// its command exits, whoever still watches it, so a test that left a run going
// had its root removed under that write (2026-12-24, "directory not empty").
func (h *harness) endRuns(reg *Registry) {
	h.t.Helper()
	reg.mu.Lock()
	left := slices.Collect(maps.Keys(reg.live))
	reg.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), waitBound)
	defer cancel()
	for _, id := range left {
		if err := reg.Stop(id); err != nil {
			h.t.Errorf("run %s, left by the test, could not be stopped: %v", id, err)
		}
		if err := reg.Watch(ctx, id, 0, func(Event) error { return nil }); err != nil {
			h.t.Errorf("run %s, left by the test, recorded no end: %v", id, err)
		}
	}
}

// fifo makes a named pipe a run blocks on until the test writes it.
func fifo(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gate")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	return path
}

// release lets a run blocked on PATH go on.
func release(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("open the gate: %v", err)
	}
	if _, err := f.WriteString("go\n"); err != nil {
		t.Fatalf("write the gate: %v", err)
	}
	_ = f.Close()
}

func TestAHarnessLeavesNoRunWritingIntoItsRoot(t *testing.T) {
	// Arrange
	recorded := false

	// Act: a test leaves a run waiting on a gate nobody opens.
	t.Run("a test that leaves a run going", func(t *testing.T) {
		var h *harness
		var id string
		// CLEANUPS RUN LAST FIRST: taken after the first directory and before
		// the harness, this one runs once the harness has ended its runs and
		// before the directories go.
		_ = t.TempDir()
		t.Cleanup(func() {
			_, err := os.Stat(h.reg.endPath(id))
			recorded = err == nil
		})
		h = newHarness(t)
		id = h.start("read x < " + fifo(t))
	})

	// Assert
	if !recorded {
		t.Fatal("the run's end was not recorded before its root was removed")
	}
}

func (h *harness) start(script string) string {
	h.t.Helper()
	id, err := h.reg.Start(Spec{Dir: h.t.TempDir(), Argv: []string{"sh", "-c", script}, Label: "ws-1 round 1"})
	if err != nil {
		h.t.Fatalf("Start: %v", err)
	}
	return id
}

// watch collects every event of run ID from line FROM.
func (h *harness) watch(ctx context.Context, id string, from uint64) ([]Event, error) {
	var got []Event
	err := h.reg.Watch(ctx, id, from, func(e Event) error {
		got = append(got, e)
		return nil
	})
	return got, err
}

func lines(events []Event) []string {
	var out []string
	for _, e := range events {
		if e.End == nil {
			out = append(out, e.Text)
		}
	}
	return out
}

func last(events []Event) *End {
	if len(events) == 0 {
		return nil
	}
	return events[len(events)-1].End
}

func TestARunIsWatchedWholeToItsExit(t *testing.T) {
	tests := []struct {
		name  string
		from  uint64
		lines []string
	}{
		{name: "from its start", from: 0, lines: []string{"a", "b", "c"}},
		{name: "from a later line", from: 2, lines: []string{"b", "c"}},
		{name: "from past its last line", from: 9, lines: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			id := h.start("echo a; echo b >&2; echo c; exit 3")

			// Act
			got, err := h.watch(context.Background(), id, tt.from)

			// Assert
			if err != nil || !slices.Equal(lines(got), tt.lines) {
				t.Fatalf("Watch = (%v, %v), want lines %v", lines(got), err, tt.lines)
			}
			if end := last(got); end == nil || end.ExitCode != 3 || end.Lost || end.Stopped {
				t.Fatalf("end = %+v, want exit 3", end)
			}
		})
	}
}

func TestAWatcherOfARunningRunIsToldEachLineAsItIsWritten(t *testing.T) {
	// Arrange: the run writes one line, then waits on the gate.
	h := newHarness(t)
	gate := fifo(t)
	id := h.start("echo before; read x < " + gate + "; echo after")
	firstSeen := make(chan struct{})
	var got []Event
	done := make(chan error, 1)
	go func() {
		done <- h.reg.Watch(context.Background(), id, 0, func(e Event) error {
			got = append(got, e)
			if e.Text == "before" {
				close(firstSeen)
			}
			return nil
		})
	}()
	await(t, firstSeen, "the run's first line")

	// Act
	release(t, gate)
	err := await(t, done, "the watch's end")

	// Assert
	if err != nil || !slices.Equal(lines(got), []string{"before", "after"}) || last(got) == nil || last(got).ExitCode != 0 {
		t.Fatalf("Watch = (%v, %v), want before then after, then exit 0", got, err)
	}
}

func TestAnEndedRunIsReplayedToALaterWatcher(t *testing.T) {
	// Arrange: the run ends before anybody watches again.
	h := newHarness(t)
	id := h.start("echo one; echo two")
	if _, err := h.watch(context.Background(), id, 0); err != nil {
		t.Fatalf("first Watch: %v", err)
	}

	// Act
	got, err := h.watch(context.Background(), id, 0)

	// Assert
	if err != nil || !slices.Equal(lines(got), []string{"one", "two"}) || last(got) == nil || last(got).ExitCode != 0 {
		t.Fatalf("Watch = (%v, %v), want the run replayed and ended", got, err)
	}
}

func TestAStoppedRunEndsStoppedWithItsGroupKilled(t *testing.T) {
	// Arrange: the run and a child of it wait on the gate forever.
	h := newHarness(t)
	gate := fifo(t)
	id := h.start("echo up; (read y < " + gate + ") & read x < " + gate)
	upSeen := make(chan struct{})
	done := make(chan []Event, 1)
	go func() {
		var got []Event
		_ = h.reg.Watch(context.Background(), id, 0, func(e Event) error {
			got = append(got, e)
			if e.Text == "up" {
				close(upSeen)
			}
			return nil
		})
		done <- got
	}()
	await(t, upSeen, "the run's first line")

	// Act
	err := h.reg.Stop(id)

	// Assert
	got := h.await(done, "the stopped run's end")
	if err != nil || last(got) == nil || !last(got).Stopped || last(got).ExitCode != -1 {
		t.Fatalf("Stop = %v, end %+v; want a stopped run killed by a signal", err, last(got))
	}
}

// stopMissingAMember has the stop's kill reach only the group's leader, as a
// kill landing mid-fork misses the child the leader was forking; every later
// kill is LATER's.
func stopMissingAMember(h *harness, later func(pgid int) error) {
	calls := 0
	h.reg.killGroup = func(pgid int) error {
		calls++
		if calls == 1 {
			return syscall.Kill(pgid, syscall.SIGKILL)
		}
		return later(pgid)
	}
}

// stopAfterTheChildForked starts a run whose background child holds its
// output open, waits for the child, and stops the run.
func stopAfterTheChildForked(t *testing.T, h *harness) (string, <-chan []Event) {
	t.Helper()
	gate := fifo(t)
	id := h.start("(read y < " + gate + ") & echo up; read x < " + gate)
	upSeen := make(chan struct{})
	done := make(chan []Event, 1)
	go func() {
		var got []Event
		_ = h.reg.Watch(context.Background(), id, 0, func(e Event) error {
			got = append(got, e)
			if e.Text == "up" {
				close(upSeen)
			}
			return nil
		})
		done <- got
	}()
	await(t, upSeen, "the run's first line")
	if err := h.reg.Stop(id); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	return id, done
}

func TestAStoppedRunsMemberTheStopMissedIsKilledOnceItsLeaderExits(t *testing.T) {
	// Arrange
	h := newHarness(t)
	stopMissingAMember(h, childgroup.KillGroup)

	// Act
	_, done := stopAfterTheChildForked(t, h)

	// Assert
	got := h.await(done, "the stopped run's end")
	if last(got) == nil || !last(got).Stopped || last(got).ExitCode != -1 {
		t.Fatalf("end %+v; want a stopped run killed by a signal", last(got))
	}
}

func TestAKillOnceTheLeaderExitedThatFailsIsAnError(t *testing.T) {
	// Arrange: the second kill reaches the member but answers an error.
	h := newHarness(t)
	stopMissingAMember(h, func(pgid int) error {
		_ = childgroup.KillGroup(pgid)
		return errors.New("refused")
	})

	// Act
	_, done := stopAfterTheChildForked(t, h)

	// Assert
	h.await(done, "the stopped run's end")
	if !strings.Contains(h.log.String(), "a stopped run's group could not be killed once its leader exited") ||
		!strings.Contains(h.log.String(), "refused") {
		t.Fatalf("log = %s, want the failed kill recorded with its cause", h.log.String())
	}
}

func TestAStopOfAnEndedRunLeavesItAsItEnded(t *testing.T) {
	// Arrange
	h := newHarness(t)
	id := h.start("exit 0")
	if _, err := h.watch(context.Background(), id, 0); err != nil {
		t.Fatalf("Watch: %v", err)
	}

	// Act
	err := h.reg.Stop(id)

	// Assert
	got, _ := h.watch(context.Background(), id, 0)
	if err != nil || last(got) == nil || last(got).Stopped || last(got).ExitCode != 0 {
		t.Fatalf("Stop = %v, end %+v; want success and the exit it really had", err, last(got))
	}
}

func TestAnUnknownRunIsRefused(t *testing.T) {
	tests := []struct {
		name string
		call func(r *Registry) error
	}{
		{name: "a watch", call: func(r *Registry) error {
			return r.Watch(context.Background(), "nope", 0, func(Event) error { return nil })
		}},
		{name: "a stop", call: func(r *Registry) error { return r.Stop("nope") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)

			// Act
			err := tt.call(h.reg)

			// Assert
			if !errors.Is(err, ErrUnknownRun) {
				t.Fatalf("err = %v, want ErrUnknownRun", err)
			}
		})
	}
}

func TestAnUnstartableCommandLeavesNoRun(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	_, err := h.reg.Start(Spec{Dir: t.TempDir(), Argv: []string{filepath.Join(t.TempDir(), "no-such-program")}, Label: "ws-1"})

	// Assert
	var unstartable *UnstartableError
	if !errors.As(err, &unstartable) {
		t.Fatalf("Start = %v, want an UnstartableError", err)
	}
	if entries, _ := os.ReadDir(h.root); len(entries) != 0 {
		t.Fatalf("root holds %d entries, want no run left", len(entries))
	}
}

func TestARunInheritsNoRepositorySelector(t *testing.T) {
	// Arrange
	h := newHarness(t)
	t.Setenv("GIT_DIR", "/elsewhere/.git")
	id, err := h.reg.Start(Spec{Dir: t.TempDir(), Argv: []string{"sh", "-c", `echo "[${GIT_DIR-unset}] [$EXTRA]"`}, Env: []string{"EXTRA=added"}, Label: "ws-1"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Act
	got, err := h.watch(context.Background(), id, 0)

	// Assert
	if err != nil || !slices.Equal(lines(got), []string{"[unset] [added]"}) {
		t.Fatalf("Watch = (%v, %v), want GIT_DIR scrubbed and the added variable set", lines(got), err)
	}
}

func TestAWatchEndsWithItsContext(t *testing.T) {
	// Arrange
	h := newHarness(t)
	gate := fifo(t)
	id := h.start("read x < " + gate)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	_, err := h.watch(ctx, id, 0)

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Watch = %v, want the context's end", err)
	}
	release(t, gate)
	// The run is watched to its end, so nothing writes into the registry as
	// the test's directory is removed.
	if _, err := h.watch(context.Background(), id, 0); err != nil {
		t.Fatalf("Watch: %v", err)
	}
}

func TestOpenSettlesARunAPreviousLifeLeftRunningAsLostAndKillsIt(t *testing.T) {
	// Arrange: a group a previous life recorded, still running.
	h := newHarness(t)
	gate := fifo(t)
	leftover := exec.Command("sh", "-c", "read x < "+gate)
	leftover.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := leftover.Start(); err != nil {
		t.Fatalf("start the leftover: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(h.root, "old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(h.root, "old", "run.json"), record{PGID: leftover.Process.Pid}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.root, "old", "output.log"), []byte("partial\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	h.open()

	// Assert
	waitErr := leftover.Wait()
	var exit *exec.ExitError
	if !errors.As(waitErr, &exit) || exit.ExitCode() != -1 {
		t.Fatalf("the leftover's wait = %v, want it killed by a signal", waitErr)
	}
	got, err := h.watch(context.Background(), "old", 0)
	if err != nil || !slices.Equal(lines(got), []string{"partial"}) || last(got) == nil || !last(got).Lost {
		t.Fatalf("Watch = (%v, %v), want its partial output and a lost end", got, err)
	}
}

func TestOpenPrunesAnEndedRunPastItsRetention(t *testing.T) {
	tests := []struct {
		name string
		age  time.Duration
		kept bool
	}{
		{name: "a run ended within its retention is kept", age: time.Hour, kept: true},
		{name: "a run ended past its retention is pruned", age: Retention + time.Hour},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			id := h.start("exit 0")
			if _, err := h.watch(context.Background(), id, 0); err != nil {
				t.Fatalf("Watch: %v", err)
			}
			ended := h.now.Add(-tt.age)
			if err := os.Chtimes(filepath.Join(h.root, id, "end.json"), ended, ended); err != nil {
				t.Fatal(err)
			}

			// Act
			h.open()

			// Assert
			_, err := os.Stat(filepath.Join(h.root, id))
			if (err == nil) != tt.kept {
				t.Fatalf("run directory stat = %v, want kept %v", err, tt.kept)
			}
		})
	}
}

// bound is the no-watcher bound the bound's tests start runs with; a fake
// clock passes it, so its size is only what the end records.
const bound = 30 * time.Second

// timers stands in for the registry's clock of a no-watcher bound: each arming
// is kept, and passes only when the test fires it.
type timers struct {
	mu    sync.Mutex
	armed []*timer
}

type timer struct {
	d         time.Duration
	f         func()
	cancelled bool
}

func (h *harness) fakeTimers() *timers {
	c := &timers{}
	h.reg.after = c.after
	return c
}

func (c *timers) after(d time.Duration, f func()) func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	armed := &timer{d: d, f: f}
	c.armed = append(c.armed, armed)
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		armed.cancelled = true
	}
}

// fire passes every arming of D not yet cancelled.
func (c *timers) fire(d time.Duration) {
	for _, t := range c.all() {
		if t.d == d && !t.cancelled {
			t.f()
		}
	}
}

func (c *timers) all() []timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]timer, len(c.armed))
	for i, t := range c.armed {
		out[i] = *t
	}
	return out
}

// fireAll passes every arming, cancelled ones too: a timer may fire as its
// cancel lands.
func (c *timers) fireAll() {
	for _, t := range c.all() {
		t.f()
	}
}

func (h *harness) startBounded(script string, d time.Duration) string {
	h.t.Helper()
	id, err := h.reg.Start(Spec{Dir: h.t.TempDir(), Argv: []string{"sh", "-c", script}, Label: "ws-1 redundancy", UnwatchedBound: d})
	if err != nil {
		h.t.Fatalf("Start: %v", err)
	}
	return id
}

// attach watches run ID until ctx ends or the run does, closing SEEN once the
// line "up" is told: the watch is then counted.
func (h *harness) attach(ctx context.Context, id string) (seen <-chan struct{}, done <-chan []Event) {
	up := make(chan struct{})
	out := make(chan []Event, 1)
	go func() {
		var got []Event
		_ = h.reg.Watch(ctx, id, 0, func(e Event) error {
			got = append(got, e)
			if e.Text == "up" {
				close(up)
			}
			return nil
		})
		out <- got
	}()
	return up, out
}

func TestARunNobodyWatchesWithinItsBoundIsAskedToEndThenKilled(t *testing.T) {
	tests := []struct {
		name string
		// script reports its readiness on the pipe the test reads before the
		// bound passes, so its trap is set by then.
		trap  string
		grace bool
		exit  int
	}{
		{name: "one that ends on its SIGTERM ends with its own exit", trap: `trap 'echo cleaned; exit 7' TERM`, exit: 7},
		{name: "one that ignores its SIGTERM is killed once its grace passes", trap: `trap '' TERM`, grace: true, exit: -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			clock := h.fakeTimers()
			ready, gate := fifo(t), fifo(t)
			id := h.startBounded(tt.trap+"; echo up > "+ready+"; read x < "+gate, bound)
			release := make(chan error, 1)
			go func() {
				_, err := os.ReadFile(ready)
				release <- err
			}()
			if err := await(t, release, "the run to set its trap"); err != nil {
				t.Fatal(err)
			}
			armed := clock.all()

			// Act
			clock.fire(bound)
			if tt.grace {
				clock.fire(unwatchedKillGrace)
			}

			// Assert
			got, err := h.watch(context.Background(), id, 0)
			end := last(got)
			if err != nil || end == nil || !end.Stopped || end.UnwatchedBound != bound || end.ExitCode != tt.exit {
				t.Fatalf("Watch = (%v %+v, %v), want a run stopped for going unwatched exiting %d", lines(got), end, err, tt.exit)
			}
			// A SIGTERM that lands while the shell is opening its gate also has
			// the shell say the open was interrupted, so the trap's line is
			// not the only one.
			if !tt.grace && !slices.Contains(lines(got), "cleaned") {
				t.Fatalf("lines = %v, want what it wrote as it ended", lines(got))
			}
			if len(armed) != 1 || armed[0].d != bound {
				t.Fatalf("armed = %+v, want the bound counting from the start", armed)
			}
			if !strings.Contains(h.log.String(), "told a run nobody watched within its bound to end") {
				t.Fatalf("log = %s, want the stop recorded", h.log.String())
			}
		})
	}
}

func TestAWatcherBackWithinTheBoundKeepsTheRun(t *testing.T) {
	// Arrange: a watcher leaves, which counts the bound again, and another
	// arrives before it passes.
	h := newHarness(t)
	clock := h.fakeTimers()
	gate := fifo(t)
	id := h.startBounded("echo up; read x < "+gate+"; echo after", bound)
	ctx, leave := context.WithCancel(context.Background())
	seen, done := h.attach(ctx, id)
	await(t, seen, "the first watcher's line")
	leave()
	h.await(done, "the first watcher to leave")
	armedOnLeaving := len(clock.all())
	seen, done = h.attach(context.Background(), id)
	await(t, seen, "the second watcher's line")

	// Act: every arming fires late, as one racing an arrival does.
	clock.fireAll()
	release(t, gate)

	// Assert
	got := h.await(done, "the run's end")
	if end := last(got); end == nil || end.Stopped || end.UnwatchedBound != 0 || end.ExitCode != 0 || !slices.Equal(lines(got), []string{"up", "after"}) {
		t.Fatalf("events = %v, end %+v; want the run to go on to its own exit", lines(got), end)
	}
	if armedOnLeaving != 2 {
		t.Fatalf("armed %d times by the first watcher's leaving, want the start's and the leaving's", armedOnLeaving)
	}
}

func TestTheBoundDoesNotCountWhileAnotherWatcherStays(t *testing.T) {
	// Arrange
	h := newHarness(t)
	clock := h.fakeTimers()
	gate := fifo(t)
	id := h.startBounded("echo up; read x < "+gate, bound)
	stays, staying := h.attach(context.Background(), id)
	await(t, stays, "the staying watcher's line")
	ctx, leave := context.WithCancel(context.Background())
	seen, done := h.attach(ctx, id)
	await(t, seen, "the leaving watcher's line")

	// Act
	leave()
	h.await(done, "the leaving watcher")

	// Assert
	armed := clock.all()
	if len(armed) != 1 || !armed[0].cancelled {
		t.Fatalf("armed = %+v, want only the start's arming, cancelled by the first watcher", armed)
	}
	release(t, gate)
	h.await(staying, "the run's end")
}

func TestARunWithNoBoundIsNeverStoppedForGoingUnwatched(t *testing.T) {
	// Arrange
	h := newHarness(t)
	clock := h.fakeTimers()
	gate := fifo(t)
	id := h.startBounded("echo up; read x < "+gate, 0)
	ctx, leave := context.WithCancel(context.Background())
	seen, done := h.attach(ctx, id)
	await(t, seen, "the watcher's line")

	// Act
	leave()
	h.await(done, "the watcher to leave")

	// Assert
	if armed := clock.all(); len(armed) != 0 {
		t.Fatalf("armed = %+v, want no bound counting", armed)
	}
	release(t, gate)
	if _, err := h.watch(context.Background(), id, 0); err != nil {
		t.Fatalf("Watch: %v", err)
	}
}

func TestAnEndedRunIsLeftAloneByItsBound(t *testing.T) {
	// Arrange
	h := newHarness(t)
	clock := h.fakeTimers()
	id := h.startBounded("exit 0", bound)
	if _, err := h.watch(context.Background(), id, 0); err != nil {
		t.Fatalf("Watch: %v", err)
	}

	// Act
	clock.fireAll()

	// Assert
	got, err := h.watch(context.Background(), id, 0)
	if end := last(got); err != nil || end == nil || end.Stopped || end.UnwatchedBound != 0 || end.ExitCode != 0 {
		t.Fatalf("Watch = (%+v, %v), want the exit it really had", end, err)
	}
	if strings.Contains(h.log.String(), "nobody watched") {
		t.Fatalf("log = %s, want nothing stopped", h.log.String())
	}
}

func TestARunWhoseCommandExitedEndsAsItExitedWhenItsBoundPasses(t *testing.T) {
	// Arrange: the command exits, leaving a member holding its output open.
	h := newHarness(t)
	clock := h.fakeTimers()
	id := h.startBounded("(read y < "+fifo(t)+") & echo up", bound)
	h.reg.mu.Lock()
	live := h.reg.live[id]
	h.reg.mu.Unlock()
	for {
		live.mu.Lock()
		exited, changed := live.exited, live.changed
		live.mu.Unlock()
		if exited {
			break
		}
		await(t, changed, "the command's exit")
	}

	// Act
	clock.fireAll()

	// Assert
	got, err := h.watch(context.Background(), id, 0)
	end := last(got)
	if err != nil || end == nil || end.Stopped || end.UnwatchedBound != 0 || end.ExitCode != 0 || !slices.Equal(lines(got), []string{"up"}) {
		t.Fatalf("Watch = (%v %+v, %v), want its own exit 0", lines(got), end, err)
	}
}

func TestAnUnwatchedRunThatCannotBeSignalledIsAnError(t *testing.T) {
	// Arrange: the SIGTERM answers an error.
	h := newHarness(t)
	clock := h.fakeTimers()
	h.reg.termGroup = func(int) error { return errors.New("refused") }
	id := h.startBounded("read x < "+fifo(t), bound)

	// Act
	clock.fire(bound)
	clock.fire(unwatchedKillGrace)

	// Assert
	got, err := h.watch(context.Background(), id, 0)
	if end := last(got); err != nil || end == nil || end.UnwatchedBound != bound {
		t.Fatalf("Watch = (%+v, %v), want it killed once its grace passed", end, err)
	}
	if !strings.Contains(h.log.String(), "could not be told to end") || !strings.Contains(h.log.String(), "refused") {
		t.Fatalf("log = %s, want the failed signal recorded with its cause", h.log.String())
	}
}

func TestAnUnwatchedRunThatCannotBeKilledIsTriedAgainAndEndsAsItReallyDoes(t *testing.T) {
	// Arrange: neither the SIGTERM nor the kill lands.
	h := newHarness(t)
	clock := h.fakeTimers()
	h.reg.termGroup = func(int) error { return nil }
	h.reg.killGroup = func(int) error { return errors.New("refused") }
	gate := fifo(t)
	id := h.startBounded("read x < "+gate, bound)

	// Act
	clock.fire(bound)
	clock.fire(unwatchedKillGrace)

	// Assert
	armed := clock.all()
	if len(armed) != 3 || armed[2].d != bound || armed[2].cancelled {
		t.Fatalf("armed = %+v, want the bound counting again", armed)
	}
	release(t, gate)
	got, err := h.watch(context.Background(), id, 0)
	if end := last(got); err != nil || end == nil || end.Stopped || end.UnwatchedBound != 0 || end.ExitCode != 0 {
		t.Fatalf("Watch = (%+v, %v), want the exit it really had", end, err)
	}
	if !strings.Contains(h.log.String(), "a run nobody watched within its bound could not be killed") || !strings.Contains(h.log.String(), "refused") {
		t.Fatalf("log = %s, want the failed kill recorded with its cause", h.log.String())
	}
}

func TestTerminateGroupOfNoProcessIsDone(t *testing.T) {
	// Arrange: a group whose only process has been reaped.
	cmd := exec.Command("true")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}

	// Act
	err := terminateGroup(cmd.Process.Pid)

	// Assert
	if !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("terminateGroup = %v, want os.ErrProcessDone", err)
	}
}

func TestOpenAsksALeftoverRunWithABoundToEndThenKillsIt(t *testing.T) {
	// Arrange: a bounded run a previous life left, which ends on its SIGTERM.
	h := newHarness(t)
	ready, gate := fifo(t), fifo(t)
	leftover := exec.Command("sh", "-c", "trap 'exit 7' TERM; echo up > "+ready+"; read x < "+gate)
	leftover.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := leftover.Start(); err != nil {
		t.Fatalf("start the leftover: %v", err)
	}
	if _, err := os.ReadFile(ready); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(h.root, "old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(h.root, "old", "run.json"), record{PGID: leftover.Process.Pid, UnwatchedBound: bound}); err != nil {
		t.Fatal(err)
	}

	// Act: opened on the fake clock, so its kill passes only when fired.
	clock := &timers{}
	reg := &Registry{root: h.root, log: h.logger(), clock: func() time.Time { return h.now },
		killGroup: childgroup.KillGroup, termGroup: terminateGroup, live: map[string]*run{}}
	reg.after = clock.after
	reg.settleLeftover("old")

	// Assert
	waitErr := leftover.Wait()
	var exit *exec.ExitError
	if !errors.As(waitErr, &exit) || exit.ExitCode() != 7 {
		t.Fatalf("the leftover's wait = %v, want it to end on its SIGTERM", waitErr)
	}
	armed := clock.all()
	if len(armed) != 1 || armed[0].d != unwatchedKillGrace {
		t.Fatalf("armed = %+v, want the kill after its grace", armed)
	}
	clock.fireAll()
	if strings.Contains(h.log.String(), "could not be killed") {
		t.Fatalf("log = %s, want a gone group's kill to be no error", h.log.String())
	}
}

func TestAfterFuncRunsItsFunctionOnceItsDurationPasses(t *testing.T) {
	// Arrange
	ran := make(chan struct{})

	// Act
	cancel := afterFunc(time.Nanosecond, func() { close(ran) })
	defer cancel()

	// Assert
	await(t, ran, "the function to run")
}

// startWithInput starts SCRIPT with INPUT; the input file's path is its $1.
func (h *harness) startWithInput(script string, input []byte) (string, error) {
	return h.reg.Start(Spec{Dir: h.t.TempDir(), Argv: []string{"sh", "-c", script, "sh"}, Label: "ws-1 redundancy", Input: input})
}

func TestARunsInputIsItsLastArgumentAndGoesWithTheRun(t *testing.T) {
	tests := []struct {
		name  string
		input []byte
		line  string
	}{
		{name: "an input is a file the command reads", input: []byte("payload"), line: "1 payload"},
		{name: "an empty input is still a file", input: []byte{}, line: "1 "},
		{name: "no input adds no argument", line: "0 "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)

			// Act
			id, err := h.startWithInput(`echo "$# $(cat "${1:-/dev/null}")"`, tt.input)

			// Assert
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			got, err := h.watch(context.Background(), id, 0)
			if err != nil || !slices.Equal(lines(got), []string{tt.line}) {
				t.Fatalf("Watch = (%v, %v), want %q", lines(got), err, tt.line)
			}
			if _, err := os.Stat(h.reg.inputPath(id)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("stat of the input once ended = %v, want it removed", err)
			}
		})
	}
}

func TestAnInputThatCannotBeWrittenLeavesNoRun(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.reg.writeInput = func(string, []byte) error { return errors.New("disk full") }

	// Act
	_, err := h.startWithInput("exit 0", []byte("payload"))

	// Assert
	var storage *StorageError
	if !errors.As(err, &storage) {
		t.Fatalf("Start = %v, want a StorageError", err)
	}
	if entries, _ := os.ReadDir(h.root); len(entries) != 0 {
		t.Fatalf("root holds %d entries, want no run left", len(entries))
	}
	if !strings.Contains(h.log.String(), "the run's input file could not be written") || !strings.Contains(h.log.String(), "disk full") {
		t.Fatalf("log = %s, want the failed write recorded with its cause", h.log.String())
	}
}

func TestAnInputThatCannotBeRemovedIsAnError(t *testing.T) {
	// Arrange: the command turns its input into a directory holding a file.
	h := newHarness(t)

	// Act
	id, err := h.startWithInput(`rm "$1" && mkdir "$1" && : > "$1/x"`, []byte("payload"))

	// Assert
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := h.watch(context.Background(), id, 0); err != nil {
		t.Fatalf("Watch: %v", err)
	}
	if !strings.Contains(h.log.String(), "an ended run's input file could not be removed") {
		t.Fatalf("log = %s, want the failed removal recorded", h.log.String())
	}
}

func TestOpenRemovesTheInputOfARunItSettlesAsLost(t *testing.T) {
	// Arrange
	h := newHarness(t)
	if err := os.MkdirAll(filepath.Join(h.root, "old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.root, "old", "input"), []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Act
	h.open()

	// Assert
	if _, err := os.Stat(filepath.Join(h.root, "old", "input")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat of the lost run's input = %v, want it removed", err)
	}
}
