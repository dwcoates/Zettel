package promptapi

import (
	"errors"

	"zettel/daemon/internal/dlog"
)

// FailureLevel is the level a prompt the DAEMON submits records its failure
// at: a disabled workspace's refusal is the disable working, at INFO; every
// other failure is a failure, at ERROR.
func FailureLevel(err error) string {
	if errors.Is(err, ErrWorkspaceDisabled) {
		return dlog.LevelInfo
	}
	return dlog.LevelError
}
