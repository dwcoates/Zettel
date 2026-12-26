package rollout

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/sessionlock"
	"zettel/daemon/internal/standdown"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/logging/logsite"
)

// This file is what a daemon that DIED left that only a cold boot used to put
// right: its leases, the turns its merges displaced, the moves it began.
//
// A COLD BOOT RECOVERS THEM BECAUSE IT IS THE LAST DAEMON, and a daemon started
// beside an older one is not, so it does the same once it is. Without this, what
// a crashed successor left stood until the next cold boot whenever the daemon it
// had taken over from still ran.
//
// WHAT IT LEAVES TO THE NEXT COLD BOOT is housekeeping that refuses no prompt
// and holds back no merge: stale sockets, registrations of repositories that are
// gone, the spellings of directories, the merge progress and rounds no queue
// entry names. Nukes owed are finished by the purger, which runs in every
// daemon.

// opDeadLeases is the operation the release of a dead daemon's leases is
// recorded under.
const opDeadLeases = "daemon.rollout.dead_leases"

// releaseDeadLeases releases every lease but a handover's hold that a daemon
// which no longer runs left standing, as the cold boot does
// (boot.releaseOrphanLeases): a drain's, a park's, a finish's, and a merge's
// that no queue entry names. LAST proves no process that could own one runs.
//
// A HANDOVER'S HOLD WAITS for the adoptions that may still drain it by their
// carry (releaseStrandedHolds). A QUEUED MERGE'S LEASE is its resume's: the
// queue's review adopts it.
//
// THE QUEUES ARE READ BEFORE THE LEASES: a merge ends its lease before it leaves
// its queue (wsm.SweepOrphanedMergeState), so a lease standing with its entry
// already gone is no merge's still under way.
//
// IT RUNS BEFORE THIS DAEMON IS SAID TO BE THE LAST (EldersGone), which is what
// lets a drain take its own hold here: a dead daemon's, still standing, would
// refuse it.
func (c *controller) releaseDeadLeases(ctx context.Context, last lastdaemon.Last, fields dlog.Context) {
	if !c.proven(last, fields) {
		return
	}
	queues, err := c.deps.DB.AllMergeQueues(ctx)
	if err != nil {
		c.log.Error(opDeadLeases, "could not read the merge queues, so the leases dead daemons left stand until the next boot", dlog.WithCause(fields, err))
		return
	}
	queued := map[ids.WorkspaceID]bool{}
	for _, queue := range queues {
		for _, entry := range queue {
			queued[entry.Workspace] = true
		}
	}
	leases, err := c.deps.DB.ForeignLeases(ctx)
	if err != nil {
		c.log.Error(opDeadLeases, "could not read the leases dead daemons may have left; they stand until the next boot", dlog.WithCause(fields, err))
		return
	}
	released := 0
	for _, lease := range leases {
		if lease.Holder == sessionstate.HolderRestart || (lease.Holder == sessionstate.HolderMerge && queued[lease.Workspace]) {
			continue
		}
		if c.releaseDeadLease(ctx, last, lease, fields) {
			released++
		}
	}
	c.log.Debug(opDeadLeases, "looked for the leases dead daemons left", dlog.Merge(fields, dlog.Context{"foreign": len(leases), "released": released}))
}

