package rollout

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"sync"

	"zettel/daemon/internal/ctxend"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/sessionlock"
	statepkg "zettel/daemon/internal/state"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/logging/clock"
	"zettel/logging/logsite"
)

// opOrphans is the operation the takeover's orphan recovery is recorded under.
const opOrphans = "daemon.rollout.orphans"

// recoverOrphans adopts every shim a gone daemon left running that NOTHING
// adopted: an open workspace whose kernel lock is still HELD while this daemon
// holds no client for it and no handover is bringing it over.
//
// WHERE THESE COME FROM. A handover moves only what its incumbent's `served`
// lists, and before every bring-up claimed serving (workspace claimServing) a
// cold-started daemon listed none of the sessions it had brought up: its
// successor armed no rendezvous for them, took over, and served them never
// (2026-09-24, shims 43503, 43570 and 43666 of daemon pid 43501). Every later
// handover reported `live_shims: 0`, because no daemon held a client.
//
// WHY AT THE TAKEOVER. A COLD boot already adopts every held lock
// (boot.sequence.adopt), but a JOINING successor reconciles nothing and adopts
// only what the manifest names. The takeover is the one instant this daemon
// is PROVEN the last (package lastdaemon), so a held lock with no client here is
// a shim nobody serves, and it is this daemon's.
//
// ADOPTED, NEVER KILLED. The shim is healthy and holds its conversation; the
// adoption goes through the fleet's ordinary adopt (dial, install, watches),
// which is the same door the handover's successor uses and which claims
// serving. A lock that could not be read is never read as held or free: it is
// named and left. No stand-down is attempted here, forced or otherwise.
//
// A FINISHED WORKSPACE'S LEFTOVER SHIM IS STOOD DOWN (standDownFinished),
// whoever handed the workspace over: its finish was to stop it, and no daemon
// is left that would. One that finishes after this look, while its shim is
// being adopted, is stopped by that adoption (adoptOrphan, adopt).
//
// EACH WORKSPACE IT DECIDES IS SETTLED BY THAT DECISION (sidebar carry.go):
// the row's carried arm is let go once its started session's start has ended,
// once its recovered shim's adoption has ended, or at once when the pass
// starts nothing for it. A workspace handed over is its adoption's to settle.
//
// AND A FREE LOCK HAS ITS SESSION STARTED. An open workspace this daemon was
// never handed, with no client here and a lock nobody holds, is served by this
// daemon from the takeover on and has nothing behind it: its feed would stay
// empty until a prompt revived it. It is started through the boot's own
// bring-up (sessionless.go), exactly as a fresh boot starts a client-less
// workspace.
//
// IT FIRST RETIRES THE PARKS THE PREDECESSOR RECORDED for workspaces in remote
// control after the layout-227 repair ran (wsm RetireParksInRemoteControl): a
// workspace in remote control never parks, and its standing could not be read
// with one recorded. A retire that fails is logged and the pass goes on; the
// session start of each such workspace retires its own park again.
//
// THE ADOPTIONS AND STAND-DOWNS IT STARTS ARE COUNTED ON WG, so the last
// daemon's remaining work follows them (finishAsLast).
func (c *controller) recoverOrphans(last lastdaemon.Last, wg *sync.WaitGroup, fields dlog.Context) {
	if !c.proven(last, fields) || c.deps.LockProbe == nil || c.deps.Shims == nil {
		return
	}
	lifetime := c.lifetime(context.Background())
	// A WORKSPACE IN REMOTE CONTROL NEVER PARKS (owner ruling, 2026-11-27),
	// and the takeover is where this daemon serves every workspace and the
	// predecessor's writes to the store are over. The layout-227 repair ran
	// when this build opened the store, before the predecessor's drain was
	// done parking (2026-11-28 01:09:25, test-suite-duration-metrics parked
	// after the repair), so the parks it recorded for workspaces in remote
	// control are retired here, before anything below reads a standing.
	if retired, err := c.deps.DB.RetireParksInRemoteControl(lifetime); err != nil {
		c.log.Error(opOrphans, "could not retire the parks an earlier build recorded for workspaces in remote control; the takeover goes on", dlog.WithCause(fields, err))
	} else if len(retired) > 0 {
		c.log.Info(opOrphans, "the takeover retired the parks an earlier build recorded for workspaces in remote control",
			dlog.Merge(fields, dlog.Context{"workspaces": retired}))
	}
	workspaces, err := c.deps.DB.ListWorkspaces(lifetime)
	if err != nil {
		c.log.Error(opOrphans, "could not list the workspaces to look for shims nothing adopted", dlog.WithCause(fields, err))
		return
	}
	c.mu.Lock()
	handedOver := make(map[ids.WorkspaceID]bool, len(c.joining))
	for ws := range c.joining {
		handedOver[ws] = true
	}
	c.unlock()

	var orphans, finished []ids.WorkspaceID
	var sessionless []workspacestate.Workspace
	for _, ws := range workspaces {
		if ws.Finished {
			// ONE HANDED OVER HERE TOO: its adoption dials no shim.
			finished = append(finished, ws.ID)
		}
		if handedOver[ws.ID] {
			// The rendezvous (or the straggler adoption) owns it, and settles it.
			continue
		}
		switch c.orphanVerdict(ws, fields) {
		case orphanHeld:
			orphans = append(orphans, ws.ID)
		case orphanFree:
			sessionless = append(sessionless, ws)
		default:
			c.deps.FactsSettled(ws.ID)
		}
	}
	c.standDownFinished(lifetime, finished, wg, fields)
	left, ok := c.bringUpSessionless(sessionless, dlog.Merge(fields, dlog.Context{"source": "orphans", "lock": sessionlock.StateFree.String()}))
	if ok {
		c.standDownWithheldInert(lifetime, left, wg, fields)
	}
	// WHAT THE TAKEOVER DOES NOT START IS SETTLED NOW: nothing more will be
	// established for it. A split that could not be read decided nothing,
	// and nothing will be started for any of them either.
	unstarted := left
	if !ok {
		unstarted = sessionless
	}
	for _, ws := range unstarted {
		c.deps.FactsSettled(ws.ID)
	}
	if len(orphans) == 0 {
		c.log.Debug(opOrphans, "no shim was left running unadopted", fields)
		return
	}
	c.log.Info(opOrphans, "adopting the shims a gone daemon left running that nothing adopted",
		dlog.Merge(fields, dlog.Context{"workspaces": len(orphans)}))
	for _, ws := range orphans {
		wg.Add(1)
		inflight.Go(func() {
			defer wg.Done()
			defer c.deps.FactsSettled(ws)
			wsFields := dlog.Merge(fields, dlog.Context{dlog.KeyWorkspaceID: string(ws)})
			if err := c.admitAdoption(ws, wsFields); err != nil {
				c.log.Debug(opOrphans, "the daemon's lifetime ended before a shim nothing adopted was adopted", dlog.WithCause(wsFields, err))
				return
			}
			defer c.endClaimed()
			c.recoverOrphan(lifetime, last, ws, wsFields)
		})
	}
}

