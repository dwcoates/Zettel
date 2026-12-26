package sessionlock

import (
	"zettel/daemon/internal/shimapi"
)

type (
	State = shimapi.State
)

const (
	StateFree    = shimapi.StateFree
	StateHeld    = shimapi.StateHeld
	StateUnknown = shimapi.StateUnknown
)
