package viewapi

import (
	"errors"
)

var (
	// ErrNoHistorySource is a HistorySource with no shim to read from (a
	// hibernated workspace, a shim not yet up) or no book yet. The feed serves
	// what it holds; nothing older is reachable until a source comes up
	// (SourceUp, or a watch opening).
	ErrNoHistorySource = errors.New("feed: no shim is up to read history from")
	// ErrHistoryUnavailable wraps every failure to read a page a reader's
	// request needed: the shim's or the store's refusal, or a transport error.
	ErrHistoryUnavailable = errors.New("feed: a history page could not be read")
)