// orphanVerdict is what the takeover's orphan pass does with one workspace
// nobody handed over.
type orphanVerdict int

const (
	// orphanNone: nothing is recovered or started.
	orphanNone orphanVerdict = iota
	// orphanHeld: a shim nothing adopted holds its lock, and is adopted.
	orphanHeld
	// orphanFree: no shim holds its lock, and its session is started.
	orphanFree
)

// orphanVerdict judges WS, one workspace nobody handed over, recording why
// nothing is done for it where nothing is.
func (c *controller) orphanVerdict(ws workspacestate.Workspace, fields dlog.Context) orphanVerdict {
	probeUntold := logsite.Msg("the workspace lock probe could not tell; a shim that may be running is not recovered")
	wsFields := dlog.Merge(fields, dlog.Context{dlog.KeyWorkspaceID: string(ws.ID)})
	if ws.Finished {
		return orphanNone
	}
	if _, live := c.deps.Shims.Client(ws.ID); live {
		return orphanNone
	}
	if _, statErr := os.Stat(ws.Dir); statErr != nil {
		if errors.Is(statErr, fs.ErrNotExist) {
			c.log.Debug(opOrphans, "the workspace's worktree is gone; there is no session here to recover", wsFields)
		} else {
			c.log.Warn(opOrphans, "the workspace's worktree could not be stat-ed; its shim is not recovered", dlog.WithCause(wsFields, statErr))
		}
		return orphanNone
	}
	state, probeErr := c.deps.LockProbe(ws.Dir)
	switch {
	case probeErr != nil:
		// "Could not tell" is never read as held or free.
		c.log.Log(dlog.LevelWarn, opOrphans, probeUntold, dlog.WithCause(wsFields, probeErr))
		return orphanNone
	case state == sessionlock.StateUnknown:
		c.log.Log(dlog.LevelWarn, opOrphans, probeUntold, wsFields)
		return orphanNone
	case state == sessionlock.StateHeld:
		return orphanHeld
	default:
		c.log.Debug(opOrphans, "no shim holds this workspace's lock; its session is started", wsFields)
		return orphanFree
	}
}

