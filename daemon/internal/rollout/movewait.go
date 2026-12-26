package rollout

import (
	"context"
	"fmt"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/logging/clock"
)

// AwaitMoveSettled implements Controller.
//
// A MOVE ENDS IN ONE OF TWO WAYS, and the wait ends at either. One that lands
// changes the workspace's standing here. One that is undone changes no standing
// and no serving row, only the queue, which takes the workspace's requests
// again; so the queue itself is asked, and says when its answer changed.
//
// NEITHER END CAN BE MISSED: each channel is taken with the answer it goes with,
// so an end between the look and the wait has closed one of them already.
//
// A LAYOUT RESTART'S STAND-DOWN IS NOT WAITED OUT (ErrRestarting). It ends with
// this daemon, once every other workspace has stood down too, so a wait would
// hold its caller, and a notice loop every notice behind it, for work that has
// nothing to do with the call.
//
// THE BOUND IS THE ADOPTION'S. A landed move changes the standing within
// moments of its seal. An undone one may first re-attach the shim and wait for
// its facts (reclaim), so only a take-back whose shim is failing comes near it.
func (c *controller) AwaitMoveSettled(ctx context.Context, ws ids.WorkspaceID) (Standing, error) {
	limit := c.deps.AdoptionWaitBound
	bound := clock.System{}.NewTimer(limit)
	defer bound.Stop()
	lifetime := c.lifetime(ctx)
	for {
		c.mu.Lock()
		standing, moved := c.standingLocked(ws), c.standings.Changed()
		restarting := c.handover != nil && c.handover.restart
		c.unlockUnchanged()
		away, undone := c.deps.Bounces.MovedAway(ws)
		if standing != StandingOwned || !away {
			return standing, nil
		}
		if restarting {
			return standing, fmt.Errorf("rollout: await the end of the move of %q: %w", ws, ErrRestarting)
		}
		if c.onMoveWait != nil {
			c.onMoveWait()
		}
		select {
		case <-moved:
		case <-undone:
		case <-ctx.Done():
			return standing, fmt.Errorf("rollout: await the end of the move of %q: %w", ws, context.Cause(ctx))
		case <-lifetime.Done():
			return standing, fmt.Errorf("rollout: await the end of the move of %q: the daemon's lifetime ended: %w", ws, context.Cause(lifetime))
		case <-bound.C:
			err := fmt.Errorf("rollout: the move of workspace %q neither landed nor was undone within %s", ws, limit)
			c.log.Error(opTransfer, "a move a caller waited on neither landed nor was undone before the bound", dlog.Context{
				dlog.KeyWorkspaceID: string(ws), "bound": limit.String(), "error": err.Error()})
			return standing, err
		}
	}
}
