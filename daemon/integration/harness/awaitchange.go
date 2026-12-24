package harness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/integration/grantedclock"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/hostshortage"
	"zettel/daemon/internal/kernelevent"
	"zettel/logging/clock"
)

// awaitChange answers true once check holds, checking now and again at every
// change the kernel reports under paths, or false once wait ends first. It is
// the harness's ONE wait on a file another process writes -- a log record, an
// address file, a socket -- and it never re-reads on a timer.
//
// A WAIT ALREADY SATISFIED FOLLOWS NOTHING, and any other holds one follow
// until it ends (kernelevent.Follower), so a record appended costs the check
// alone.
//
// PATHS IS ASKED AGAIN AT EVERY CHANGE OF NAMES, so a file that a change made
// (a log target rotated in, a workspace's sink linked) is followed from then
// on; a plain write to a file moves no name. Every check runs under a watch of
// what paths answers once that watch is in place (followSettled), so a change
// in between is reported. A watch that fails fails t: a wait that can no
// longer see changes would otherwise only ever end at its bound.
func awaitChange(t testing.TB, wait context.Context, check func() bool, paths func() []string) bool {
	t.Helper()
	held, err := awaitFollowedChange(wait, check, paths)
	if err != nil {
		t.Fatalf("harness: %v", err)
	}
	return held
}

// awaitFollowedChange is awaitChange answering the watch's failure, for a
// teardown, which must go on past it.
func awaitFollowedChange(wait context.Context, check func() bool, paths func() []string) (bool, error) {
	if check() {
		return true, nil
	}
	followed := paths()
	f, err := newFollower(followed...)
	if err != nil {
		return false, fmt.Errorf("watch %v: %w", followed, err)
	}
	defer f.Close()
	for names := true; ; {
		if names {
			if followed, err = followSettled(f, wait, followed, paths); err != nil {
				return false, fmt.Errorf("watch %v: %w", followed, err)
			}
		}
		if check() {
			return true, nil
		}
		change, err := f.Wait(wait)
		if wait.Err() != nil {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("watch %v: %w", followed, err)
		}
		names = change.Names
	}
}

// followSettled makes F, which follows FOLLOWED, follow what paths answers,
// again until paths answers what was followed before it was asked, or wait
// ends. It answers what F then follows.
//
// WHAT TO FOLLOW CAN CHANGE WHILE THE WATCH IS TAKEN, and the watch then missed
// the change that moved it: a sink's link renamed into place after paths was
// asked and before its directory was watched leaves its target unfollowed, and
// the target's first write was never reported (2026-11-15 20:19,
// TestWebappLayer/WebappLayerRestartHandover in a merge gate).
func followSettled(f *kernelevent.Follower, wait context.Context, followed []string, paths func() []string) ([]string, error) {
	for wait.Err() == nil {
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

// newFollower follows PATHS, outliving a host briefly short of open files as
// production's own follows do.
func newFollower(paths ...string) (*kernelevent.Follower, error) {
	what := "the harness's watch on " + strings.Join(paths, ", ")
	return kernelevent.NewFollower(hostshortage.NewRetry(clock.System{}, dlog.NewTestLogger(), "daemon.harness.follow", what), paths...)
}

// errExited is the cause an untilExit wait ends with at its process's exit.
var errExited = errors.New("the process awaited has exited")

// untilExit answers WAIT ended as well by process PID's exit, for a wait on
// what only that process can do: its cause is then errExited. An exit that
// cannot be watched ends it too, naming why.
func untilExit(wait context.Context, pid int) (context.Context, context.CancelFunc) {
	alive, end := context.WithCancelCause(wait)
	go func() {
		if err := kernelevent.WaitExit(alive, pid); err != nil {
			end(fmt.Errorf("watch process %d's exit: %w", pid, err))
			return
		}
		end(errExited)
	}()
	return alive, func() { end(nil) }
}

// explainUntilExit answers why ALIVE, untilExit's of WAIT, ended.
func explainUntilExit(wait, alive context.Context) error {
	if wait.Err() != nil {
		return grantedclock.Explain(wait)
	}
	return context.Cause(alive)
}

// followFiles answers what a wait on FILES follows: each file (its writes),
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
func followFiles(files ...string) func() []string {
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
