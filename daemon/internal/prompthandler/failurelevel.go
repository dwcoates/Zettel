package prompthandler

import (
	"errors"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/promptqueue"
)

// FailureLevel is the level a prompt the DAEMON submits records its failure
// at: a disabled workspace's refusal is the disable working, at INFO; every
// other failure is a failure, at ERROR.
func FailureLevel(err error) string {
	if errors.Is(err, promptqueue.ErrWorkspaceDisabled) {
		return dlog.LevelInfo
	}
	return dlog.LevelError
}
