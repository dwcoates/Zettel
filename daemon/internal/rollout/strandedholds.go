package rollout

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/state/sessionstate"
)

// A RESTART HOLD IS THE SERVING DAEMON'S. A handover takes one on the workspace
// it moves, and the daemon that adopts it releases it by the identity the carry
// names. The row and the hold move apart, though, and a workspace whose row
// moved without its hold held every prompt for a restart nobody ran:
//
//   - Two daemons waited on one handover, and the one its carry was not written
//     for claimed the workspace. It retired the carry as another daemon's and
//     drained nothing (2026-12-23 22:47, reuse-planning-cost and
//     perf-switching).
//   - The next move of such a workspace took no hold, because one stood, so its
//     carry named none and the next daemon left the old one standing too.
//   - A bring-up claimed the row from a daemon that had ended, and never looked
//     at the hold (2026-12-24 01:19). The relaunch it asked for then failed on
//     "lease already held by restart".
//
// SO EVERY WAY A WORKSPACE BECOMES THIS DAEMON'S LOOKS FOR A HOLD LEFT ON IT:
// an adoption whose carry names none (drainAdopted), the takeover, whatever
// older daemons run (settleTakeover), a registration (ServingClaimed), a shim
// attached here (ShimReported), a daemon ending or letting a workspace go
// (takeOverEnded, awaitElderRelease), and a relaunch refused by one
// (takeRestartHold). The state database decides whether a hold is one, in the
// transaction that releases it (wsm.ReleaseStrandedHold): never this daemon's
// own, and never one on a workspace another daemon serves.

// holdsOf selects the workspaces whose stranded holds are released: every one
// when only is nil, and one no daemon serves when gone proves that the daemons
// which could be handing such a workspace over have ended: the last daemon's
// proof, or that of the ended daemon the row named (takeOverEnded).
type holdsOf struct {
	only []ids.WorkspaceID
	gone lastdaemon.Departed
}

// releaseStrandedHolds releases the restart holds left on the workspaces OF
// selects. One an unfinished adoption here may still drain by its carry is left
// to that adoption.
//
// THE LEASES ARE READ BEFORE THE ROWS, AND THE ROWS BEFORE THE ADOPTIONS. A
// hold read on a workspace this daemon already serves came with the row, so the
// adoption bringing it, if there is one, is armed by the time it is looked for.
func (c *controller) releaseStrandedHolds(ctx context.Context, of holdsOf, fields dlog.Context) {
	if of.gone != nil && !c.proven(of.gone, fields) {
		return
	}
	leases, err := c.deps.DB.ForeignLeases(ctx)
	if err != nil {
		c.log.Error(opReleaseGone, "could not read the holds other daemons may have left; a workspace under one takes no prompt until it is restarted or the next takeover", dlog.WithCause(fields, err))
		return
	}
	leases = slices.DeleteFunc(leases, func(l sessionstate.Lease) bool {
		return l.Holder != sessionstate.HolderRestart || (of.only != nil && !slices.Contains(of.only, l.Workspace))
	})
	if len(leases) == 0 {
		return
	}
	held := make([]ids.WorkspaceID, 0, len(leases))
	for _, lease := range leases {
		held = append(held, lease.Workspace)
	}
	owners, err := c.deps.DB.ServingOf(ctx, held)
	if err != nil {
		c.log.Error(opReleaseGone, "could not read who serves the workspaces under a hold another daemon may have left; the holds stand", dlog.WithCause(fields, err))
		return
	}
	for _, lease := range leases {
		owner := owners[lease.Workspace]
		if (owner == nil && of.gone == nil) || (owner != nil && *owner != c.deps.Instance) || c.holdIsAwaited(lease.Workspace, lease.ID, fields) {
			continue
		}
		// A failure is recorded by the release, and the other holds are not its.
		_, _ = c.releaseStrandedHold(ctx, lease.Workspace, lease.ID, of.gone, fields)
	}
}

// ServingClaimed implements Controller. The release is owed once the claim
// stands, so a caller that left does not cut it.
func (c *controller) ServingClaimed(ctx context.Context, ws ids.WorkspaceID) {
	c.releaseStrandedHolds(context.WithoutCancel(ctx), holdsOf{only: []ids.WorkspaceID{ws}}, dlog.Context{"found_at": "registration"})
}

// holdIsAwaited reports whether HOLD on WS is still somebody's to release: an
// older daemon's this one still answers for as serving WS, or an adoption's
// here, which is running, or will run again and drain it by its carry.
//
// AN ADOPTION THAT WILL NEVER DRAIN IT AWAITS NOTHING. One that fails on every
// attempt stays unfinished for good while the workspace is served here, so an
// unfinished adoption alone kept the hold for good too.
func (c *controller) holdIsAwaited(ws ids.WorkspaceID, hold ids.LeaseID, fields dlog.Context) bool {
	c.mu.Lock()
	_, elders := c.elderServed[ws]
	e, armed := c.rendezvous[ws]
	unfinished := armed && !e.adopted && !e.servedHere
	running := unfinished && e.adopting
	var outgoing ids.InstanceID
	if unfinished {
		outgoing = e.outgoing
	}
	c.unlock()
	if elders || running {
		return true
	}
	if !unfinished {
		return false
	}
	carry, found, err := c.readCarry(ws)
	if err != nil {
		// THE ADOPTION FAILS ON THE SAME READ, before it drains anything.
		c.log.Error(opReleaseGone, "could not read the carry of an unfinished adoption; a hold left on its workspace is judged without it",
			dlog.WithCause(dlog.Merge(fields, dlog.Context{dlog.KeyWorkspaceID: string(ws), "lease": string(hold)}), err))
		return false
	}
	if !found {
		return false
	}
	from, err := c.carryIsFrom(ws, carry, outgoing)
	if err != nil {
		c.log.Error(opReleaseGone, "could not read who was taking up the carry of an unfinished adoption; a hold left on its workspace is judged without it",
			dlog.WithCause(dlog.Merge(fields, dlog.Context{dlog.KeyWorkspaceID: string(ws), "lease": string(hold)}), err))
		return false
	}
	return from && (carry.Hold == nil || *carry.Hold == hold)
}

