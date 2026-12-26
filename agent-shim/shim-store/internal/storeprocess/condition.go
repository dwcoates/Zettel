package storeprocess

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"zettel/logging/clock"
	"zettel/logging/kernelevent"
	"zettel/logging/kernelevent/awaittest"
)

// ErrExited is Await's answer when the process exited first.
var ErrExited = errors.New("the process exited before the condition held")

// errGuardRanOut is why a wait ends at its wall-clock guard.
var errGuardRanOut = errors.New("the hang guard ran out")

// overBudgetError is why a wait ends on a process that spent its CPU budget.
type overBudgetError struct{ cpu, budget time.Duration }

func (e *overBudgetError) Error() string {
	return fmt.Sprintf("it spent %s of its own CPU (budget %s)", e.cpu.Round(time.Millisecond), e.budget)
}

// CPUPace is how often a wait on a live process reads its CPU against its
// budget. The kernel raises no event for CPU spent, and a process spinning in a
// loop logs nothing, so it is read on a ticker (Wait.Pace). Each reading forks
// ps on macOS: at this pace a healthy wait on the store, 0.62s at most, forks
// none, and a store that spins is still named long before the hang guard.
const CPUPace = time.Second

// Wait is one wait on a live process: Cond is checked at each change under
// Paths until it holds, bounded by the process's OWN CPU (Budget, as read by
// CPU at each tick of Pace) and by a wall-clock Guard against a process never
// scheduled. Retry paces a watch a shortage of open files refused.
//
// THE CPU IS COUNTED OVER THE PROCESS'S WHOLE LIFE, so a wait reads none until
// its first tick. Every wait here begins as its process starts, or is on one
// already serving, which it ends at once.
type Wait struct {
	Cond   func() bool
	Paths  func() []string
	Retry  kernelevent.Retry
	CPU    func() (time.Duration, error)
	Pace   <-chan time.Time
	Exited <-chan struct{}
	Budget time.Duration
	Guard  time.Duration
}

// Outcome is how a wait ended: Stalled says why it gave up, empty when the
// condition held; Wall is how long the wait took.
type Outcome struct {
	Stalled string
	Wall    time.Duration
}

// Await runs one wait. It answers the outcome, or ErrExited, or the error of
// the CPU reading or of the watch, which is reported and never guessed around.
func Await(w Wait) (Outcome, error) {
	start := time.Now()
	guarded, cancel := clock.System{}.WithTimeoutCause(context.Background(), w.Guard, errGuardRanOut)
	defer cancel()
	alive, release := awaittest.Until(guarded, w.Exited, ErrExited)
	defer release()
	inBudget, end := context.WithCancelCause(alive)
	defer end(nil)
	// It ends with inBudget, which this function ends.
	go w.watchBudget(inBudget, end)

	held, err := awaittest.Change(inBudget, w.Retry, w.Cond, w.Paths)
	wall := time.Since(start)
	if err != nil {
		return Outcome{}, err
	}
	if held {
		return Outcome{Wall: wall}, nil
	}
	why := context.Cause(inBudget)
	if over := (*overBudgetError)(nil); errors.As(why, &over) {
		return Outcome{Wall: wall, Stalled: fmt.Sprintf("%v over %s of wall time without getting there", over, wall.Round(time.Millisecond))}, nil
	}
	if !errors.Is(why, errGuardRanOut) {
		return Outcome{}, why
	}
	cpu, err := w.spent()
	if err != nil {
		return Outcome{}, err
	}
	return Outcome{Wall: wall, Stalled: fmt.Sprintf(
		"it was not scheduled enough to get there in %s of wall time (%s of its own CPU, budget %s)",
		w.Guard, cpu.Round(time.Millisecond), w.Budget)}, nil
}

// watchBudget reads the process's CPU at each tick until CTX ends, and ends the
// wait once it has spent its budget, or on a reading that failed.
func (w Wait) watchBudget(ctx context.Context, end context.CancelCauseFunc) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.Pace:
		}
		cpu, err := w.spent()
		if err != nil {
			end(err)
			return
		}
		if cpu > w.Budget {
			end(&overBudgetError{cpu: cpu, budget: w.Budget})
			return
		}
	}
}

// spent is the process's CPU so far.
func (w Wait) spent() (time.Duration, error) {
	cpu, err := w.CPU()
	if err != nil {
		return 0, fmt.Errorf("reading the process's CPU time: %w", err)
	}
	return cpu, nil
}

// CPU answers the user plus system CPU time live process PID has used
// so far: /proc/PID/stat on Linux, ps(1) elsewhere (macOS has no /proc).
func CPU(pid int) (time.Duration, error) {
	if raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
		// The command name is parenthesised and may hold spaces: the fields
		// counted from the state onwards follow its LAST ')'.
		text := string(raw)
		fields := strings.Fields(text[strings.LastIndexByte(text, ')')+1:])
		if len(fields) < 13 {
			return 0, fmt.Errorf("/proc/%d/stat has %d fields after the name, want utime and stime", pid, len(fields))
		}
		var ticks int64
		for _, f := range fields[11:13] {
			n, err := strconv.ParseInt(f, 10, 64)
			if err != nil {
				return 0, fmt.Errorf("/proc/%d/stat: %w", pid, err)
			}
			ticks += n
		}
		// USER_HZ is 100 on every Linux this suite runs on.
		return time.Duration(ticks) * 10 * time.Millisecond, nil
	}
	out, err := exec.Command("ps", "-o", "time=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, fmt.Errorf("ps -o time= -p %d: %w", pid, err)
	}
	return parsePSTime(strings.TrimSpace(string(out)))
}

// parsePSTime reads ps(1)'s `time` column: [[hh:]mm:]ss[.ff].
func parsePSTime(text string) (time.Duration, error) {
	parts := strings.Split(text, ":")
	if text == "" || len(parts) > 3 {
		return 0, fmt.Errorf("ps time %q is not [[hh:]mm:]ss[.ff]", text)
	}
	secs, err := strconv.ParseFloat(parts[len(parts)-1], 64)
	if err != nil {
		return 0, fmt.Errorf("ps time %q: %w", text, err)
	}
	total := time.Duration(secs * float64(time.Second))
	unit := time.Minute
	for i := len(parts) - 2; i >= 0; i-- {
		n, err := strconv.Atoi(parts[i])
		if err != nil {
			return 0, fmt.Errorf("ps time %q: %w", text, err)
		}
		total += time.Duration(n) * unit
		unit *= 60
	}
	return total, nil
}
