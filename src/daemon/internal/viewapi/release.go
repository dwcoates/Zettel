package viewapi

import (
	"errors"
)

// ErrReleased is what a feed read answers for a workspace this daemon
// released: another daemon serves it for good (ReleaseWorkspace).
var ErrReleased = errors.New("feed: the workspace was released to the daemon that now serves it")