// releaseStrandedHold releases HOLD on WS when the state database judges it
// stranded, answering whether it did, and tells the queue and the composer.
func (c *controller) releaseStrandedHold(ctx context.Context, ws ids.WorkspaceID, hold ids.LeaseID, gone lastdaemon.Departed, fields dlog.Context) (bool, error) {
	fields = dlog.Merge(fields, dlog.Context{dlog.KeyWorkspaceID: string(ws), "lease": string(hold)})
	released, err := c.deps.DB.ReleaseStrandedHold(ctx, hold, c.deps.Instance, gone)
	if err != nil {
		c.log.Error(opReleaseGone, "could not release a hold no running daemon will release; the workspace takes no prompt until it is restarted or the next takeover", dlog.WithCause(fields, err))
		return false, fmt.Errorf("rollout: release the stranded hold %s of %q: %w", hold, ws, err)
	}
	if !released {
		return false, nil
	}
	c.deps.LeaseChanged(ws)
	c.publishHost(ws)
	c.log.Info(opReleaseGone, "released a restart hold that no running daemon would have released", fields)
	return true, nil
}

// holdToDrain answers the hold an adoption of WS from OUTGOING drains by CARRY:
// the one it names, or none when a daemon that died taking the carry up had
// drained that one already.
//
// THE TAKER DRAINS THE HOLD BEFORE IT RETIRES THE CARRY, so one that dies
// between the two leaves a carry naming a hold that is gone (merge gate
// 2026-12-26, TestABootBesideALivingDaemonLeavesWhatItHoldsUntilItEnds). The
// drain was made; what is left is the rest of the adoption. This is read with
// the row claimed and the adoption running, so nobody else releases the hold
// between the read and the drain (holdIsAwaited). A carry OUTGOING wrote itself
// had no taker before this daemon, and its missing hold stays an error.
func (c *controller) holdToDrain(ctx context.Context, ws ids.WorkspaceID, carry Carry, outgoing ids.InstanceID, fields dlog.Context) (*ids.LeaseID, error) {
	if carry.Daemon == outgoing || carry.Hold == nil || *carry.Hold == "" {
		return carry.Hold, nil
	}
	fields = dlog.Merge(fields, dlog.Context{"lease": string(*carry.Hold), "carry_daemon": string(carry.Daemon)})
	lease, held, err := c.deps.DB.Lease(ctx, ws)
	if err != nil {
		c.log.Error(opAdopt, "could not read whether the hold a dead daemon was draining still stands; the carry that names it is kept for the retry", dlog.WithCause(fields, err))
		return nil, fmt.Errorf("rollout: adopt %q: read whether the hold %s still stands: %w", ws, *carry.Hold, err)
	}
	if held && lease.ID == *carry.Hold {
		return carry.Hold, nil
	}
	c.log.Info(opAdopt, "the daemon that died taking up the carry had already drained the hold it names; the adoption goes on without it", fields)
	none := ids.LeaseID("")
	return &none, nil
}

// drainAdopted drains the hold an adoption of WS brings: the one its carry
// names, or, when it names none, a restart hold an earlier daemon left. The
// claim is won, so the workspace is this daemon's, and no carry will ever name
// that hold.
func (c *controller) drainAdopted(ctx context.Context, ws ids.WorkspaceID, hold *ids.LeaseID, fields dlog.Context) error {
	if err := c.deps.DrainIntake(ctx, ws, hold); err != nil {
		return err
	}
	if hold == nil || *hold != "" {
		return nil
	}
	lease, held, err := c.deps.DB.Lease(ctx, ws)
	if err != nil {
		return fmt.Errorf("rollout: read the hold left on %q: %w", ws, err)
	}
	if !held || lease.Holder != sessionstate.HolderRestart {
		return nil
	}
	_, err = c.releaseStrandedHold(ctx, ws, lease.ID, nil, fields)
	return err
}

// takeRestartHold takes a relaunch's restart hold on WS. One another daemon
// left there is released and the take made again: a hold nobody running owns
// refuses no restart.
//
// THE TAKE IS MADE AGAIN WHETHER OR NOT THIS CALL RELEASED IT. A takeover and a
// shim's attach release such holds too, beside the relaunches they start, so
// the hold that refused the take may be gone by the time it is judged. Only the
// same hold refusing twice stands, which ends the loop.
func (c *controller) takeRestartHold(ctx context.Context, ws ids.WorkspaceID, fields dlog.Context) (sessionstate.Lease, error) {
	var judged ids.LeaseID
	for {
		taken, err := c.deps.DB.AcquireLease(ctx, ws, sessionstate.HolderRestart, sessionstate.PolicyHold)
		var held *sessionstate.LeaseHeldError
		if !errors.As(err, &held) || held.Holder != sessionstate.HolderRestart || held.Lease == judged || c.holdIsAwaited(ws, held.Lease, fields) {
			return taken, err
		}
		judged = held.Lease
		if _, releaseErr := c.releaseStrandedHold(ctx, ws, held.Lease, nil, fields); releaseErr != nil {
			return sessionstate.Lease{}, errors.Join(err, releaseErr)
		}
	}
}