// recoverOrphan adopts one unadopted shim, claims its workspace and judges the
// shim against the installed build, PROOF covering the daemon that left it.
func (c *controller) recoverOrphan(ctx context.Context, proof lastdaemon.Departed, ws ids.WorkspaceID, fields dlog.Context) {
	if c.adoptOrphan(ctx, proof, ws, fields) {
		c.judgeOrphan(ctx, ws, fields)
	}
}

// adoptOrphan adopts one unadopted shim and claims its workspace, PROOF covering
// the daemon that left it, answering whether both landed. Both failures are that
// workspace's own loud error; the shim is left running either way, because a
// live conversation is never ended to tidy a record.
//
// UNDER THE WORKSPACE'S START GATE, the one every start takes: a prompt that
// revives the workspace meanwhile waits, and then finds the shim held here,
// rather than both dialing it at once.
//
// A WORKSPACE THAT FINISHED MEANWHILE HAS THE SHIM STOPPED HERE, once the gate
// is given back (standDownLeftover takes it): its finish may have looked for a
// shim to stop while this daemon was still dialing the one it had.
func (c *controller) adoptOrphan(ctx context.Context, proof lastdaemon.Departed, ws ids.WorkspaceID, fields dlog.Context) bool {
	if !c.proven(proof, fields) {
		return false
	}
	adopted := c.adoptOrphanGated(ctx, ws, fields)
	return !c.standDownLeftover(ctx, ws, fields) && adopted
}

// adoptOrphanGated is adoptOrphan's adoption, under WS's start gate.
func (c *controller) adoptOrphanGated(ctx context.Context, ws ids.WorkspaceID, fields dlog.Context) bool {
	release := c.deps.Shims.HoldStarts(ws)
	defer release()
	finished := func(err error) {
		c.log.Info(opOrphans, "the workspace finished before its unadopted shim was taken up; the shim is stopped", dlog.WithCause(fields, err))
	}
	client, err := c.deps.Shims.Adopt(ctx, ws)
	if err != nil && (errors.Is(err, workspacestate.ErrFinished) || c.hasFinished(ctx, ws, fields)) {
		finished(err)
		return false
	}
	if err != nil {
		c.log.Error(opOrphans, "a shim nothing adopted could not be adopted; it is left running unserved", dlog.WithCause(fields, err))
		return false
	}
	if err := c.deps.DB.ClaimServing(ctx, ws, c.deps.Instance); errors.Is(err, workspacestate.ErrFinished) {
		finished(err)
		return false
	} else if err != nil {
		c.log.Error(opOrphans, "an adopted orphan's workspace could not be claimed; a handover will reclaim it from the live session", dlog.WithCause(fields, err))
		return false
	}
	c.log.Info(opOrphans, "adopted a shim a gone daemon left running", dlog.Merge(fields, dlog.Context{"shim_pid": client.PID()}))
	return true
}

