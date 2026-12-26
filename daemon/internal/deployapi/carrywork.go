package deployapi

import (
	"errors"
)

// ErrTakenAway is ShimFleet.TakeUp's answer when the workspace's session was
// stopped while it moved: nothing is left to serve.
var ErrTakenAway = errors.New("rollout: the session was stopped while it moved to a new shim")
