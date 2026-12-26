package harness

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"zettel/daemon/integration/grantedclock"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/hostshortage"
	"zettel/logging/clock"
	"zettel/logging/kernelevent"
	"zettel/logging/kernelevent/awaittest"
)

// awaitChange answers true once check holds, checking now and again at every
// change the kernel reports under paths, or false once wait ends first. It is
// the harness's ONE wait on a file another process writes -- a log record, an
// address file, a socket -- and it never re-reads on a timer
// (awaittest.Change, which says what is followed and when paths is asked).
//
// A watch that fails fails t: a wait that can no longer see changes would
// otherwise only ever end at its bound.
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
	return awaittest.Change(wait, newRetry("the watch of a harness's wait"), check, paths)
}

// newFollower follows PATHS, outliving a host briefly short of open files as
// production's own follows do.
func newFollower(paths ...string) (*kernelevent.Follower, error) {
	return kernelevent.NewFollower(newRetry("the harness's watch on "+strings.Join(paths, ", ")), paths...)
}

// newRetry is production's own retry of a watch a shortage refused, WHAT
// naming the watch.
func newRetry(what string) kernelevent.Retry {
	return hostshortage.NewRetry(clock.System{}, dlog.NewTestLogger(), "daemon.harness.follow", what)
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

// followFiles answers what a wait on FILES follows (awaittest.Files).
func followFiles(files ...string) func() []string { return awaittest.Files(files...) }