// judgeOrphan judges WS's adopted orphan against the installed build, WS being
// served here: a gone daemon's shim is judged like every other adopted one, and
// the takeover's own staleness pass ran before this adoption finished.
func (c *controller) judgeOrphan(ctx context.Context, ws ids.WorkspaceID, fields dlog.Context) {
	if _, err := c.checkStale(ctx, ws, false, judgedForOrphan); err != nil {
		c.log.Error(opStaleness, "an adopted orphan could not be judged against the installed build", dlog.WithCause(fields, err))
	}
	// A MOVE A RENAME OWES IT is taken up as every other adoption's is.
	c.TakeUpOwedMove(ctx, ws)
}

// standDownWithheldInert stands down, off the caller's goroutine and counted on
// WG, the inert
// survivor of every one of WITHHELD, the workspaces the takeover does not
// bring up (bringUpSessionless's left: its shim was not up when the last
// daemon stopped), whose lock reads free while a shim still
// listens. No bring-up reaches such a shim, so without this it would run on
// served by no daemon at all (2026-10-23: three shims parked since 17:50).
func (c *controller) standDownWithheldInert(ctx context.Context, withheld []workspacestate.Workspace, wg *sync.WaitGroup, fields dlog.Context) {
	for _, ws := range withheld {
		wg.Add(1)
		inflight.Go(func() {
			ws := ws.ID
			defer wg.Done()
			c.standDownInert(ctx, ws, dlog.Merge(fields, dlog.Context{dlog.KeyWorkspaceID: string(ws)}))
		})
	}
}

// standDownFinished stands down, off the caller's goroutine and counted on WG,
// the shim any of FINISHED still has. A finish whose stop failed, or whose daemon
// ended before it, leaves one holding its workspace's lock, no daemon serves a
// finished workspace, and the older daemons that could still have stopped it are
// gone.
// They are looked at one after another: a look at one with no shim is a probe
// of its socket. One that fails is that workspace's own loud error.
func (c *controller) standDownFinished(ctx context.Context, finished []ids.WorkspaceID, wg *sync.WaitGroup, fields dlog.Context) {
	if len(finished) == 0 {
		return
	}
	wg.Add(1)
	inflight.Go(func() {
		defer wg.Done()
		for _, ws := range finished {
			if ctx.Err() != nil {
				c.log.Debug(opOrphans, "the daemon's lifetime ended before every finished workspace was looked at for a shim still running", fields)
				return
			}
			c.standDownLeftover(ctx, ws, dlog.Merge(fields, dlog.Context{dlog.KeyWorkspaceID: string(ws)}))
		}
	})
}

