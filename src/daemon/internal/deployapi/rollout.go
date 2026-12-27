package deployapi

import (
	"errors"
)

// ErrJoining refuses a handover asked of a successor that is still joining: it
// serves nothing yet, so it has nothing to hand over.
var ErrJoining = errors.New("rollout: this daemon is a successor still joining; it serves nothing to roll out")
