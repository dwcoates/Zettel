package sessionapi

import (
	"errors"
)

// ErrWatcherClosed is what a wait answers when the watcher was torn down under
// it. A closed watcher will never become free and will never see a turn end,
// so the wait is ANSWERED rather than left hanging on a state that can no
// longer change.
var ErrWatcherClosed = errors.New("sessionwatcher: the watcher closed while a wait was standing")
