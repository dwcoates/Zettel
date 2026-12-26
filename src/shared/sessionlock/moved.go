package sessionlock

import (
	"zettel/shared/shimapi"
)

type (
	State = shimapi.State
)

const (
	StateFree    = shimapi.StateFree
	StateHeld    = shimapi.StateHeld
	StateUnknown = shimapi.StateUnknown
)
