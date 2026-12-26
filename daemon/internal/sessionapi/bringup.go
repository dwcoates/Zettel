package sessionapi

import (
	"errors"
	"fmt"

	"zettel/daemon/internal/shimapi"
)

// ErrWorkspaceClosed refuses a start of a workspace marked closed. A closed
// workspace is never revived or started: the open verb is the one way back,
// and it marks the workspace open before anything starts it. So a held
// prompt's revival racing a kill (which marks the workspace closed before it
// stops the session) can never bring a session up under the kill.
var ErrWorkspaceClosed = errors.New("bringup: the workspace is closed; only the open verb brings it back")

// ErrWorkspaceDisabled refuses a start of a disabled workspace: it runs no
// session until it is enabled (zettel.v1.SetWorkspaceDisabled), whoever asks.
// It IS a stand-down this daemon ordered, so every start site records it as
// one (IsStandDown) and none reads it as a failed start.
var ErrWorkspaceDisabled = fmt.Errorf("bringup: the workspace is disabled; it runs no session until it is enabled: %w", shimapi.ErrStandDownOrdered)

// ErrNotServed marks a start that failed because the workspace stopped being
// this daemon's while it ran: a handover moved it to a successor, whose own
// shim then refused this daemon's start. It is the other daemon's workspace,
// not a failed bring-up, so it is recorded as stood down.
var ErrNotServed = errors.New("bringup: the workspace is no longer served by this daemon")

// ErrServedElsewhere is ErrNotServed for a start refused before it began
// because ANOTHER DAEMON serves the workspace: a handover's successor it moved
// to, or an older daemon that keeps it until it is free to move. That daemon
// has its session, so nothing is wrong with the workspace.
var ErrServedElsewhere = fmt.Errorf("bringup: another daemon serves the workspace: %w", ErrNotServed)

// IsStandDown reports whether a start's ERR is a stand-down this daemon ordered
// rather than a failed start: the supervisor stood the shim down while the
// start ran (an exit's drain, a stop of the workspace's session), refused a
// spawn once it began standing down, or the workspace stopped being this
// daemon's (ErrNotServed). THE ONE CLASSIFICATION every start site records
// by, so a stop a start ran into is never an ERROR at one site and a stand-down
// at another.
func IsStandDown(err error) bool {
	return errors.Is(err, shimapi.ErrStandDownOrdered) || errors.Is(err, shimapi.ErrStandingDown) ||
		errors.Is(err, ErrNotServed)
}