// standDownLeftover stands down the shim WS still has if WS is finished,
// answering whether it is.
//
// EVERY ADOPTION THAT DIALED A SHIM ENDS WITH IT (adopt, adoptOrphan), which is
// what a finish made meanwhile relies on. A landing's finish, and the finish
// verb after its record, stop what this daemon holds; a shim still being
// dialed then is in no map yet, and this look, made once it is held or let go,
// finds the finish recorded.
//
// AN OPEN WORKSPACE IS TOLD FROM ITS RECORD ALONE, waiting for nothing. Only a
// finished one waits for the start gate, which a reopen's start may hold, and
// its stand-down is BOUNDED FROM THERE as every stand-down is (standDownLive),
// so one shim that hangs keeps no other from being stopped.
func (c *controller) standDownLeftover(ctx context.Context, ws ids.WorkspaceID, fields dlog.Context) (finished bool) {
	if !c.hasFinished(ctx, ws, fields) {
		return false
	}
	release := c.deps.Shims.HoldStarts(ws)
	defer release()
	bounded, end := clock.System{}.WithTimeout(ctx, c.deps.StandDownCallBound)
	defer end()
	pid, stood, err := c.deps.Shims.StandDownFinished(bounded, ws)
	switch {
	case err != nil:
		c.log.Error(opOrphans, "could not stand down the shim a finished workspace still has; it may live on with the workspace lock", dlog.WithCause(fields, err))
	case stood:
		c.log.Info(opOrphans, "stood down the shim a finished workspace still had", dlog.Merge(fields, dlog.Context{"shim_pid": pid}))
	}
	return true
}

// hasFinished reports whether WS's record says it is finished. One whose record
// is gone was purged, its session ended first, and has nothing left to settle. A
// read that fails is recorded and answers false.
func (c *controller) hasFinished(ctx context.Context, ws ids.WorkspaceID, fields dlog.Context) bool {
	record, err := c.deps.DB.Workspace(ctx, ws)
	switch {
	case errors.Is(err, statepkg.ErrNotFound):
		return false
	case err != nil:
		ctxend.Log(err, c.log, dlog.LevelInfo, opOrphans,
			logsite.Msg("the wait for the workspace's record ended before it told whether the workspace is finished; a shim it may have left is not looked for"),
			logsite.Msg("could not read whether the workspace is finished; a shim it may have left is not looked for"), dlog.WithCause(fields, err))
		return false
	}
	return record.Finished
}

// standDownInert stands down WS's inert survivor, when one listens: WS runs
// nothing, and the survivor holds no session to keep. The fleet decides it
// under the workspace's start gate, so a session a bring-up started since the
// takeover judged WS is never taken for the survivor. A failure is the
// workspace's own loud error, and the survivor is left as it is.
func (c *controller) standDownInert(ctx context.Context, ws ids.WorkspaceID, fields dlog.Context) {
	pid, stood, err := c.deps.Shims.StandDownInert(ctx, ws)
	switch {
	case err != nil:
		// The cause names which step failed: the survivor's adoption or its
		// stand-down.
		c.log.Error(opOrphans, "could not stand down the inert survivor of a workspace that runs nothing; it is left running", dlog.WithCause(fields, err))
	case stood:
		c.log.Info(opOrphans, "stood down the inert survivor of a workspace that runs nothing", dlog.Merge(fields, dlog.Context{"shim_pid": pid}))
	}
}

// settleUndecided settles every workspace nobody handed over when the orphan
// pass that would decide each of them will not run, because WHY: nothing more
// will be established for any of them, so each is drawn from the facts this
// daemon holds rather than from the incumbent's last arm for good (sidebar
// carry.go). The failure itself was recorded at ERROR by the caller.
func (c *controller) settleUndecided(why string, fields dlog.Context) {
	workspaces, err := c.deps.DB.ListWorkspaces(c.lifetime(context.Background()))
	if err != nil {
		c.log.Error(opOrphans, "could not list the workspaces whose rows the orphan pass would have settled; each is settled by its next start", dlog.WithCause(dlog.Merge(fields, dlog.Context{"why": why}), err))
		return
	}
	c.mu.Lock()
	var undecided []ids.WorkspaceID
	for _, ws := range workspaces {
		if !c.joining[ws.ID] {
			undecided = append(undecided, ws.ID)
		}
	}
	c.unlock()
	c.log.Info(opOrphans, "the orphan pass will not run; the rows it would have decided are drawn from this daemon's own facts",
		dlog.Merge(fields, dlog.Context{"why": why, "workspaces": len(undecided)}))
	for _, ws := range undecided {
		c.deps.FactsSettled(ws)
	}
}
