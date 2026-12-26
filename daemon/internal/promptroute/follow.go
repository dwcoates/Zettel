package promptroute

import (
	"context"
	"errors"
	"fmt"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/followserving"
	"zettel/daemon/internal/ids"
)

// ErrServedElsewhere is a call no daemon took: each one asked answered that
// another serves the workspace, or no longer runs.
var ErrServedElsewhere = errors.New("promptroute: no daemon asked serves the workspace")

// ErrUnresolved is a call whose workspace's serving daemon could not be
// resolved, so no daemon took it.
var ErrUnresolved = errors.New("promptroute: the daemon that serves the workspace could not be resolved")

// errMovedAway is a daemon's answer that it does not serve the workspace, so it
// took nothing.
var errMovedAway = errors.New("promptroute: the daemon asked does not serve the workspace")

// MovedAway says that the daemon asked took nothing, because it does not serve
// the workspace: CAUSE is its answer.
func MovedAway(cause error) error { return fmt.Errorf("%w: %w", errMovedAway, cause) }

// movedAway reports whether ERR says a daemon that runs took nothing, because it
// does not serve the workspace: another daemon's answer, or this one's queue.
func movedAway(err error) bool {
	return errors.Is(err, errMovedAway) || errors.Is(err, bounce.ErrMovedAway)
}

// Settling is a Serving that also waits out the end of a move under way
// (rollout.Controller).
type Settling interface {
	Serving
	AwaitMoveSettled(ctx context.Context, ws ids.WorkspaceID) (deployapi.Standing, error)
}

// Follow has the daemon that serves WS take a call: ASK makes it at that
// daemon's private address, empty for this one (Route).
//
// THE WORKSPACE MAY MOVE WHILE THE CALL IS ON THE WAY. A daemon that answers it
// does not serve the workspace (MovedAway), or that is gone (TargetGone), took
// nothing, so MOVED is told why, where the workspace went is read again, and the
// call is made there (followserving.Trail). Any other error of ASK's is the
// call's own, answered as it is.
func Follow(ctx context.Context, serving Settling, elsewhere func(ctx context.Context, ws ids.WorkspaceID) (string, bool, error), ws ids.WorkspaceID, ask func(address string) error, moved func(error)) error {
	var trail followserving.Trail
	for {
		address, err := Route(ctx, serving, elsewhere, ws)
		if err != nil {
			return fmt.Errorf("route to %q: %w: %w", ws, ErrUnresolved, err)
		}
		if first, last := trail.Ask(address); !first {
			return fmt.Errorf("route to %q: %w: %w", ws, ErrServedElsewhere, last)
		}
		if address == "" {
			err = AskHere(ctx, serving, ws, func() error { return ask("") })
		} else {
			err = ask(address)
		}
		if !movedAway(err) && !TargetGone(err) {
			return err
		}
		moved(err)
		trail.Moved(err)
	}
}

// AskHere makes a call of a daemon's own for WS here, where WS was found: ASK.
//
// THIS DAEMON'S REFUSAL MAY COME BEFORE THE MOVE IS DECIDED: its queue refuses
// from the moment the move is under way, while the serving row still names this
// daemon, and the move may yet be undone. Nobody makes a daemon's own call
// again, so the move's end is waited out, whichever it is
// (Settling.AwaitMoveSettled). Undone, the call is made here once more; landed,
// the refusal stands, and where the workspace went can be read by then. A wait
// that saw no end is answered with the refusal.
func AskHere(ctx context.Context, serving Settling, ws ids.WorkspaceID, ask func() error) error {
	err := ask()
	if !movedAway(err) {
		return err
	}
	standing, unsettled := serving.AwaitMoveSettled(ctx, ws)
	if unsettled != nil {
		return errors.Join(err, unsettled)
	}
	if standing != deployapi.StandingOwned {
		return err
	}
	return ask()
}
