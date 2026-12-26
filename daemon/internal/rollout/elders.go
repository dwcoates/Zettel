package rollout

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/hostshortage"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/sessionstate"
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
		// admitClaims fails only when the daemon's lifetime ends.
		return fmt.Errorf("rollout: adopt %q: wait out this daemon's own handover: %w: %w", ws, errAdoptionCutShort, err)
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
		if c.tryAdmitClaimsLocked() {
			c.unlock()
			return nil
		}
		changed := c.standings.Changed()
		c.unlockUnchanged()
		if !waiting {
			c.log.Log(dlog.LevelInfo, opAdopt, waitingFor, fields)
		}
		if c.onAdoptionWait != nil {
			c.onAdoptionWait()
		}
		select {
		case <-changed:
		case <-lifetime.Done():
			return fmt.Errorf("the daemon's lifetime ended while it was handing over: %w", context.Cause(lifetime))
		}
	}
}

// tryAdmitClaims is admitClaims for a caller that must not wait: it answers
// false, having admitted nothing, while this daemon's own handover has sealed its
// adoptions.
func (c *controller) tryAdmitClaims() bool {
	c.mu.Lock()
	defer c.unlock()
	return c.tryAdmitClaimsLocked()
}

// tryAdmitClaimsLocked is tryAdmitClaims under the held lock.
func (c *controller) tryAdmitClaimsLocked() bool {
	if c.handover != nil && c.handover.sealed {
		return false
	}
	c.beginClaimedLocked()
	return true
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

// proven reports whether PROOF is one at all, and records a zero value: handed
// one, a caller skipped its look, and nothing it covers may be touched.
func (c *controller) proven(proof lastdaemon.Departed, fields dlog.Context) bool {
	if proof.Proven() {
		return true
	}
	c.log.Error(opAdopt, "refused to touch what another daemon may hold, with no proof that it has ended", dlog.WithCause(fields, lastdaemon.ErrUnproven))
	return false
}

// knownElders answers every daemon that may still run beside this one: each the
// look FOUND running and, when it could not read every life lock, each daemon a
// serving row names that is not proven to have ended. It answers false when
// those rows cannot be read either.
func (c *controller) knownElders(found lastdaemon.Found, fields dlog.Context) ([]string, bool) {
	elders := found.Living()
	if found.Err() == nil {
		return elders, true
	}
	rows, err := c.deps.DB.ServedByOthers(c.lifetime(context.Background()), c.deps.Instance)
	if err != nil {
		c.log.Error(opAdopt, "could not read which daemons the serving rows name; a call for a workspace one of them serves is answered here", dlog.WithCause(fields, err))
		return elders, false
	}
	for _, row := range rows {
		instance := string(row.Instance)
		if slices.Contains(elders, instance) {
			continue
		}
		if _, err := c.deps.LastDaemon.Ended(instance); err != nil {
			elders = append(elders, instance)
		}
	}
	return elders, true
}

// readElderServed answers the workspaces whose serving row names one of
// ELDERS, each with the elder. A read that fails is recorded and answers false:
// the takeover goes on knowing of none, and takes up the merges of none it
// cannot tell apart (servedUnknown).
func (c *controller) readElderServed(elders []string, fields dlog.Context) (map[ids.WorkspaceID]ids.InstanceID, bool) {
	if len(elders) == 0 {
		return nil, true
	}
	served, err := c.elderServedRows(c.lifetime(context.Background()), elders)
	if err != nil {
		c.log.Error(opAdopt, "could not read which workspaces the older daemons still serve; a call for one that no manifest named is answered here", dlog.WithCause(dlog.Merge(fields, dlog.Context{"elders": elders}), err))
		return nil, false
	}
	return served, true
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
//
// ONE AN ELDER ENDED STILL SERVING IS ANSWERED HERE ONLY ONCE IT IS TAKEN OVER:
// its followers hear of the elder's end after takeOverEnded, so a call meanwhile
// waits for the running shim's adoption instead of reviving the workspace.
func (c *controller) followElders(elders []string, fields dlog.Context) {
	ended := make(map[ids.InstanceID]chan struct{}, len(elders))
	for _, instance := range elders {
		elder, end := ids.InstanceID(instance), make(chan struct{})
		ended[elder] = end
		c.elderEnds.Add(1)
		inflight.Standing(func() {
			defer c.elderEnds.Done()
			if ended, ok := c.awaitElderEnd(elder); ok {
				c.takeOverEnded(ended, fields)
				close(end)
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

// awaitElderEnd waits until ELDER has ended, answering the proof and whether it
// did. A wait that fails is recorded, and the elder's workspaces then wait for
// every older daemon's end.
//
// WHAT IT STILL SERVED IS MARKED RECOVERING HERE, before its rows are released
// (takeOverEnded): whoever follows one of them (awaitElderRelease) then never
// takes that release for the elder's own, and no review of the queues resumes
// its merge before its session's shim is adopted.
func (c *controller) awaitElderEnd(elder ids.InstanceID) (lastdaemon.Ended, bool) {
	lifetime := c.lifetime(context.Background())
	var ended lastdaemon.Ended
	if err := hostshortage.Do(lifetime, c.deps.Clock, c.log, opAdopt, "the wait for an older daemon to end", func() (err error) {
		ended, err = c.deps.LastDaemon.AwaitEnded(lifetime, string(elder))
		return err
	}); err != nil {
		if lifetime.Err() == nil {
			c.log.Error(opAdopt, "could not wait for one older daemon to end; what it served is answered as its own until every older daemon ends", dlog.WithCause(dlog.Context{"elder": string(elder)}, err))
		}
		return lastdaemon.Ended{}, false
	}
	c.mu.Lock()
	for ws, owner := range c.elderServed {
		if owner == elder {
			c.markRecoveringLocked(ws, elder)
		}
	}
	c.unlock()
	return ended, true
}

// markRecoveringLocked leaves WS's merges to the recovery of what ENDED, the
// daemon that served it, left (takeOverEnded). A workspace being handed here is
// its adoption's. The caller holds c.mu.
func (c *controller) markRecoveringLocked(ws ids.WorkspaceID, ended ids.InstanceID) {
	if c.joining[ws] {
		return
	}
	if c.recovering == nil {
		c.recovering = map[ids.WorkspaceID]ids.InstanceID{}
	}
	c.recovering[ws] = ended
}

// recoveringFrom answers the workspaces whose merges wait on the recovery of
// what ENDED left.
func (c *controller) recoveringFrom(ended ids.InstanceID) []ids.WorkspaceID {
	c.mu.Lock()
	defer c.unlock()
	var marked []ids.WorkspaceID
	for ws, instance := range c.recovering {
		if instance == ended {
			marked = append(marked, ws)
		}
	}
	return marked
}

// endRecovering clears WS's mark, once its merges are handed (handMerges).
func (c *controller) endRecovering(ws ids.WorkspaceID) {
	c.mu.Lock()
	defer c.unlock()
	delete(c.recovering, ws)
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
//
// THE MERGES OF WHAT IT SERVED ARE TAKEN ONCE ITS SHIMS ARE, never before: a
// merge resumed with no session here to await returned to line while its turn
// still ran (adoptionHandsMerges). Rows that could not be released leave them
// marked, for the review below too, until every older daemon has ended
// (afterElders).
func (c *controller) takeOverEnded(ended lastdaemon.Ended, fields dlog.Context) {
	gone := ids.InstanceID(ended.Instance())
	fields = dlog.Merge(fields, dlog.Context{"ended_daemon": ended.Instance()})
	if err := c.admitClaims(logsite.Msg("this daemon is handing over itself, so what an ended daemon still served is the newest daemon's to take over"), fields); err != nil {
		c.log.Debug(opReleaseGone, "the daemon's lifetime ended before it could take over what an ended daemon still served", dlog.WithCause(fields, err))
		return
	}
	defer c.endClaimed()
	// EVERY MERGE QUEUE IS OFFERED AGAIN, whatever the ended daemon still
	// served: it held a queue's kernel lock for as long as a merge of its own
	// ran, and an admission refused meanwhile (merge.holdToAdmit) is asked
	// again by nothing else. Its end is what gives the lock back for certain.
	defer c.reviewQueues(logsite.Msg("the merge queues could not be read again once an older daemon ended; a queue whose lock it held waits for its next change"), fields)
	lifetime := c.lifetime(context.Background())
	released, err := c.deps.DB.ReleaseEndedServing(lifetime, ended)
	if err != nil {
		c.log.Error(opReleaseGone, "could not release the serving rows naming a daemon that has ended; they wait until every older daemon has ended", dlog.WithCause(fields, err))
		return
	}
	defer c.handRecovered(lifetime, gone, fields)
	if len(released) == 0 {
		c.log.Debug(opReleaseGone, "the ended daemon left no serving row naming it", fields)
		return
	}
	c.log.Info(opReleaseGone, "released the serving rows naming a daemon that has ended", dlog.Merge(fields, sessionstate.ReleasedServingContext(released)))
	c.mu.Lock()
	var left []ids.WorkspaceID
	for _, r := range released {
		if !c.joining[r.Workspace] {
			left = append(left, r.Workspace)
		}
	}
	c.unlock()
	var adopting sync.WaitGroup
	for _, ws := range left {
		adopting.Add(1)
		inflight.Go(func() {
			defer adopting.Done()
			c.recoverLeft(lifetime, ended, ws, dlog.Merge(fields, dlog.Context{dlog.KeyWorkspaceID: string(ws)}))
		})
	}
	adopting.Wait()
	c.releaseLeasesLeftBy(lifetime, ended, left, fields)
}

// endEveryRecovering clears every mark left: the adoption of what each ended
// daemon left, tried again by the last daemon's duties, is over.
func (c *controller) endEveryRecovering() {
	c.mu.Lock()
	defer c.unlock()
	clear(c.recovering)
}

// handRecovered takes the merges the recovery of what ENDED left held back, once
// that recovery is over.
//
// EACH MARK STANDS UNTIL ITS WORKSPACE'S MERGES ARE HANDED. Cleared before, it
// left a moment in which a queue review running beside this one read the merges
// as nobody's to hand and took them up too.
func (c *controller) handRecovered(ctx context.Context, ended ids.InstanceID, fields dlog.Context) {
	recovered := c.recoveringFrom(ended)
	if len(recovered) == 0 {
		return
	}
	for _, ws := range recovered {
		c.handMerges(ctx, ws, dlog.Merge(fields, dlog.Context{dlog.KeyWorkspaceID: string(ws)}))
		c.endRecovering(ws)
	}
	c.log.Info(opReleaseGone, "took the merges of what a daemon that has ended still served, once its shims were adopted", dlog.Merge(fields, dlog.Context{"workspaces": ids.Strings(recovered)}))
}

// recoverLeft adopts the shim ENDED, a daemon that no longer runs, left running
// for WS. A workspace with none is served without one: its next prompt starts it,
// and the last daemon's duties judge whether it is started before that.
//
// THE WORKSPACE IS ANSWERED AS THIS DAEMON'S ONLY ONCE THAT IS DONE, whatever
// came of it: a call that arrives meanwhile waits for the adoption
// (AwaitAdopted), and the ended daemon can answer for it no more. The shim is
// judged against the installed build after that, because a relaunch acts only
// on a workspace served here.
//
// ONLY A RECOVERED SHIM'S ADOPTION SETTLES THE ROW HERE (sidebar carry.go).
// Any other row is still undecided: settled now, one whose session is yet to
// start would be drawn from a durable turn end as done.
//
// A MOVE IT WAS IN THE MIDDLE OF IS FINISHED FIRST, so the shim is looked for
// where the workspace is.
func (c *controller) recoverLeft(ctx context.Context, ended lastdaemon.Ended, ws ids.WorkspaceID, fields dlog.Context) {
	servedHere := sync.OnceFunc(func() {
		c.mu.Lock()
		delete(c.elderServed, ws)
		c.unlock()
		c.mirrorOwnershipChanged()
	})
	defer servedHere()
	c.finishInterruptedMoveOf(ctx, ended, ws, fields)
	record, err := c.deps.DB.Workspace(ctx, ws)
	if err != nil {
		c.log.Error(opOrphans, "could not read a workspace an ended daemon still served; its shim is left running unserved", dlog.WithCause(fields, err))
		return
	}
	if c.deps.LockProbe == nil || c.orphanVerdict(record, fields) != orphanHeld {
		return
	}
	defer c.deps.FactsSettled(ws)
	if c.adoptOrphan(ctx, ended, ws, fields) {
		servedHere()
		c.judgeOrphan(ctx, ws, fields)
	}
}

// takeOverEarlierEnded takes over what a daemon that had already ended when
// this one took over still served: every instance a row names that is neither
// this daemon nor one of ELDERS, the older ones that may run, and is proven to
// have ended. No newer daemon runs, because a handover waits for this takeover
// to settle.
func (c *controller) takeOverEarlierEnded(elders []string, fields dlog.Context) {
	rows, err := c.deps.DB.ServedByOthers(c.lifetime(context.Background()), c.deps.Instance)
	if err != nil {
		c.log.Error(opReleaseGone, "could not read which serving rows name daemons that have ended; they wait until every older daemon has ended", dlog.WithCause(fields, err))
		return
	}
	served := map[ids.InstanceID][]ids.WorkspaceID{}
	for _, row := range rows {
		if !slices.Contains(elders, string(row.Instance)) {
			served[row.Instance] = append(served[row.Instance], row.Workspace)
		}
	}
	for instance, workspaces := range served {
		ended, err := c.deps.LastDaemon.Ended(string(instance))
		if err != nil {
			c.log.Error(opReleaseGone, "a daemon a serving row names is not proven to have ended; its rows wait until every older daemon has ended", dlog.WithCause(dlog.Merge(fields, dlog.Context{"instance": string(instance)}), err))
			continue
		}
		c.mu.Lock()
		for _, ws := range workspaces {
			c.markRecoveringLocked(ws, instance)
		}
		c.unlock()
		c.stragglerAdoptions.Add(1)
		c.elderEnds.Add(1)
		inflight.Go(func() {
			defer c.stragglerAdoptions.Done()
			defer c.elderEnds.Done()
			c.takeOverEnded(ended, fields)
		})
	}
}

// awaitElderRelease waits until ELDER no longer serves WS and then stops
// answering for it as the elder's. An elder moving WS here announces the move
// before it releases the row (AcceptHanded), so WS is then governed by its
// rendezvous; one the elder closed or let go otherwise is this daemon's. One the
// elder ENDED still serving is this daemon's once its shim has been taken over
// (GONE closes): the takeover releases the row first, and that release is not
// the elder's (recovering).
func (c *controller) awaitElderRelease(ws ids.WorkspaceID, elder ids.InstanceID, gone <-chan struct{}) {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "elder": string(elder)}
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
			case errors.Is(read.err, state.ErrNotFound):
				released = true
			case read.lifetimeEnded:
				return
			case read.err != nil:
				c.log.Error(opAdopt, "could not follow who serves an older daemon's workspace; it is answered as that daemon's until every older daemon ends", dlog.WithCause(fields, read.err))
				if read.watchFailed {
					// The watch answers nothing more, so the elder's end does.
					reads = nil
				}
			case read.owner == nil:
				c.mu.Lock()
				released = c.recovering[ws] != elder
				c.unlock()
			default:
				released = *read.owner != elder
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
		c.releaseStrandedHolds(lifetime, holdsOf{only: []ids.WorkspaceID{ws}}, fields)
	}
}

// servedByOlder reports whether an older daemon may still serve WS, whether or
// not this daemon is handing over: the rows the roster mirror draws. A daemon
// between the oldest and the newest goes on drawing the oldest's rows, which
// the newest reads from it.
func (c *controller) servedByOlder(ws ids.WorkspaceID) bool {
	c.mu.Lock()
	defer c.unlock()
	return c.servedByOlderLocked(ws)
}

// servedByOlderLocked is servedByOlder under the held lock.
func (c *controller) servedByOlderLocked(ws ids.WorkspaceID) bool {
	return !c.owned[ws] && !c.created[ws] && c.unadoptedLocked(ws)
}
