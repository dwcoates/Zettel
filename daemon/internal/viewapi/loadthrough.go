package viewapi

import (
	"errors"
)

// ErrTargetNotFound is a LoadThrough whose walk reached the conversation's
// start without drawing its target: no entry of the conversation corresponds
// to it. The pages already handed over stay loaded.
var ErrTargetNotFound = errors.New("feed: the walk reached the conversation's start without drawing the target row")
