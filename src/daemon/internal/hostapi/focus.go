package hostapi

import (
	"errors"
)

// ErrNoEmacsStream is a focus report that arrived with no Emacs WatchDaemon
// stream standing: there is no connection for it to belong to.
var ErrNoEmacsStream = errors.New("no Emacs WatchDaemon stream stands on this daemon")
