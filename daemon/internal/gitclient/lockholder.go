// lockholder.go gathers what helps name the holder of a lock a git gave up
// waiting for, for that failure's ERROR record. git writes no holder into a
// lock file, and by the time anyone reads the log the holder is gone, so only
// what is read at the failure itself can say who it was (2026-12-25,
// land-cheaper-search: packed-refs.lock, and no record naming its holder).
package gitclient

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"zettel/daemon/internal/childproc"
	"zettel/daemon/internal/dlog"
	"zettel/logging/clock"
)

// refusedLock is git's refusal to take a lock file another process holds,
// whose first group is the lock file's path.
var refusedLock = regexp.MustCompile(`Unable to create '([^']+\.lock)': File exists`)

// pgrepBinary lists the host's git processes. A variable so a test can stand a
// script in for it.
var pgrepBinary = "pgrep"

// pgrepGitPattern matches a process whose command is git.
const pgrepGitPattern = "(^|/)git( |$)"

// pgrepBound is how long the listing may take: three times the slowest of 40
// `pgrep -fl` runs measured on a host at a load of 7 to 19 (26ms, of a 21ms
// median, 2026-12-25). A listing it cuts is recorded as that failure.
var pgrepBound = 78 * time.Millisecond

// flight is one git this client is running.
type flight struct {
	pid     int
	dir     string
	args    []string
	started time.Time
}

// flights are the gits this client is running right now, by pid: the holders
// the daemon can name exactly.
type flights struct {
	mu      sync.Mutex
	running map[int]flight
}

// enter records a started git and answers the call that removes it.
func (f *flights) enter(one flight) (leave func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.running == nil {
		f.running = make(map[int]flight)
	}
	f.running[one.pid] = one
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.running, one.pid)
	}
}

// during is the watch (childSpec.watch) that keeps git run with ARGS in DIR
// among the flights from its start to its exit, and does what WATCH does, when
// there is one, besides.
func (f *flights) during(dir string, args []string, watch func(pid int, output func() (int64, error)) (finished func())) func(pid int, output func() (int64, error)) (finished func()) {
	return func(pid int, output func() (int64, error)) (finished func()) {
		leave := f.enter(flight{pid: pid, dir: dir, args: args, started: time.Now()})
		if watch == nil {
			return leave
		}
		watched := watch(pid, output)
		return func() {
			watched()
			leave()
		}
	}
}

// list renders the running gits at NOW, oldest first.
func (f *flights) list(now time.Time) []string {
	f.mu.Lock()
	running := make([]flight, 0, len(f.running))
	for _, one := range f.running {
		running = append(running, one)
	}
	f.mu.Unlock()
	slices.SortFunc(running, func(a, b flight) int { return a.started.Compare(b.started) })
	lines := make([]string, 0, len(running))
	for _, one := range running {
		lines = append(lines, fmt.Sprintf("pid %d, %dms: git -C %s %s", one.pid, now.Sub(one.started).Milliseconds(), one.dir, strings.Join(one.args, " ")))
	}
	return lines
}

// lockEvidence answers the fields that help name the holder of the lock STDERR
// says git could not take, and nil when STDERR refused no lock:
//
//   - lock: the lock file.
//   - lock_present, lock_age_ms: whether it still stands and for how long. A
//     lock long older than any wait is one a dead git left behind; a young or
//     a gone one is contention.
//   - daemon_gits: the gits this daemon is running now.
//   - host_gits: every git process on the host, agents' and the user's too.
//
// A read that fails names its error in place of its answer.
func (c *client) lockEvidence(ctx context.Context, stderr string) dlog.Context {
	match := refusedLock.FindStringSubmatch(stderr)
	if match == nil {
		return nil
	}
	now := time.Now()
	fields := dlog.Context{"lock": match[1], "daemon_gits": c.flights.list(now)}
	switch info, err := os.Stat(match[1]); {
	case errors.Is(err, fs.ErrNotExist):
		fields["lock_present"] = false
	case err != nil:
		fields["lock_error"] = err.Error()
	default:
		fields["lock_present"] = true
		fields["lock_age_ms"] = now.Sub(info.ModTime()).Milliseconds()
	}
	hostGits, err := listHostGits(ctx)
	if err != nil {
		fields["host_gits_error"] = err.Error()
	} else {
		fields["host_gits"] = hostGits
	}
	return fields
}

// listHostGits answers one "PID COMMAND" line per git process on the host.
// pgrep, never ps: ps reads every process's task and hangs on a wedged one
// (.githooks/reference-transaction). The listing outlives a caller's
// cancellation, since it describes a failure that already happened.
func listHostGits(ctx context.Context) ([]string, error) {
	bounded, cancel := clock.System{}.WithTimeout(context.WithoutCancel(ctx), pgrepBound)
	defer cancel()
	cmd := childproc.CommandContext(bounded, childproc.Stable, pgrepBinary, "-fl", pgrepGitPattern)
	stdout, stderr, runErr, err := childproc.Run(cmd, nil)
	if bounded.Err() != nil {
		return nil, fmt.Errorf("listing git processes: pgrep passed its %s bound: %w", pgrepBound, bounded.Err())
	}
	var exit *exec.ExitError
	switch {
	case err != nil:
		return nil, fmt.Errorf("listing git processes: %w", err)
	case errors.As(runErr, &exit) && exit.ExitCode() == 1:
		// pgrep's answer for no process matching.
		return []string{}, nil
	case runErr != nil:
		return nil, fmt.Errorf("listing git processes: %w (stderr %q)", runErr, stderr)
	}
	return lines(strings.TrimRight(stdout, "\n")), nil
}
