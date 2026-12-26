package rollout

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"zettel/daemon/internal/ctxend"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/state/filestate"
)

// opHold is the operation the holds of the rollout slot are recorded under.
const opHold = "daemon.rollout.hold"

// HoldBound is how long a rollout waits for a held slot. The one holder is the
// compaction of the state database, which ends by itself at filestate.CompactionBound:
// the half beside it covers the looks and the connection its holder makes first,
// milliseconds each, so the bound fires only for a holder that never gives back.
const HoldBound = filestate.CompactionBound * 3 / 2

// ErrRolloutsHeld refuses a rollout that gave up its wait for the held slot: at
// HoldBound, or because this daemon ends. The wait records which.
var ErrRolloutsHeld = errors.New("rollout: gave up waiting for the held rollout slot")

// HoldRollouts implements Controller.
//
// THE HOLD IS NOT A HANDOVER, so nothing that asks whether one is in flight sees
// it: this daemon takes intake, its merge queues advance, and RollingOut answers
// false.
//
// AN ADOPTION UNDER WAY IS ONE THE COUNT HOLDS (claimedAdoptions), whoever runs
// it: a last elder that ends leaves the workspaces it never moved to this daemon's
// own adoption, long after the takeover (adoptStragglers). An entry's adopting
// mark says nothing here, since it stands for good once its adoption succeeded.
func (c *controller) HoldRollouts() (release func(), held bool) {
	c.mu.Lock()
	defer c.unlock()
	if c.held != nil || c.handover != nil || c.stillJoiningLocked() || c.claimedAdoptions > 0 {
		return nil, false
	}
	done := make(chan struct{})
	c.held = done
	return func() {
		c.mu.Lock()
		defer c.unlock()
		if c.held == done {
			c.held = nil
			close(done)
		}
	}, true
}

// lockUnheld takes c.mu with the slot held by nobody, waiting out a hold. On an
// error the lock is not taken.
//
// THE WAIT ENDS WITH THIS DAEMON, whose end also cuts the holder's work and so
// gives the slot back: a rollout that took it then would start a successor from a
// daemon that is exiting.
func (c *controller) lockUnheld(ctx context.Context) error {
	life := c.lifetime(ctx)
	ctx, release := ctxend.WithLife(ctx, life)
	defer release()
	var bound <-chan time.Time
	for {
		c.mu.Lock()
		held := c.held
		if held == nil {
			return nil
		}
		c.unlock()
		if bound == nil {
			bound = c.deps.Clock.After(HoldBound)
			c.log.Info(opHold, "a rollout waits for the slot, which work on the state database holds", dlog.Context{"bound_ms": HoldBound.Milliseconds()})
		}
		select {
		case <-held:
		case <-ctx.Done():
		case <-bound:
			c.log.Error(opHold, "the rollout slot was not given back in time; the rollout is refused",
				dlog.WithCause(dlog.Context{"bound_ms": HoldBound.Milliseconds()}, ErrRolloutsHeld))
			return ErrRolloutsHeld
		}
		// THE LIFETIME ITSELF IS ASKED: its end reaches ctx on another goroutine,
		// which the slot's return can outrun.
		if err := cmp.Or(life.Err(), ctx.Err()); err != nil {
			err = fmt.Errorf("%w: %w", ErrRolloutsHeld, err)
			c.log.Info(opHold, "the daemon ended while a rollout waited for the slot; the rollout is refused", dlog.WithCause(nil, err))
			return err
		}
	}
}
