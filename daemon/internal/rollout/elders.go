package rollout

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/wsm"
	"zettel/logging/logsite"
)

// SEVERAL DAEMONS RUN AT ONCE when a deploy lands while an older daemon still
// serves what is busy on it (docs/investigations/
// 2026-11-16-several-daemons-plan.md). The oldest moves each workspace
// straight to the newest, so two things hold here:
//
//   - A daemon that hands over adopts nothing more (sealAdoptions). Its
//     adoptions from the older daemon are still waiting on that daemon's
//     releases, and each release now is meant for the newest.
//   - A daemon that takes over learns which workspaces an older daemon still
//     serves (readElderServed). Its predecessor's manifest names only what the
//     predecessor served, and a workspace in no manifest read as this daemon's
//     own: a prompt for one was parked here, and failed to bring its session
//     up, instead of going to the daemon running it (2026-12-24T03:30, 6
//     prompts across 6 workspaces).

// claimable reports whether an adoption of the entry's workspace may be
// claimed: nobody has adopted or claimed it, and it is not this daemon's own
// announcement's (servedHere). The carry follower of a daemon that still had
// an older one claimed those too, and adopted 88 workspaces from itself every
// two seconds until it exited (2026-12-24T03:30).
func (e *entry) claimable() bool {
	return !e.servedHere && !e.adopted && !e.adoptionClaimed
}

// takeFrom makes OWNER the daemon WS's unfinished adoption takes it from,
// answering whether that changed.
func (c *controller) takeFrom(ws ids.WorkspaceID, owner ids.InstanceID) bool {
	c.mu.Lock()
	defer c.unlock()
	return c.takeFromLocked(ws, owner)
}

// takeFromLocked is takeFrom under the held lock.
func (c *controller) takeFromLocked(ws ids.WorkspaceID, owner ids.InstanceID) bool {
	e, armed := c.rendezvous[ws]
	if !armed || e.adopted || e.servedHere || e.outgoing == owner {
		return false
	}
	e.outgoing = owner
	return true
}

// admitAdoption admits one adoption of WS to claim it, counting it until the
// workspace is owned here (endClaimedLocked). While this daemon's own handover
// has sealed its adoptions it waits: the workspace is the newest daemon's to
// adopt, and only an abandoned handover admits it here again. The daemon's
// lifetime ending ends the wait.
//
// THE COUNT AND THE SEAL ARE TAKEN UNDER ONE LOCK, so every adoption is either
// counted before the seal, which waits for it (sealAdoptions), or claims
// nothing.
func (c *controller) admitAdoption(ws ids.WorkspaceID, fields dlog.Context) error {
	lifetime := c.lifetime(context.Background())
	for waiting := false; ; waiting = true {
		c.mu.Lock()
		if c.handover == nil || !c.handover.sealed {
			c.beginClaimedLocked()
			c.unlock()
			return nil
		}
		changed := c.standings.Changed()
		c.unlock()
		if !waiting {
			c.log.Info(opAdopt, "this daemon is handing over itself, so the workspace an older daemon released is the newest daemon's to adopt", fields)
		}
		select {
		case <-changed:
		case <-lifetime.Done():
			return fmt.Errorf("rollout: adopt %q: the daemon's lifetime ended while it was handing over: %w", ws, context.Cause(lifetime))
		}
	}
}

// sealAdoptions stops this daemon taking workspaces from an older one, for the
// handover holding SLOT, and waits for every adoption already admitted to own
// its workspace or fail, so the served set listed next holds each workspace
// this daemon will ever serve. An abandoned handover lifts the seal with its
// slot.
func (c *controller) sealAdoptions(ctx context.Context, slot *handoverSlot, fields dlog.Context) error {
	c.mu.Lock()
	slot.sealed = true
	admitted, idle := c.claimedAdoptions, c.claimedIdle
	c.unlock()
	if admitted == 0 {
		return nil
	}
	c.log.Info(opHandover, "waiting for the adoptions under way to finish before listing what this daemon serves",
		dlog.Merge(fields, dlog.Context{"admitted_adoptions": admitted}))
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		c.log.Info(opHandover, "the handover's caller left while adoptions were still finishing", dlog.WithCause(fields, ctx.Err()))
		return fmt.Errorf("rollout: handover: await the adoptions under way: %w", ctx.Err())
	}
}

// readElderServed answers the workspaces whose serving row names one of
// ELDERS, each with the elder. A read that fails is recorded, and the
// takeover goes on knowing of none.
func (c *controller) readElderServed(elders []string, fields dlog.Context) map[ids.WorkspaceID]ids.InstanceID {
	if len(elders) == 0 {
		return nil
	}
	served, err := c.elderServedRows(c.lifetime(context.Background()), elders)
	if err != nil {
		c.log.Error(opAdopt, "could not read which workspaces the older daemons still serve; a call for one that no manifest named is answered here", dlog.WithCause(dlog.Merge(fields, dlog.Context{"elders": elders}), err))
		return nil
	}
	return served
}

