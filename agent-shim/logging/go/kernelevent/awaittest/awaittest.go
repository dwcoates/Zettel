// Package awaittest is every Go system's one wait, in its tests, on a file
// another process writes: a log record, an address file, a build report.
//
// IT NEVER RE-READS ON A TIMER. The test's check runs once, and again at each
// change the kernel reports to the files it reads (kernelevent.Follower). A
// failure bound is the caller's context.
//
// WHAT RAISES NO CHANGE IS WAITED FOR THROUGH THE LOG OF WHO DID IT. A socket
// that starts accepting and a transaction that becomes readable change no file
// a test can follow, but a service that writes a record AFTER either is one
// whose log can be (Log): the write of that record is the change, and the check
// asks the socket or the database again.
//
// It is test support: no production code imports it.
package awaittest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"zettel/logging"
	"zettel/logging/clock"
	"zettel/logging/kernelevent"
)

// Change answers true once check holds, checking now and again at every
// change the kernel reports under paths, or false once ctx ends first. It
// looks one last time when ctx ends, so what a process did just before the exit
// that ended ctx (Until) is still seen. Its error is a watch that failed: a wait that can no longer see changes would
// otherwise only ever end at its bound. RETRY paces a watch a host short of
// open files refused.
//
// A WAIT ALREADY SATISFIED FOLLOWS NOTHING, and any other holds one follow
// until it ends (kernelevent.Follower), so a record appended costs the check
// alone.
//
// PATHS IS ASKED AGAIN AT EVERY CHANGE OF NAMES, so a file that a change made
// (a log target rotated in, a workspace's sink linked) is followed from then
// on; a plain write to a file moves no name. Every check runs under a watch of
// what paths answers once that watch is in place (followSettled), so a change
// in between is reported.
//
// CHECK RUNS ON THE CALLER'S GOROUTINE, so it may fail the test itself.
func Change(ctx context.Context, retry kernelevent.Retry, check func() bool, paths func() []string) (bool, error) {
	if check() {
		return true, nil
	}
	followed := paths()
	f, err := kernelevent.NewFollower(retry, followed...)
	if err != nil {
		return false, fmt.Errorf("watch %v: %w", followed, err)
	}
	defer f.Close()
	for names := true; ; {
		if names {
			if followed, err = followSettled(f, ctx, followed, paths); err != nil {
				return false, fmt.Errorf("watch %v: %w", followed, err)
			}
		}
		if check() {
			return true, nil
		}
		change, err := f.Wait(ctx)
		if ctx.Err() != nil {
			return check(), nil
		}
		if err != nil {
			return false, fmt.Errorf("watch %v: %w", followed, err)
		}
		names = change.Names
	}
}

// followSettled makes F, which follows FOLLOWED, follow what paths answers,
// again until paths answers what was followed before it was asked, or ctx
// ends. It answers what F then follows.
//
// WHAT TO FOLLOW CAN CHANGE WHILE THE WATCH IS TAKEN, and the watch then missed
// the change that moved it: a sink's link renamed into place after paths was
// asked and before its directory was watched leaves its target unfollowed, and
// the target's first write was never reported (2026-11-15 20:19,
// TestWebappLayer/WebappLayerRestartHandover in a merge gate).
func followSettled(f *kernelevent.Follower, ctx context.Context, followed []string, paths func() []string) ([]string, error) {
	for ctx.Err() == nil {
		now := paths()
		if slices.Equal(now, followed) {
			break
		}
		if err := f.Follow(now...); err != nil {
			return now, err
		}
		followed = now
	}
	return followed, nil
}

// Files answers what a wait on FILES follows: each file (its writes),
// and every directory from its own up to the first that exists (its making,
// its rotation and its replacement). A file that is a symbolic link is
// followed through its target too: the target, and every directory from the
// target's own up to the first that exists.
//
// A LINK WHOSE TARGET IS NOT WRITTEN YET IS DANGLING, and a watch cannot open
// it, so only the link's own directory was followed -- which the target's
// making, in another directory, never changes. A workspace's sink is such a
// link (`.claude/emacs/webapp.log` into the logs directory): a wait taken
// before the page's first record never saw it written, and ran out its bound
// with the record standing (2026-11-15 06:31,
// TestWebappLayer/WebappLayerRestartHandover in a full run).
func Files(files ...string) func() []string {
	return func() []string {
		var out []string
		seen := map[string]bool{}
		add := func(p string) {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
		addWithDirs := func(f string) {
			add(f)
			for dir := filepath.Dir(f); ; dir = filepath.Dir(dir) {
				add(dir)
				if _, err := os.Stat(dir); err == nil || dir == filepath.Dir(dir) {
					break
				}
			}
		}
		for _, f := range files {
			addWithDirs(f)
			target, err := os.Readlink(f)
			if err != nil {
				continue
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(f), target)
			}
			addWithDirs(target)
		}
		return out
	}
}

// Log is what a wait on the log at PATH follows: the log and its warnings
// file, which alone holds its warn and error records.
func Log(path string) func() []string {
	return Files(path, logging.WarningsPath(path))
}

// Until answers CTX ended as well by END closing, for a wait on what only one
// process can do: END is its exit, and context.Cause then answers WHY.
func Until(ctx context.Context, end <-chan struct{}, why error) (context.Context, context.CancelFunc) {
	alive, cancel := context.WithCancelCause(ctx)
	go func() {
		select {
		case <-end:
			cancel(why)
		case <-alive.Done():
		}
	}()
	return alive, func() { cancel(nil) }
}

// shortagePause is the wait before a watch a host short of open files refused
// is taken again: long enough not to press a full file table, short beside any
// bound a wait is given.
const shortagePause = 100 * time.Millisecond

// NewRetry is the Retry of a test with none of its own: it writes each refusal
// through LOGF, a test's Logf, and tries again after shortagePause.
func NewRetry(logf func(format string, args ...any)) kernelevent.Retry {
	return retry{clock: clock.System{}, logf: logf}
}

type retry struct {
	clock clock.Clock
	logf  func(format string, args ...any)
}

func (r retry) Wait(ctx context.Context, err error) error {
	r.logf("awaittest: the host is short of open files or socket memory; the watch is taken again in %s: %v", shortagePause, err)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-r.clock.After(shortagePause):
		return nil
	}
}

func (r retry) Recovered() {
	r.logf("awaittest: the host's shortage no longer refuses the watch")
}
