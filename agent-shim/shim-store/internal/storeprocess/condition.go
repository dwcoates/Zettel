package storeprocess

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"zettel/logging/clock"
)

// ErrExited is Await's answer when the process exited first.
var ErrExited = errors.New("the process exited before the condition held")

// Wait is one wait on a live process: Cond is polled until it holds, bounded
// by the process's OWN CPU (Budget, counted from the wait's start, as read by
// CPU) and by a wall-clock Guard against a process never scheduled.
type Wait struct {
	Cond   func() bool
	CPU    func() (time.Duration, error)
	Exited <-chan struct{}
	Budget time.Duration
	Guard  time.Duration
}

// Outcome is how a wait ended: Stalled says why it gave up, empty when the
// condition held; Wall and CPU are what the wait cost.
type Outcome struct {
	Stalled string
	Wall    time.Duration
	CPU     time.Duration
}

// Await runs one wait. It answers the outcome, or ErrExited, or the CPU
// reading's error, which is reported and never guessed around.
func Await(w Wait) (Outcome, error) {
	start := time.Now()
	startCPU, err := w.CPU()
	if err != nil {
		return Outcome{}, fmt.Errorf("reading the process's CPU time: %w", err)
	}
	spent := func() (time.Duration, error) {
		cpu, err := w.CPU()
		if err != nil {
			return 0, fmt.Errorf("reading the process's CPU time: %w", err)
		}
		return cpu - startCPU, nil
	}
	guard := clock.System{}.NewTimer(w.Guard)
	defer guard.Stop()
	ticker := clock.System{}.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()
	cpuCheck := clock.System{}.NewTicker(50 * time.Millisecond)
	defer cpuCheck.Stop()

	for {
		if w.Cond() {
			cpu, err := spent()
			if err != nil {
				return Outcome{}, err
			}
			return Outcome{Wall: time.Since(start), CPU: cpu}, nil
		}
		select {
		case <-w.Exited:
			return Outcome{}, ErrExited
		case <-cpuCheck.C:
			cpu, err := spent()
			if err != nil {
				return Outcome{}, err
			}
			if cpu > w.Budget {
				wall := time.Since(start)
				return Outcome{Wall: wall, CPU: cpu, Stalled: fmt.Sprintf(
					"it spent %s of its own CPU (budget %s) over %s of wall time without getting there",
					cpu.Round(time.Millisecond), w.Budget, wall.Round(time.Millisecond))}, nil
			}
		case <-guard.C:
			cpu, err := spent()
			if err != nil {
				return Outcome{}, err
			}
			return Outcome{Wall: time.Since(start), CPU: cpu, Stalled: fmt.Sprintf(
				"it was not scheduled enough to get there in %s of wall time (%s of its own CPU, budget %s)",
				w.Guard, cpu.Round(time.Millisecond), w.Budget)}, nil
		case <-ticker.C:
		}
	}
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