// elderServedRows is readElderServed's read of the state database.
func (c *controller) elderServedRows(ctx context.Context, elders []string) (map[ids.WorkspaceID]ids.InstanceID, error) {
	all, err := c.deps.DB.ListWorkspaces(ctx)
	if err != nil {
		return nil, fmt.Errorf("rollout: list the workspaces: %w", err)
	}
	workspaces := make([]ids.WorkspaceID, 0, len(all))
	for _, ws := range all {
		workspaces = append(workspaces, ws.ID)
	}
	owners, err := c.deps.DB.ServingOf(ctx, workspaces)
	if err != nil {
		return nil, fmt.Errorf("rollout: read who serves the workspaces: %w", err)
	}
	served := map[ids.WorkspaceID]ids.InstanceID{}
	for ws, owner := range owners {
		if owner != nil && slices.Contains(elders, string(*owner)) {
			served[ws] = *owner
		}
	}
	return served, nil
}

// holdElderServedLocked records SERVED, less what a manifest handed here,
// which its own rendezvous governs. The caller holds c.mu.
func (c *controller) holdElderServedLocked(served map[ids.WorkspaceID]ids.InstanceID) {
	c.elderServed = make(map[ids.WorkspaceID]ids.InstanceID, len(served))
	for ws, elder := range served {
		if !c.joining[ws] {
			c.elderServed[ws] = elder
		}
	}
}

// followElderServed follows each workspace an older daemon serves until that
// daemon lets it go or ends, whatever other older daemon still runs.
func (c *controller) followElderServed(fields dlog.Context) {
	c.mu.Lock()
	following := make(map[ids.WorkspaceID]ids.InstanceID, len(c.elderServed))
	for ws, elder := range c.elderServed {
		following[ws] = elder
	}
	c.unlock()
	if len(following) == 0 {
		return
	}
	c.log.Info(opAdopt, "older daemons still serve workspaces no manifest handed here; a call for one goes to the daemon serving it",
		dlog.Merge(fields, dlog.Context{"workspaces": len(following)}))
	c.mirrorOwnershipChanged()
	ended := map[ids.InstanceID]chan struct{}{}
	for ws, elder := range following {
		if ended[elder] == nil {
			end := make(chan struct{})
			ended[elder] = end
			inflight.Standing(func() { c.awaitElderEnd(elder, end) })
		}
		gone := ended[elder]
		inflight.Standing(func() { c.awaitElderRelease(ws, elder, gone) })
	}
}

// awaitElderEnd closes GONE once ELDER has ended. A wait that fails is
// recorded, and the elder's workspaces then wait for every older daemon's end.
func (c *controller) awaitElderEnd(elder ids.InstanceID, gone chan<- struct{}) {
	lifetime := c.lifetime(context.Background())
	if err := c.deps.AwaitElders(lifetime, []string{string(elder)}); err != nil {
		if lifetime.Err() == nil {
			c.log.Error(opAdopt, "could not wait for one older daemon to end; what it served is answered as its own until every older daemon ends", dlog.WithCause(dlog.Context{"elder": string(elder)}, err))
		}
		return
	}
	close(gone)
}

// awaitElderRelease waits until ELDER no longer serves WS and then stops
// answering for it as the elder's. An elder moving WS here announces the move
// before it releases the row (AcceptHanded), so WS is then governed by its
// rendezvous; one the elder closed, let go otherwise, or ended still serving
// (GONE closes) is this daemon's.
func (c *controller) awaitElderRelease(ws ids.WorkspaceID, elder ids.InstanceID, gone <-chan struct{}) {
	fields := dlog.Context{"workspace": string(ws), "elder": string(elder)}
	lifetime := c.lifetime(context.Background())
	waiter, stop := c.serving.watch(ws)
	defer stop()
	reads := waiter.reads
	for released := false; !released; {
		select {
		case <-lifetime.Done():
			return
		case <-c.eldersGoneSignal():
			released = true
		case <-gone:
			released = true
		case read := <-reads:
			switch {
			case errors.Is(read.err, wsm.ErrNotFound):
				released = true
			case read.err != nil && lifetime.Err() != nil:
				return
			case read.err != nil:
				c.log.Error(opAdopt, "could not follow who serves an older daemon's workspace; it is answered as that daemon's until every older daemon ends", dlog.WithCause(fields, read.err))
				if read.watchFailed {
					// The watch answers nothing more, so the elder's end does.
					reads = nil
				}
			default:
				released = read.owner == nil || *read.owner != elder
			}
		}
	}
	c.mu.Lock()
	delete(c.elderServed, ws)
	handed := c.joining[ws]
	c.unlock()
	c.log.Info(opAdopt, "the older daemon no longer serves the workspace", dlog.Merge(fields, dlog.Context{"handed_here": handed}))
	c.mirrorOwnershipChanged()
	if !handed {
		// ITS MERGES ARE THIS DAEMON'S FROM HERE: no adoption brings them, and
		// the takeover's review left them to the older daemon.
		c.reviewQueues(logsite.Msg("the merge queues could not be read again once an older daemon let a workspace go; its merges wait for the next boot or handover"), fields)
		c.deps.Merges.ServingWidened(lifetime)
	}
}

// servedByOlder reports whether an older daemon may still serve WS, whether or
// not this daemon is handing over: the rows the roster mirror draws. A daemon
// between the oldest and the newest goes on drawing the oldest's rows, which
// the newest reads from it.
func (c *controller) servedByOlder(ws ids.WorkspaceID) bool {
	c.mu.Lock()
	defer c.unlock()
	return !c.owned[ws] && !c.created[ws] && c.unadoptedLocked(ws)
}
