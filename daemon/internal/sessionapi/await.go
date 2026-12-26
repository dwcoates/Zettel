package sessionapi

import (
	"errors"
	"fmt"
)

// ErrWatcherClosed is what a wait answers when the watcher was torn down under
// it. A closed watcher will never become free and will never see a turn end,
// so the wait is ANSWERED rather than left hanging on a state that can no
// longer change.
var ErrWatcherClosed = errors.New("sessionwatcher: the watcher closed while a wait was standing")

// ErrClosedBeforeTurn is what a turn wait answers when the watcher closed
// while it waited on a turn this watcher NEVER HAD IN HAND (hadTurnLocked): no
// caller recorded the turn as going to the shim through it, or every start of
// it failed, and no stream or session fact named it. Every path that sends a turn to the shim records it
// here first, under the watcher's lock, so the close proves the turn was not
// delivered through this watcher -- a turn held for a session still coming up
// is one the NEXT watcher may run. It wraps ErrWatcherClosed, so a caller that
// only asks whether the watcher closed still reads that.
var ErrClosedBeforeTurn = fmt.Errorf("%w before the turn waited on reached it", ErrWatcherClosed)
