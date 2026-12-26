package sessionwatcher

import (
	"zettel/daemon/internal/sessionapi"
)

type (
	Held     = sessionapi.Held
	Pointers = sessionapi.Pointers
)

var (
	ErrWatcherClosed = sessionapi.ErrWatcherClosed
)
