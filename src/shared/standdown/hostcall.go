package standdown

import (
	"errors"

	"connectrpc.com/connect"
)

// hostCallStandingDown marks a host call's Connect error as the daemon's own
// answer that it is handing over or exiting.
const hostCallStandingDown = "zettel-daemon-standing-down"

// HostCall is the Connect error a service's host call is answered when CAUSE is
// this daemon handing over or exiting rather than a failure (AnsweredHostCall
// reads it back).
func HostCall(cause error) error {
	err := connect.NewError(connect.CodeUnavailable, cause)
	err.Meta().Set(hostCallStandingDown, "true")
	return err
}

// AnsweredHostCall reports whether ERR, a host call's, is a daemon's answer
// that it is handing over or exiting (HostCall). The next daemon takes the same
// call.
func AnsweredHostCall(err error) bool {
	var answered *connect.Error
	return errors.As(err, &answered) && answered.Meta().Get(hostCallStandingDown) != ""
}
