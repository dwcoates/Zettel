package rollout

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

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
	if err := c.admitClaims(logsite.Msg("this daemon is handing over itself, so the workspace an older daemon released is the newest daemon's to adopt"), fields); err != nil {
		return fmt.Errorf("rollout: adopt %q: %w", ws, err)
	}
	return nil
}

// admitClaims is admitAdoption for any work that claims workspaces, or
// releases rows, that only the newest daemon may: it records WAITING when it
// waits on this daemon's own handover. The caller ends it (endClaimed).
func (c *controller) admitClaims(waitingFor logsite.Message, fields dlog.Context) error {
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
			c.log.Log(dlog.LevelInfo, opAdopt, waitingFor, fields)
		}
		select {
		case <-changed:
		case <-lifetime.Done():
			return fmt.Errorf("the daemon's lifetime ended while it was handing over: %w", context.Cause(lifetime))
		}
	}
}

// endClaimed ends what admitClaims admitted.
func (c *controller) endClaimed() {
	c.mu.Lock()
	defer c.unlock()
	c.endClaimedLocked()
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

// followElders follows each of ELDERS to its end, when what it still served is
// taken over (takeOverEnded), and each workspace one serves that no manifest
// handed here until that daemon lets it go or ends, whatever other older
// daemon still runs.
func (c *controller) followElders(elders []string, fields dlog.Context) {
	ended := make(map[ids.InstanceID]chan struct{}, len(elders))
	for _, instance := range elders {
		elder, end := ids.InstanceID(instance), make(chan struct{})
		ended[elder] = end
		c.elderEnds.Add(1)
		inflight.Standing(func() {
			defer c.elderEnds.Done()
			if c.awaitElderEnd(elder, end) {
				c.takeOverEnded(elder, fields)
			}
		})
	}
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
	for ws, elder := range following {
		gone := ended[elder]
		inflight.Standing(func() { c.awaitElderRelease(ws, elder, gone) })
	}
}

// awaitElderEnd closes GONE once ELDER has ended, answering whether it did. A
// wait that fails is recorded, and the elder's workspaces then wait for every
// older daemon's end.
func (c *controller) awaitElderEnd(elder ids.InstanceID, gone chan<- struct{}) bool {
	lifetime := c.lifetime(context.Background())
	if err := c.deps.AwaitElders(lifetime, []string{string(elder)}); err != nil {
		if lifetime.Err() == nil {
			c.log.Error(opAdopt, "could not wait for one older daemon to end; what it served is answered as its own until every older daemon ends", dlog.WithCause(dlog.Context{"elder": string(elder)}, err))
		}
		return false
	}
	close(gone)
	return true
}

// takeOverEnded releases every serving row still naming ENDED, a daemon that
// no longer runs, and takes over what each named: a workspace being handed here
// has its waiting adoption woken by the release, and any other has the shim
// the ended daemon left running adopted and its stranded hold let go.
//
// A ROW NAMING AN ENDED DAEMON IS RELEASED AT THAT DAEMON'S END, whatever
// other older daemon still runs. Nothing else ever releases it, and only the
// last daemon's duties did, which wait for every older daemon: on 2026-12-23
// one claimed a workspace after its own handover had listed what it served,
// ended still holding four rows, and an adoption here waited on it, every call
// refused as naming a daemon "which is not running", because a third daemon
// still ran.
//
// ONLY THE NEWEST DAEMON DOES IT (admitClaims): one handing over leaves the
// rows to its successor, which follows the same daemon's end or finds it ended
// at its takeover (takeOverEarlierEnded).
func (c *controller) takeOverEnded(ended ids.InstanceID, fields dlog.Context) {
	fields = dlog.Merge(fields, dlog.Context{"ended_daemon": string(ended)})
	if err := c.admitClaims(logsite.Msg("this daemon is handing over itself, so what an ended daemon still served is the newest daemon's to take over"), fields); err != nil {
		c.log.Debug(opReleaseGone, "the daemon's lifetime ended before it could take over what an ended daemon still served", dlog.WithCause(fields, err))
		return
	}
	defer c.endClaimed()
	lifetime := c.lifetime(context.Background())
	released, err := c.deps.DB.ReleaseEndedServing(lifetime, ended)
	if err != nil {
		c.log.Error(opReleaseGone, "could not release the serving rows naming a daemon that has ended; they wait until every older daemon has ended", dlog.WithCause(fields, err))
		return
	}
	if len(released) == 0 {
		c.log.Debug(opReleaseGone, "the ended daemon left no serving row naming it", fields)
		return
	}
	c.log.Info(opReleaseGone, "released the serving rows naming a daemon that has ended", dlog.Merge(fields, wsm.ReleasedServingContext(released)))
	c.mu.Lock()
	var left []ids.WorkspaceID
	for _, r := range released {
		if !c.joining[r.Workspace] {
			delete(c.elderServed, r.Workspace)
			left = append(left, r.Workspace)
		}
	}
	c.unlock()
	var recovering sync.WaitGroup
	for _, ws := range left {
		recovering.Add(1)
		inflight.Go(func() {
			defer recovering.Done()
			c.recoverLeft(lifetime, ws, dlog.Merge(fields, dlog.Context{"workspace": string(ws)}))
		})
	}
	recovering.Wait()
	c.releaseStrandedHolds(lifetime, left, fields)
}

// recoverLeft adopts the shim an ended daemon left running for WS. A workspace
// with none is served without one: its next prompt starts it, and the last
// daemon's duties judge whether it is started before that.
//
// ONLY A RECOVERED SHIM'S ADOPTION SETTLES THE ROW HERE (sidebar carry.go).
// Any other row is still undecided: settled now, one whose session is yet to
// start would be drawn from a durable turn end as done.
func (c *controller) recoverLeft(ctx context.Context, ws ids.WorkspaceID, fields dlog.Context) {
	record, err := c.deps.DB.Workspace(ctx, ws)
	if err != nil {
		c.log.Error(opOrphans, "could not read a workspace an ended daemon still served; its shim is left running unserved", dlog.WithCause(fields, err))
		return
	}
	if c.deps.LockProbe != nil && c.orphanVerdict(record, fields) == orphanHeld {
		defer c.deps.FactsSettled(ws)
		c.recoverOrphan(ctx, ws, fields)
	}
}

// takeOverEarlierEnded takes over what a daemon that had already ended when
// this one took over still served: every instance a row names that is neither
// this daemon nor one of ELDERS, the older ones that run. No newer daemon
// runs, because a handover waits for this takeover to settle.
func (c *controller) takeOverEarlierEnded(elders []string, fields dlog.Context) {
	rows, err := c.deps.DB.ServedByOthers(c.lifetime(context.Background()), c.deps.Instance)
	if err != nil {
		c.log.Error(opReleaseGone, "could not read which serving rows name daemons that have ended; they wait until every older daemon has ended", dlog.WithCause(fields, err))
		return
	}
	taken := map[ids.InstanceID]bool{}
	for _, row := range rows {
		if taken[row.Instance] || slices.Contains(elders, string(row.Instance)) {
			continue
		}
		taken[row.Instance] = true
		c.stragglerAdoptions.Add(1)
		c.elderEnds.Add(1)
		inflight.Go(func() {
			defer c.stragglerAdoptions.Done()
			defer c.elderEnds.Done()
			c.takeOverEnded(row.Instance, fields)
		})
	}
}

// releaseStrandedHolds releases the handover holds left on WORKSPACES, all of
// them when nil, that no running daemon will release.
//
// A TRANSFER HANDS ITS HOLD TO THE DAEMON THAT READS ITS CARRY. When another
// daemon claimed the workspace first and retired that carry as stale, nobody
// was left to release the hold, and every prompt was held as waiting for a
// restart (2026-12-23, perf-switching). A restart hold this daemon did not
// take, on a workspace it or nobody serves, is such a hold; one an unfinished
// adoption here may still drain by its carry is left to that adoption.
//
// THE LEASES ARE READ BEFORE THE ROWS: a newer daemon takes a hold only on a
// workspace it has claimed, so a hold of its own reads beside its row.
func (c *controller) releaseStrandedHolds(ctx context.Context, workspaces []ids.WorkspaceID, fields dlog.Context) {
	leases, err := c.deps.DB.ForeignLeases(ctx)
	if err != nil {
		c.log.Error(opReleaseGone, "could not read the holds an ended daemon may have left; a workspace under one takes no prompt until the next boot", dlog.WithCause(fields, err))
		return
	}
	holds := map[ids.WorkspaceID]ids.LeaseID{}
	var held []ids.WorkspaceID
	c.mu.Lock()
	for _, lease := range leases {
		e, armed := c.rendezvous[lease.Workspace]
		if lease.Holder != wsm.HolderRestart || (armed && !e.adopted) ||
			(workspaces != nil && !slices.Contains(workspaces, lease.Workspace)) {
			continue
		}
		holds[lease.Workspace] = lease.ID
		held = append(held, lease.Workspace)
	}
	c.unlock()
	if len(held) == 0 {
		return
	}
	owners, err := c.deps.DB.ServingOf(ctx, held)
	if err != nil {
		c.log.Error(opReleaseGone, "could not read who serves the workspaces under a hold an ended daemon may have left; the holds stand", dlog.WithCause(fields, err))
		return
	}
	for _, ws := range held {
		if owner := owners[ws]; owner != nil && *owner != c.deps.Instance {
			continue
		}
		hold := holds[ws]
		holdFields := dlog.Merge(fields, dlog.Context{"workspace": string(ws), "lease": string(hold)})
		if err := c.deps.DrainIntake(ctx, ws, &hold); err != nil {
			c.log.Error(opReleaseGone, "could not release a hold no running daemon will release; the workspace takes no prompt until the next boot", dlog.WithCause(holdFields, err))
			continue
		}
		c.log.Info(opReleaseGone, "released a handover's hold that no running daemon would have released", holdFields)
	}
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