// releaseLeasesLeftBy releases what holds WORKSPACES, which ENDED still served at
// its end: a handover's hold (releaseStrandedHolds), and the lease of a park or a
// finish it was in the middle of. A drain's lease is not judged here, because
// another older daemon may hold every workspace for a scheduled shutdown of its
// own, and a merge's is its resume's; both wait for the last daemon
// (releaseDeadLeases).
//
// THE LEASES ARE READ BEFORE THE ROWS: a newer daemon takes a lease only on a
// workspace it has claimed, so one of its own reads beside its row.
func (c *controller) releaseLeasesLeftBy(ctx context.Context, ended lastdaemon.Ended, workspaces []ids.WorkspaceID, fields dlog.Context) {
	if !c.proven(ended, fields) {
		return
	}
	c.releaseStrandedHolds(ctx, holdsOf{only: workspaces, gone: ended}, fields)
	leases, err := c.deps.DB.ForeignLeases(ctx)
	if err != nil {
		c.log.Error(opDeadLeases, "could not read the leases an ended daemon may have left; they stand until every older daemon has ended", dlog.WithCause(fields, err))
		return
	}
	leases = slices.DeleteFunc(leases, func(l sessionstate.Lease) bool {
		return (l.Holder != sessionstate.HolderHibernate && l.Holder != sessionstate.HolderFinish) || !slices.Contains(workspaces, l.Workspace)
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
		c.log.Error(opDeadLeases, "could not read who serves the workspaces under a lease an ended daemon may have left; the leases stand until every older daemon has ended", dlog.WithCause(fields, err))
		return
	}
	for _, lease := range leases {
		if owner := owners[lease.Workspace]; owner == nil || *owner == c.deps.Instance {
			c.releaseDeadLease(ctx, ended, lease, fields)
		}
	}
}

// releaseDeadLease releases LEASE, whose process PROOF covers, and tells the
// prompt queue and the composer, answering whether it did. It is an invariant violation repaired,
// so it is recorded at ERROR, as the cold boot's is.
func (c *controller) releaseDeadLease(ctx context.Context, proof lastdaemon.Departed, lease sessionstate.Lease, fields dlog.Context) bool {
	fields = dlog.Merge(fields, dlog.Context{
		dlog.KeyWorkspaceID: string(lease.Workspace), "lease": string(lease.ID), "holder": lease.Holder.String(),
		"policy": lease.Policy.String(), "acquired_at": lease.AcquiredAt,
	})
	released, err := c.deps.DB.ReleaseForeignLease(ctx, lease, proof)
	if err != nil {
		c.log.Error(opDeadLeases, "a lease whose owning process is gone could not be released; its workspace takes no prompt until the next boot", dlog.WithCause(fields, err))
		return false
	}
	if !released {
		// THIS DAEMON SERVES WHILE IT LOOKS, so a lease read as foreign can be one
		// it let go in between. The store recorded which.
		return false
	}
	c.log.Error(opDeadLeases, "released a lease that outlived the process that took it; that process died without releasing it", fields)
	c.deps.LeaseChanged(lease.Workspace)
	c.publishHost(lease.Workspace)
	return true
}

// finishInterruptedMoves finishes every move whose steps a daemon that has ended
// began, as the cold boot does (workspace.Verbs.FinishMovingMoves). A takeover
// runs it before it reads the directories they move.
func (c *controller) finishInterruptedMoves(ctx context.Context, last lastdaemon.Last, fields dlog.Context) {
	if !c.proven(last, fields) {
		return
	}
	moves, err := c.deps.DB.OwedMoves(ctx)
	if standdown.CutShort(ctx, err) {
		c.log.Info(opOwedMove, "the daemon stood down before the moves a dead daemon may have left part way were listed; they stay owed", dlog.WithCause(fields, err))
		return
	}
	if err != nil {
		c.log.Error(opOwedMove, "could not list the moves a dead daemon may have left part way; they stay owed", dlog.WithCause(fields, err))
		return
	}
	for _, m := range moves {
		c.finishInterruptedMove(ctx, m, fields)
	}
}

// finishInterruptedMoveOf is finishInterruptedMoves for WS, which the daemon
// ENDED proves gone served.
func (c *controller) finishInterruptedMoveOf(ctx context.Context, ended lastdaemon.Ended, ws ids.WorkspaceID, fields dlog.Context) {
	if !c.proven(ended, fields) {
		return
	}
	if m, begun := c.interruptedMoveOf(ctx, ws, fields); begun {
		c.finishInterruptedMove(ctx, m, fields)
	}
}

// interruptedMoveOf answers the move of WS whose steps have begun and have not
// ended, and false when there is none or it could not be read, which is
// recorded.
func (c *controller) interruptedMoveOf(ctx context.Context, ws ids.WorkspaceID, fields dlog.Context) (workspacestate.OwedMove, bool) {
	m, owed, err := c.deps.DB.OwedMoveOf(ctx, ws)
	if standdown.CutShort(ctx, err) {
		c.log.Info(opOwedMove, "the daemon stood down before it read whether a dead daemon left the workspace's move part way; it stays owed", dlog.WithCause(fields, err))
		return workspacestate.OwedMove{}, false
	}
	if err != nil {
		c.log.Error(opOwedMove, "could not read whether a dead daemon left the workspace's move part way; it stays owed", dlog.WithCause(fields, err))
		return workspacestate.OwedMove{}, false
	}
	return m, owed && m.Moving
}

// finishInterruptedMove runs the rest of M when its steps had begun.
//
// NEVER UNDER A SHIM. A move stands its workspace's shim down first, but one
// that failed part way leaves the workspace to be started where it still was,
// so a shim may run there again; its move then stays owed until the next boot, as
// a failed move does.
//
// THE WORKSPACE'S STARTS ARE HELD FROM THE LOOK FOR A SHIM TO THE END OF THE
// MOVE, as a bounce holds them (relaunchOnce): this daemon serves by now, and a
// prompt could start the session in the directory being moved. The move is read
// again under the hold, since a bounce of this daemon's own may have ended it
// since it was listed.
//
// NEITHER HOLD IS WAITED FOR HERE, the directory's (MoveApplier.HoldMove) or the
// starts'. The takeover runs this before it is announced, and a start holds the
// workspace for as long as its shim takes to attach, which nothing bounds; a
// landing holds the directory while it waits for that start. The move is tried
// again when those holds end (finishOnceLetGo).
func (c *controller) finishInterruptedMove(ctx context.Context, m workspacestate.OwedMove, fields dlog.Context) {
	if !m.Moving {
		return
	}
	fields = dlog.Merge(fields, dlog.Context{dlog.KeyWorkspaceID: string(m.Workspace), "from_dir": m.From.Dir, "to_dir": m.To.Dir})
	move, free, err := c.deps.Moves.TryHoldMove(m.Workspace)
	if err != nil {
		c.moveUnfinished(err, fields)
		return
	}
	var release func()
	if free {
		defer move.Release()
		release, free = c.deps.Shims.TryHoldStarts(m.Workspace)
	}
	if !free {
		c.log.Info(opOwedMove, "a session is being started, replaced or removed where a move was left part way; the move is tried again once that ends", fields)
		inflight.Go(func() { c.finishOnceLetGo(m, fields) })
		return
	}
	defer release()
	c.finishUnderHold(ctx, m, move, fields)
}

// finishOnceLetGo is finishInterruptedMove for a workspace something else held:
// it waits for that hold to end and tries the move once more.
//
// THE SECOND TRY ALWAYS COMES, because it waits on the very holds that refused the
// first and on nothing else: not on the takeover's other starts and adoptions,
// any of which can take without bound. IT ALWAYS ENDS, because it is one try, and
// whatever holds the workspace lets it go at the latest as this daemon's lifetime
// ends, when nothing is moved and the next daemon finishes the move.
//
// ONLY WHILE THIS DAEMON IS THE NEWEST. A handover of its own may have begun
// since, whose successor the move would then be, so the try is admitted as a
// claim is: a handover that seals waits for it, and one sealed already is waited
// out. What was admitted finds every workspace still here, because a handover
// moves none before it seals and is abandoned only before it moved one. The wait
// holds neither the directory nor the starts, which the transfer it waits for may
// need.
func (c *controller) finishOnceLetGo(m workspacestate.OwedMove, fields dlog.Context) {
	ctx := c.lifetime(context.Background())
	for {
		move, err := c.deps.Moves.HoldMove(ctx, m.Workspace)
		if err != nil {
			c.moveUnfinished(err, fields)
			return
		}
		letStartsGo := c.deps.Shims.HoldStarts(m.Workspace)
		release := func() {
			letStartsGo()
			move.Release()
		}
		if ctx.Err() != nil {
			release()
			c.log.Info(opOwedMove, "the daemon stood down before the workspace of a move left part way was let go; the move stays owed", fields)
			return
		}
		if c.tryAdmitClaims() {
			c.finishUnderHold(ctx, m, move, fields)
			release()
			// ITS DIRECTORY MAY HAVE BEEN LEFT ALONE AS GONE while it was moving,
			// and the last daemon's look at those may be over. Still admitted: a
			// workspace a handover is moving has no serving row for a moment, and
			// one judged then would be restored or finished under the successor.
			c.deps.Moves.SettleLeftDirectories(ctx)
			c.endClaimed()
			return
		}
		release()
		if err := c.admitClaims(logsite.Msg("this daemon is handing over itself, so a move left part way waits for that handover to end"), fields); err != nil {
			c.log.Debug(opOwedMove, "the daemon's lifetime ended before a move left part way was tried again; it stays owed", dlog.WithCause(fields, err))
			return
		}
		c.endClaimed()
	}
}

// finishUnderHold is finishInterruptedMove once the workspace's directory, for
// MOVE, and its starts are held.
func (c *controller) finishUnderHold(ctx context.Context, m workspacestate.OwedMove, move HeldMove, fields dlog.Context) {
	if _, begun := c.interruptedMoveOf(ctx, m.Workspace, fields); !begun {
		return
	}
	if c.shimMayRunIn(m.Workspace, m.From.Dir, fields) {
		c.log.Info(opOwedMove, "a shim may run where a move was left part way; the move stays owed", fields)
		return
	}
	if err := move.Apply(ctx); err != nil {
		c.moveUnfinished(err, fields)
		return
	}
	c.log.Info(opOwedMove, "finished a move that was left part way", fields)
}

// moveUnfinished says that a move left part way was not finished for CAUSE,
// which the verbs recorded where it arose.
func (c *controller) moveUnfinished(cause error, fields dlog.Context) {
	c.log.Debug(opOwedMove, "a move left part way could not be finished; it stays owed", dlog.WithCause(fields, cause))
}

// shimMayRunIn reports whether a shim serves WS here or holds DIR's lock, or
// neither can be told, which is recorded. A directory that is gone has no shim.
func (c *controller) shimMayRunIn(ws ids.WorkspaceID, dir string, fields dlog.Context) bool {
	if _, live := c.deps.Shims.Client(ws); live {
		return true
	}
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if c.deps.LockProbe == nil {
		c.log.Debug(opOwedMove, "nothing can probe whether a shim runs where a move was left part way, so one may", fields)
		return true
	}
	state, err := c.deps.LockProbe(dir)
	if err != nil {
		c.log.Warn(opOwedMove, "the workspace lock probe could not tell whether a shim runs where a move was left part way", dlog.WithCause(fields, err))
		return true
	}
	return state != sessionlock.StateFree
}

// finishAsLast does what the last daemon owes once every adoption it started or
// found under way has ended: the handovers' holds nobody will drain are let go,
// the turns a dead daemon's merges displaced are put back, the moves renames owe
// are taken up, and the workspaces whose directory was gone while another daemon
// might hold them are judged. The caller reviews the merge queues after it.
func (c *controller) finishAsLast(ctx context.Context, last lastdaemon.Last, fields dlog.Context) {
	if !c.proven(last, fields) {
		return
	}
	c.releaseStrandedHolds(ctx, holdsOf{gone: last}, fields)
	c.deps.Merges.RecoverDisplaced(ctx, last)
	c.takeUpOwedMoves(ctx)
	c.deps.Moves.SettleLeftDirectories(ctx)
}
