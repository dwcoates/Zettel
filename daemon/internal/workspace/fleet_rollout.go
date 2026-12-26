package workspace

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"zettel/daemon/internal/sessionapi"
	statepkg "zettel/daemon/internal/state"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/logging/clock"
	"zettel/logging/logsite"
	conversationv1 "zettel/proto/conversation/v1"
	shimv1 "zettel/proto/shim/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/drain"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/feed"
	"zettel/daemon/internal/restarttiming"
	"zettel/daemon/internal/rollout"
	"zettel/daemon/internal/sessionlock"
	"zettel/daemon/internal/sessionwatcher"
	"zettel/daemon/internal/shimclient"
	"zettel/daemon/internal/shimlife"
	"zettel/daemon/internal/shimsocket"
)

// The fleet's ROLLOUT and LEASE-HOLDER surfaces.
//
// The relaunch engine, the drain controller and the merge orchestrator all
// need the same four things about one workspace's session — which shim serves
// it, whether it is free, who occupies it, and how to stand a fresh one up —
// and the fleet is the one place that knows. Answering them anywhere else
// would be a second opinion about a single workspace.

// opFleetRollout is this surface's operation name.
const opFleetRollout = "daemon.workspace.fleet_rollout"

// Client answers the workspace's current shim client, false when none is up.
// It is rollout.ShimFleet's first method.
//
// A REAPED CLIENT IS NO SESSION, read exactly as Fleet.Shim reads it. The map
// entry outlives the process — a shim killed out from under the daemon leaves
// its row behind until something tears it down — and answering that row as a
// live client is what sent a submitted prompt down the DELIVERY path instead
// of the revival one: StartTurn dialed a socket nothing was listening on, the
// call answered `unavailable`, and the workspace stayed dead with the prompt
// held as an outage. The sidebar's dead arm and this answer must not disagree
// about which shim serves a workspace.
func (f *Fleet) Client(ws ids.WorkspaceID) (shimclient.Client, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	session, ok := f.sessions[ws]
	if !ok {
		return nil, false
	}
	if !session.held() {
		return nil, false
	}
	return session.client, true
}

// Free answers freeness right now: no turn in flight, no live detached work,
// and a vendor that states itself idle (sessionwatcher/vendoractivity.go). A workspace with NO live session is free — there is nothing in flight
// to wait on — which is what lets a lease holder proceed on a hibernated or
// never-started workspace instead of blocking forever.
func (f *Fleet) Free(ws ids.WorkspaceID) bool {
	f.mu.RLock()
	session, ok := f.sessions[ws]
	f.mu.RUnlock()
	if !ok || session.watcher == nil {
		return true
	}
	return session.watcher.Free()
}

// TurnMayRun reports whether a turn runs in workspace WS, whose worktree is
// DIR, or may: what an act on its files from outside its session waits out.
// It parts from Free, which live detached work holds busy for hours, and from
// Running, which answers no turn both for a session whose facts are not in and
// for a turn whose vendor-error retry is still to come
// (sessionwatcher.Watcher.TurnMayRun).
//
// THE WATCH ANSWERS ONLY FOR A SESSION KNOWN TO BE THERE: noted as started, or
// having stated its facts. A shim is watched from its install on, and one whose
// session never starts (a resume refused cold, a vendor start that failed, an
// inert survivor of a restart) states none for as long as it lives, so its
// watch would read as a turn for days.
//
// ANY OTHER SESSION IS READ OFF THE KERNEL. A shim holds its workspace's lock
// for as long as it has a session, so a held lock is a session whose turns are
// unknown here: one an older daemon let go and this one has not adopted, or one
// being adopted. A free one is no session, so no turn. A lock that cannot be
// read is the error, never an answer.
//
// THE LOCK IS PROBED UNDER THE WORKSPACE'S START GATE, since a probe takes the
// lock for an instant and a shim starting in it would be refused. A gate
// already taken is a session coming up or being replaced, and is never waited
// on: the caller may hold what that start waits for.
func (f *Fleet) TurnMayRun(ws ids.WorkspaceID, dir string) (bool, error) {
	f.mu.RLock()
	var watcher sessionwatcher.Watcher
	var started bool
	if session, ok := f.sessions[ws]; ok && session.held() {
		watcher, started = session.watcher, session.sessionStarted
	}
	gate, gated := f.coldGates[ws]
	f.mu.RUnlock()
	switch {
	case watcher != nil && (started || watcher.SessionFactsIn()):
		return watcher.TurnMayRun(), nil
	case gated && gate.answering:
		// The answer is bringing its session up, or compacting it.
		return true, nil
	case gated:
		// Nothing runs behind a standing gate until it is answered.
		return false, nil
	}
	starts := f.startGate(ws)
	if !starts.TryLock() {
		return true, nil
	}
	defer starts.Unlock()
	state, err := f.ProbeLock(dir)
	if err != nil {
		return false, fmt.Errorf("workspace: whether a turn may run in %q: probe its session lock: %w", ws, err)
	}
	return state != sessionlock.StateFree, nil
}

// AwaitFree blocks until the workspace is free, or until ctx ends. It waits on
// the watcher's stream edges; there is no poll and no timer anywhere beneath
// it.
//
// THE WAIT FOLLOWS THE WORKSPACE, NOT ONE WATCHER (owner ruling, 2026-10-08).
// A watcher closed under the wait -- a re-open, an adoption, a relaunch
// replacing the shim -- is not the workspace falling free and not a failure:
// the wait is registered again on the workspace's CURRENT watcher. A session
// whose shim is installed but whose watcher is not up yet is coming up, and
// is waited through rather than read as free. Measured 2026-10-08T19:02:40,
// workspace `doom`: a resumed merge's wait answered "the watcher closed while
// a wait was standing" and the merge failed. Only a workspace with no session
// at all answers free at once, as before.
func (f *Fleet) AwaitFree(ctx context.Context, ws ids.WorkspaceID) error {
	for {
		f.mu.RLock()
		session, ok := f.sessions[ws]
		var watcher sessionwatcher.Watcher
		var client shimclient.Client
		if ok {
			watcher, client = session.watcher, session.client
		}
		moved := f.sessionsMoved.Changed()
		f.mu.RUnlock()
		if !ok || (watcher == nil && client == nil) {
			return nil
		}
		log := f.logFor(ctx, ws)
		if watcher == nil {
			log.Info("daemon.workspace.await_free", "the workspace's session is coming up; the freeness wait waits for its watcher", nil)
			if err := waitMoved(ctx, moved); err != nil {
				return err
			}
			continue
		}
		err := watcher.AwaitFree(ctx)
		if !errors.Is(err, sessionapi.ErrWatcherClosed) {
			return err
		}
		log.Info("daemon.workspace.await_free", "the watcher a freeness wait stood on closed; the wait moves to the workspace's next watcher", nil)
		f.mu.RLock()
		current, still := f.sessions[ws]
		unchanged := still && current == session && current.watcher == watcher
		moved = f.sessionsMoved.Changed()
		f.mu.RUnlock()
		if unchanged {
			if err := waitMoved(ctx, moved); err != nil {
				return err
			}
		}
	}
}

// logFor resolves a workspace's own log, or the central one when its record
// cannot be read.
func (f *Fleet) logFor(ctx context.Context, ws ids.WorkspaceID) dlog.Logger {
	record, err := f.deps.DB.Workspace(ctx, ws)
	if err != nil {
		return f.deps.Log.Global().With(dlog.Context{dlog.KeyWorkspaceID: string(ws)})
	}
	return f.deps.Log.WorkspaceOrCentral(record.Dir)
}

// waitMoved waits for the fleet's next session change, or ctx's end.
func waitMoved(ctx context.Context, moved <-chan struct{}) error {
	select {
	case <-moved:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// movedLocked announces a change to a workspace's session entry or watcher to
// every freeness wait standing on the old one. Called with f.mu held for
// writing.
func (f *Fleet) movedLocked() {
	f.sessionsMoved.Notify()
}

// AwaitTurnEnd blocks until one submitted turn ends and reports how.
//
// A TURN HELD FOR A SESSION THAT IS NOT UP YET IS WAITED THROUGH. The prompt
// queue holds a submitted turn durably until a session runs it, bringing the
// session up in the background (and, should that fail, at whatever brings
// one up next), so its end is awaited on the session's watcher once there is
// one. Refusing at once failed a merge's commit prompt in the 37ms between
// its submission and the session's spawn (2026-11-16 00:35:46,
// resizable-sidebar-sections). A workspace with no live session and no hold
// standing for the turn has no turn to wait on, which stays a refusal: the
// caller asked about a turn it believes is running.
//
// A WAIT FOR A TURN THAT HAS NOT REACHED A SESSION IS NEVER BOUND TO ONE
// WATCHER. Whether the turn stands held is read before each wait on a
// standing watcher. When that watcher closes answering
// sessionwatcher.ErrClosedBeforeTurn and the turn stood held before the wait,
// the turn was undelivered when the wait began and never went to the shim
// through that watcher, so the wait moves on to the workspace's next watcher
// (or, with none standing, waits through the hold as above). An adopted inert
// shim's watcher closed by the session start a held turn's own delivery
// brought up answered the merge queue lead's wait with ErrWatcherClosed, and
// the check escalated, though the turn ran on the started session right
// after (2026-11-21 21:38:14). Every other answer -- ErrWatcherClosed for a
// turn the watcher had in hand included -- is returned unchanged.
//
// A WORKSPACE HANDED TO ANOTHER DAEMON ENDS THE WAIT WITH ErrTurnMovedAway:
// the turn runs on, or is delivered, under the daemon that adopts it, and no
// watcher of this one ever sees its end.
func (f *Fleet) AwaitTurnEnd(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID) (promptstate.TurnClose, error) {
	return f.awaitTurn(ctx, ws, turn, sessionwatcher.Watcher.AwaitTurnEnd)
}

// AwaitTurnSettled blocks until the work one submitted turn was opened for
// ends (sessionwatcher.Watcher.AwaitTurnSettled), and reports how its last
// turn closed: a failure Zettel retries ends nothing, and the wait goes
// on through the retry. It finds the turn's watcher as AwaitTurnEnd does.
func (f *Fleet) AwaitTurnSettled(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID) (promptstate.TurnClose, error) {
	return f.awaitTurn(ctx, ws, turn, sessionwatcher.Watcher.AwaitTurnSettled)
}

// ErrTurnMovedAway is what a turn wait answers when a handover took the
// workspace from this daemon under it: the turn goes on, and its end is the
// next daemon's to tell. It wraps sessionapi.ErrWatcherClosed, so a caller
// that only asks whether the watcher closed still reads that.
var ErrTurnMovedAway = fmt.Errorf("workspace: the workspace was handed to another daemon, where the turn goes on: %w", sessionapi.ErrWatcherClosed)

// awaitTurn is the wait AwaitTurnEnd states, made on each watcher by WAIT.
func (f *Fleet) awaitTurn(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID, wait func(sessionwatcher.Watcher, context.Context, ids.TurnID) (promptstate.TurnClose, error)) (promptstate.TurnClose, error) {
	waiting := false
	for {
		f.mu.RLock()
		var watcher sessionwatcher.Watcher
		if session, ok := f.sessions[ws]; ok {
			watcher = session.watcher
		}
		moved := f.sessionsMoved.Changed()
		movedAway := f.handedOver[ws]
		f.mu.RUnlock()
		if movedAway && watcher == nil {
			return 0, ErrTurnMovedAway
		}
		held, err := f.turnHeld(ctx, ws, turn)
		if err != nil {
			return 0, err
		}
		if watcher != nil {
			how, err := wait(watcher, ctx, turn)
			if errors.Is(err, sessionapi.ErrWatcherClosed) && f.isHandedOver(ws) {
				return 0, ErrTurnMovedAway
			}
			if !held || !errors.Is(err, sessionwatcher.ErrClosedBeforeTurn) {
				return how, err
			}
			f.logFor(ctx, ws).Info("daemon.workspace.await_turn_end", "the watcher closed before the held turn reached it; its end is awaited on the workspace's next watcher", dlog.Context{"turn": string(turn)})
			// THE SAME CLOSED WATCHER IS NEVER WAITED ON TWICE: while the fleet
			// still holds it, the wait is for the fleet's next session change.
			f.mu.RLock()
			current, still := f.sessions[ws]
			unchanged := still && current.watcher == watcher
			moved = f.sessionsMoved.Changed()
			f.mu.RUnlock()
			if unchanged {
				if err := waitMoved(ctx, moved); err != nil {
					return 0, err
				}
			}
			continue
		}
		if !held {
			return 0, fmt.Errorf("workspace: %q has no live session to await turn %q on", ws, turn)
		}
		if !waiting {
			waiting = true
			f.logFor(ctx, ws).Info("daemon.workspace.await_turn_end", "the turn is held until the workspace's session comes up; its end is awaited from then", dlog.Context{"turn": string(turn)})
		}
		if err := waitMoved(ctx, moved); err != nil {
			return 0, err
		}
	}
}

// isHandedOver reports whether a handover has taken WS from this daemon
// (HandOver marks it before it closes the workspace's watcher).
func (f *Fleet) isHandedOver(ws ids.WorkspaceID) bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.handedOver[ws]
}

// turnHeld reports whether TURN stands held for WS: submitted, and not yet
// delivered or dropped (promptstate.HeldPrompt.Tombstone).
func (f *Fleet) turnHeld(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID) (bool, error) {
	hold, found, err := f.deps.DB.HeldPromptByTurn(ctx, turn)
	if err != nil {
		// A caller that left (its context ended) is not a failed read: the
		// wait ends with the caller's own cancellation, recorded at INFO.
		if ctx.Err() != nil {
			f.logFor(ctx, ws).Info("daemon.workspace.await_turn_end", "the caller left before the hold read answered; the wait ends", dlog.Context{"turn": string(turn), "error": err.Error()})
			return false, fmt.Errorf("workspace: read whether turn %q of %q stands held: %w", turn, ws, err)
		}
		f.logFor(ctx, ws).Error("daemon.workspace.await_turn_end", "could not read whether the turn awaited stands held; the wait is refused", dlog.Context{"turn": string(turn), "error": err.Error()})
		return false, fmt.Errorf("workspace: read whether turn %q of %q stands held: %w", turn, ws, err)
	}
	return found && hold.Workspace == ws && hold.Tombstone == nil, nil
}

// Occupy takes the shim client's in-memory occupancy guard, which is what the
// WSM lease row describes. It reports false when the workspace has no live
// session: there is no process to occupy, and a merge on a session-less
// workspace is legal.
func (f *Fleet) Occupy(ws ids.WorkspaceID, holder string) (func(), bool, error) {
	client, ok := f.Client(ws)
	if !ok {
		return nil, false, nil
	}
	release, err := client.Occupy(holder)
	if err != nil {
		return nil, false, fmt.Errorf("workspace: occupy %q for %q: %w", ws, holder, err)
	}
	return release, true, nil
}

// Displaced is the turn a lease holder took the session away from: its id and
// the text it carried, so the resubmission at lease release does not depend on
// the turn's record still being open.
type Displaced struct {
	Turn ids.TurnID
	Text string
}

// CaptureDisplaced durably marks the turn a lease holder displaced, so it is
// resubmitted EXACTLY ONCE at lease release even across a daemon bounce, and
// ENDS that turn: the holder is about to drive the session itself, and a user
// turn left running underneath it would be racing the holder for the same
// conversation. It reports false when nothing was in flight, which is the
// ordinary case.
//
// THE TURN IS ENDED, NEVER ITS DETACHED WORK. The kill is UNFORCED: the user
// asked for a merge, not for their background agents, shells and monitors to
// stop, and detached work ends only by its own per-task stop or a forced kill
// the user explicitly asked for. A holder that needs the session quiet waits
// for it to fall free (Fleet.AwaitFree) rather than killing what runs there.
func (f *Fleet) CaptureDisplaced(ctx context.Context, ws ids.WorkspaceID) (Displaced, bool, error) {
	f.mu.RLock()
	session, ok := f.sessions[ws]
	f.mu.RUnlock()
	if !ok || session.watcher == nil {
		return Displaced{}, false, nil
	}
	inFlight := session.watcher.TurnInFlight()
	if inFlight == nil {
		return Displaced{}, false, nil
	}
	open, err := f.deps.DB.OpenTurns(ctx, ws)
	if err != nil {
		return Displaced{}, false, fmt.Errorf("workspace: capture the displaced turn %q: %w", *inFlight, err)
	}
	record, found := promptstate.Turn{}, false
	for _, t := range open {
		if t.ID == *inFlight {
			record, found = t, true
			break
		}
	}
	if !found {
		// The turn is in flight on the stream but has no durable record to
		// mark. That is a fact about the record, not a reason to displace
		// silently: the caller is told nothing was captured.
		f.deps.Log.Global().Warn(opFleetRollout, "the in-flight turn has no open durable record to displace", dlog.Context{
			dlog.KeyWorkspaceID: string(ws), "turn": string(*inFlight),
		})
		return Displaced{}, false, nil
	}
	record.Displaced = true
	if err := f.deps.DB.PutTurn(ctx, record); err != nil {
		return Displaced{}, false, fmt.Errorf("workspace: record the displaced turn %q: %w", *inFlight, err)
	}
	// THE MARK GOES DOWN BEFORE THE KILL. A kill that landed with no durable
	// mark would end the user's turn and leave nothing to put back.
	if err := (&shimAdapter{client: session.client}).KillTurn(ctx, *inFlight, false, nil); err != nil {
		// The kill failing does NOT unmark the turn: it is still the turn the
		// holder displaced, and putting it back at release is right either way.
		// A kill that found no turn open is the turn having ended on its own
		// between the in-flight read and the kill, an expected race: the
		// release's claim keeps the close the turn already has.
		fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "turn": string(*inFlight), "cause": err.Error()}
		if refusal, ok := AsShimRefusal(err); ok && refusal.KillFoundNoTurnOpen() {
			f.deps.Log.Global().Info(opFleetRollout, "the displaced turn had already ended when the kill landed", fields)
		} else if shimGone(err) {
			f.deps.Log.Global().Info(opFleetRollout, "the displaced turn's shim went under the kill; its session ends with it", fields)
		} else {
			f.deps.Log.Global().Warn(opFleetRollout, "the displaced turn could not be ended", fields)
		}
	}
	f.deps.Log.Global().Debug(opFleetRollout, "captured the displaced turn", dlog.Context{
		dlog.KeyWorkspaceID: string(ws), "turn": string(*inFlight),
	})
	return Displaced{Turn: *inFlight, Text: record.Text}, true, nil
}

// oweCutTurn records the resumption owed for the turn running on ws when
// Zettel ITSELF is ending the session (promptqueue/restartredrive.go): its
// own stand-down, or any kill the daemon orders for a reason of its own (a
// forced handover, a replacement, a rebind). It is recorded HERE, before the
// kill, as well as where the turn closes: a forced stop can take the shim down
// before it writes the turn's interrupted terminal.
//
// EVERY TURN ZETTEL CUTS IS RESUMED (owner ruling, 2026-10-30): the feed
// draws it "interrupted" and the workspace's next serving session continues
// it. Only the USER'S OWN KILL (StandDownKill) owes nothing: the user stopped
// that work on purpose. A session with no turn running owes nothing either.
func (f *Fleet) oweCutTurn(ctx context.Context, ws ids.WorkspaceID) {
	reason, stated := shimlife.StandDownOf(ctx)
	if reason == shimlife.StandDownKill || (!stated && !f.deps.Supervisor.StandingDown()) {
		return
	}
	watcher, ok := f.sessionWatcher(ws)
	if !ok {
		return
	}
	inFlight := watcher.TurnInFlight()
	if inFlight == nil {
		return
	}
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "turn": string(*inFlight)}
	if err := f.deps.DB.OweResumption(ctx, ws, *inFlight, f.now()); err != nil {
		f.deps.Log.Global().Error(opFleetRollout, "could not record the resumption the stand-down owes; the cut turn will not be resumed",
			dlog.WithCause(fields, err))
		return
	}
	f.deps.Log.Global().Info(opFleetRollout, "the daemon's own stand-down is ending a running turn; the next session that serves the workspace resumes it", fields)
}

// Prelaunch brings up a NEW shim for the workspace on a FRESH socket, INERT BY
// CONSTRUCTION: the process is spawned and dialed, but no session is started
// on it, so it coexists with the running one indefinitely. Nothing about the
// workspace's current session is touched here — that is what makes a failed
// prelaunch cost nothing.
func (f *Fleet) Prelaunch(ctx context.Context, ws ids.WorkspaceID) (shimclient.Client, error) {
	record, err := f.deps.DB.Workspace(ctx, ws)
	if err != nil {
		return nil, fmt.Errorf("workspace: prelaunch %q: %w", ws, err)
	}
	log, err := f.deps.Log.Workspace(record.Dir)
	if err != nil {
		return nil, fmt.Errorf("workspace: prelaunch %q: resolve log sink: %w", ws, err)
	}
	session, _, err := f.deps.DB.Session(ctx, ws)
	if err != nil {
		return nil, fmt.Errorf("workspace: prelaunch %q: read the session record: %w", ws, err)
	}
	configDir := spawnRootFor(f.deps.Accounts, record.Dir, session)
	sink, err := f.deps.Log.ShimSink(record.Dir)
	if err != nil {
		return nil, fmt.Errorf("workspace: prelaunch %q: shim log sink: %w", ws, err)
	}
	uds := f.freshSocketPath(ws)
	// THE BUNDLE IS HELD FROM THE HASH TO THE SHIM'S ANSWER, as every spawn
	// holds it: the build the prelaunch states is the bytes node runs.
	build, release, err := f.deps.ShimBundle.Hold()
	if err != nil {
		log.Error(opFleetRollout, "the installed shim bundle's build is unresolvable; no shim is prelaunched", dlog.Context{
			dlog.KeyWorkspaceID: string(ws), "cause": err.Error(),
		})
		return nil, fmt.Errorf("workspace: prelaunch %q: %w", ws, err)
	}
	defer release()
	client, err := f.spawnRecorded(ctx, log, ws, shimclient.Spec{
		WorkspaceID:  ws,
		WorkspaceDir: record.Dir,
		UDSPath:      uds,
		StoreSocket:  f.deps.StoreSocket,
		ConfigDir:    configDir,
		// The relaunched shim carries the SAME host session identity: a
		// relaunch rotates the process, never the session.
		SessionID:       session.HostSessionID,
		ShimBuildSHA:    build,
		NodeBin:         f.deps.NodeBin,
		MainJS:          f.deps.MainJS,
		Fake:            f.deps.Fake,
		LogSink:         sink.File(),
		LogWarningsSink: sink.WarningsFile(),
		ForbidVendor:    f.deps.ForbidVendor,
		// THE PRELAUNCH IS A SPAWN LIKE ANY OTHER, and it spends the same
		// Node startup, recorded by spawnRecorded. See Spec.Spawned.
	})
	if err != nil {
		log.Error(opFleetRollout, "the inert prelaunch did not come up", dlog.Context{
			dlog.KeyWorkspaceID: string(ws), "uds": uds, "cause": err.Error(),
		})
		return nil, fmt.Errorf("workspace: prelaunch %q: %w", ws, err)
	}
	log.Debug(opFleetRollout, "prelaunched an inert shim beside the running one", dlog.Context{
		dlog.KeyWorkspaceID: string(ws), "uds": uds, "pid": client.PID(),
	})
	log.Info(opFleetRollout, "the replacement shim is prelaunched and inert", dlog.Context{
		dlog.KeyWorkspaceID: string(ws), "uds": uds, "pid": client.PID(),
	})
	return client, nil
}

// HostSessionFacts are the DAEMON's own facts about one workspace's live
// session: exactly what the host stream's HostSessionExisting arm needs and
// nothing a webview draws. The server composes the arm from them.
type HostSessionFacts struct {
	// SessionID is the daemon-minted host session identity.
	SessionID string
	// Generation is the controller generation operating the session. It
	// rotates on a relaunch without the session id changing, which is what
	// scopes a fault window.
	Generation string
	// ShimAttached reports whether the session's shim link is connected right
	// now. It is what distinguishes "live but momentarily unwired" from "up".
	ShimAttached bool
	// BackfillKnown reports whether anything in this daemon can state the
	// transcript's backfill. IT IS ALWAYS FALSE: backfill is the FILE PLANE's
	// delivery into the store, the daemon never imports store.v1 and holds no
	// store client, so there is no honest source for it here. The field exists
	// so the seam states the absence rather than inventing an arm.
	BackfillKnown bool
}

// HostSessionFacts answers one workspace's host-facing session facts. The bool
// reports whether THIS DAEMON OPERATES a session for the workspace; anything
// else is the host view's `none` arm, which is an answer and not a failure.
//
// It reads only what the fleet holds in memory: the durable row can outlive
// the session it describes (a workspace this daemon has handed away, or has
// not brought up), and the live half of the host view must never be composed
// from a session nobody is operating.
func (f *Fleet) HostSessionFacts(ws ids.WorkspaceID) (HostSessionFacts, bool) {
	f.mu.RLock()
	current := f.sessions[ws]
	generation := f.generation[ws]
	f.mu.RUnlock()
	if current == nil || current.hostSessionID == "" {
		return HostSessionFacts{}, false
	}
	// The FIRST shim of a session is generation 1: freshSocketPath bumps the
	// counter only for a RELAUNCH's prelaunch, so an untouched session sits at
	// zero, and a generation of "0" would read as no generation at all.
	return HostSessionFacts{
		SessionID:    current.hostSessionID,
		Generation:   strconv.Itoa(generation + 1),
		ShimAttached: current.watcher != nil && current.watcher.Connected(),
	}, true
}

// freshSocketPath mints a socket path no running shim of this workspace holds.
// The generation rides in the name rather than in a directory, so the state
// root's socket-path budget — checked once at boot — still bounds it. It is
// minted past every generation on disk as well as this fleet's own counter
// (shimsocket.NextGeneration): an ADOPTED shim may already hold one this
// daemon never minted.
func (f *Fleet) freshSocketPath(ws ids.WorkspaceID) string {
	base := f.deps.SocketPath(ws)
	f.mu.Lock()
	before := f.generation[ws]
	path, gen := shimsocket.NextGeneration(base, before)
	f.generation[ws] = gen
	f.mu.Unlock()
	f.logTransition(ws, "shim_generation", before, gen, nil)
	return path
}

// HoldStarts takes the workspace's start gate, the one every start takes
// (Fleet.start), and answers its release. A start asked while it is held waits
// for the release, then re-reads liveness and finds the session the holder
// brought up. The gate is not reentrant: the holder never starts the
// workspace itself while holding it.
func (f *Fleet) HoldStarts(ws ids.WorkspaceID) (release func()) {
	gate := f.startGate(ws)
	gate.Lock()
	return gate.Unlock
}

// TryHoldStarts is HoldStarts for a caller that must not wait: it answers false,
// holding nothing, while a start or another holder has the gate. A start can
// hold it without bound, waiting on its shim's attach (FenceStarts).
func (f *Fleet) TryHoldStarts(ws ids.WorkspaceID) (release func(), held bool) {
	gate := f.startGate(ws)
	if !gate.TryLock() {
		return nil, false
	}
	return gate.Unlock, true
}

// ErrInstallDeadShim is Install's refusal of a client whose process is gone.
var ErrInstallDeadShim = errors.New("the shim to install has already exited")

// Install makes c the workspace's shim client, retiring whatever was there.
// The OLD PROCESS IS NOT KILLED HERE: the relaunch engine stood it down and
// passed the reap gate before calling, and the handover deliberately leaves it
// running. Only this daemon's watches on it are closed.
func (f *Fleet) Install(ctx context.Context, ws ids.WorkspaceID, c shimclient.Client) error {
	if c == nil {
		return fmt.Errorf("workspace: install a shim for %q: no client", ws)
	}
	// A DEAD CLIENT IS NEVER INSTALLED. A relaunch installed a replacement
	// that had died thirty seconds earlier, and its watches then dialed a
	// socket nobody served, leaving the workspace linked to nothing (deploy
	// 2026-09-24T18:27:44). Refused here, before the claim, the fleet is left
	// exactly as it was.
	if info, reaped := c.Reaped(); reaped {
		return fmt.Errorf("workspace: install a shim for %q: %w (pid %d, code %d, signal %q)", ws, ErrInstallDeadShim, info.PID, info.Code, info.Signal)
	}
	// AN INSTALLED CLIENT IS SERVED BY THIS DAEMON: the boot's adoption of a
	// survivor, the handover's adoption, the takeover's orphan recovery and a
	// relaunch's rotation all arrive here, and none may leave the serving row
	// naming a daemon that is gone. See claimServing.
	//
	// THE CLAIM COMES BEFORE THE MAP WRITE. Every caller of Install still owns
	// the client it passed -- the adoption detaches it, the relaunch retires
	// its prelaunch, the boot fails -- so a refused claim must leave the fleet
	// exactly as it was. Claimed after the write, a refusal left the fleet
	// holding a client with no watches and no started session that its caller
	// believed it had given up (live deploy 2026-09-24 15:07, three orphans on
	// a successor whose handle was still read-only).
	if err := f.claimServing(ctx, f.deps.Log.Global().With(dlog.Context{dlog.KeyWorkspaceID: string(ws)}), ws); err != nil {
		return err
	}
	// THE TURNS OPEN AT ATTACH ARE READ BEFORE THE CLIENT CAN BE SERVED. An
	// installed shim ran while no daemon of this process watched it, so a
	// turn row left open may have ended unobserved; the watcher compares this
	// set with the shim's own turn_in_flight once its facts arrive. Read
	// before the map write, no turn this daemon delivers to the new client can
	// be in it, and a read that fails leaves the fleet as it was.
	openAtAttach, err := f.takeOpenTurns(ctx, ws)
	if err != nil {
		return fmt.Errorf("workspace: install a shim for %q: %w", ws, err)
	}
	f.mu.Lock()
	previous := f.sessions[ws]
	if previous != nil {
		// A RELAUNCH INSTALLS ONLY ONCE ITS REAP GATE HAS PASSED, so the
		// client it replaces is gone, and is recorded so.
		f.noteReapLocked(ws, previous.client)
	}
	// An INSTALL rotates the process, never the session: the adopted client
	// serves the identity the retired one did.
	carried := ""
	var ahead *aheadSpawn
	if previous != nil {
		carried, ahead = previous.hostSessionID, previous.ahead
	}
	// A NEWLY INSTALLED CLIENT HAS NO SESSION YET. `Install` rotates the
	// process, and the two things that follow it differ: the relaunch engine
	// installs a PRELAUNCHED shim and calls Resume next, while an adoption
	// attaches to a shim that has already started its one session and says so
	// itself. So the flag is not carried from the retired entry the way the
	// host identity is -- it is false here, and the adopting callers set it.
	f.sessions[ws] = &live{client: c, hostSessionID: carried}
	f.movedLocked()
	gate, gateStood := f.coldGates[ws]
	// A GATE WHOSE ANSWER IS IN FLIGHT IS THE ANSWER'S TO SETTLE: its
	// re-open runs on the shim installed here, its compaction measuring the
	// summarizer's spend against the gate's window, and its views retire in
	// coldGateSettled once it lands (2026-11-21 15:15:05: a turn-end bounce
	// installed the merge queue lead's replacement shim mid-answer, retired the
	// gate's views, and the compaction's spend found no gate and panicked the
	// daemon). Only a gate nobody answers is dropped with the retired shim.
	answering := gateStood && gate.answering
	if !answering {
		delete(f.coldGates, ws)
	}
	f.mu.Unlock()
	ahead.end()
	f.logTransition(ws, "session_live", previous != nil, true,
		dlog.Context{"shim_pid": c.PID(), "retired": previous != nil, "gate_answer_in_flight": answering})
	if gateStood && !answering {
		f.retireGateViews(ws, gate, "replacement_shim_installed")
	}

	if previous != nil && previous.watcher != nil {
		if err := previous.watcher.Close(); err != nil {
			return fmt.Errorf("workspace: install a shim for %q: close the retired watches: %w", ws, err)
		}
	}

	// AN INSTALLED SHIM IS WATCHED. The adoption's whole point is that the
	// conversation keeps running under a daemon that can SEE it: a client with
	// no watches leaves the daemon blind to the session it just adopted — no
	// turn terminals, no live work, no connectivity truth.
	//
	// THE ATTACH IS PURE (landing 7): the watcher opens with NO session facts
	// and takes them from the shim's own re-announcement of SessionStarted,
	// which rides every new WatchSession right after the opening diagnostics.
	// The durable record is not consulted for the opening level any more —
	// the shim is the authority on its own session.
	// THE LIVE-SHIM INVARIANT on the ROTATION path. An installed client is the
	// fleet holding a live shim for this workspace, and the two things that
	// follow an install can both leave the record untouched: an adoption
	// records no facts at all, and the relaunch's Resume parks at a cold gate
	// without recording any either. Retiring here is what keeps a workspace
	// whose shim is serving from reading killed to every surface that composes
	// off the record. See retireTerminalRecord.
	if err := f.retireTerminal(ctx, ws); err != nil {
		return err
	}

	if err := f.watchInstalled(ctx, ws, c, openAtAttach); err != nil {
		return err
	}

	f.deps.Log.Global().Debug(opFleetRollout, "installed a new shim client", dlog.Context{
		dlog.KeyWorkspaceID: string(ws), "pid": c.PID(), "retired": previous != nil,
	})
	f.deps.Log.Global().With(dlog.Context{dlog.KeyWorkspaceID: string(ws)}).Info(opFleetRollout,
		"installed the replacement shim client", dlog.Context{
			"pid": c.PID(), "retired": previous != nil,
		})
	// The process behind the session changed; the host view carries its pid's
	// attachment and its generation.
	f.publishHost(ws)
	return nil
}

// takeOpenTurns reads the workspace's turn rows that have no terminal, hands the
// feed each one's address and sender, and answers them for the watcher.
//
// THE FEED TAKES THEM HERE because the workspace may have been another daemon's
// until this attach. The feed reads a workspace's open turns once, at its first
// use of the workspace (feed's restoreOpenTurns), and a turn the other daemon
// opened after that read is in neither that read nor this daemon's prompt queue.
// Its rows arrive only on the watches this attach opens, so handing the turns
// over before those watches open leaves no turn drawn without them.
func (f *Fleet) takeOpenTurns(ctx context.Context, ws ids.WorkspaceID) ([]sessionwatcher.OpenTurn, error) {
	open, err := f.deps.DB.OpenTurns(ctx, ws)
	if err != nil {
		return nil, fmt.Errorf("read the turns open at attach: %w", err)
	}
	turns := make([]sessionwatcher.OpenTurn, 0, len(open))
	for _, t := range open {
		feed.HandTurn(f.deps.Feed, t)
		turns = append(turns, sessionwatcher.OpenTurn{ID: t.ID, StartedAt: t.StartedAt})
	}
	return turns, nil
}

// retireTerminal retires the workspace's terminal session record for a caller
// that holds no resolved logger of its own; the workspace's log sink is
// resolved from its record, and a record that cannot be read fails the call
// rather than retiring nothing quietly.
func (f *Fleet) retireTerminal(ctx context.Context, ws ids.WorkspaceID) error {
	record, err := f.deps.DB.Workspace(ctx, ws)
	if err != nil {
		return fmt.Errorf("workspace: retire the terminal session record for %q: %w", ws, err)
	}
	log := f.deps.Log.WorkspaceOrCentral(record.Dir).With(dlog.Context{dlog.KeyWorkspaceID: string(ws)})
	return f.clearTerminal(ctx, log, opFleetRollout, ws)
}

// Adopt dials the workspace's ALREADY RUNNING shim without spawning — the
// successor's half of a transfer. It goes through the fleet's ordinary bring-up
// so the resume guard, the lock probe and the watcher opening are the same on
// both halves of a handover; the probe finds the transferred shim's lock still
// held, which is what selects the adopt path rather than a spawn.
func (f *Fleet) Adopt(ctx context.Context, ws ids.WorkspaceID) (shimclient.Client, error) {
	if client, ok := f.Client(ws); ok {
		return client, nil
	}
	record, err := f.deps.DB.Workspace(ctx, ws)
	if err != nil {
		return nil, fmt.Errorf("workspace: adopt %q: %w", ws, err)
	}
	log, logErr := f.deps.Log.Workspace(record.Dir)
	if logErr != nil {
		return nil, fmt.Errorf("workspace: adopt %q: resolve the workspace log sink: %w", ws, logErr)
	}
	log = log.With(dlog.Context{dlog.KeyWorkspaceID: string(ws)})
	// THE SOCKET IS THE SHIM'S CURRENT GENERATION, not the layout's base
	// name, exactly as boot's adopt and bringUpClient resolve it: a relaunch
	// moves the shim onto `<base>.nN.sock` and the counter that minted N lived
	// in the predecessor's memory, so dialing the base reaches nothing and the
	// adoption spends its whole bound.
	// A generation that is not live leaves the base path, which is what was
	// dialed before, and the adoption bound still covers a shim that is gone.
	socketPath, socket, socketErr := shimsocket.NewestLive(f.socketProbe, f.deps.SocketPath(ws))
	log.Debug(opFleetRollout, "resolved the running shim's socket generation", dlog.Context{
		"socket": socketPath, "socket_state": socket.String(), "cause": errText(socketErr),
	})
	client, err := f.adoptBounded(ctx, log, ws, record.Dir, socketPath, "handover")
	if err != nil {
		return nil, fmt.Errorf("workspace: adopt %q: dial the transferred shim: %w", ws, err)
	}
	// ATTACH ONLY. The transferred shim's session is ALREADY STARTED — the
	// whole point of a handover is that the conversation never stopped — and
	// StartSession on it would either be refused or, worse, start a second one.
	// The session facts come from the shim's re-announcement on the watch this
	// install opens (landing 7), never from the durable record.
	if err := f.Install(ctx, ws, client); err != nil {
		// A REFUSED INSTALL LEAVES NO HALF-ADOPTION. The fleet does not hold
		// this client (Install refuses before its map write when the claim
		// fails), so the link this call dialed is let go -- DETACHED, never
		// killed: the shim is someone's live conversation, and this daemon
		// ordering its teardown to tidy a failed adoption is the forced kill
		// nobody asked for.
		// A failure AFTER the map write (the terminal retirement, the
		// watches) leaves the client held, and a held client is the fleet's
		// to stop or hand over; only an unheld one is let go here.
		f.mu.RLock()
		entry := f.sessions[ws]
		f.mu.RUnlock()
		if entry == nil || entry.client != client {
			client.Detach()
			log.Info(opFleetRollout, "let go of the dialed shim after a refused install; the process keeps running", dlog.Context{
				"shim_pid": client.PID(), "socket": socketPath,
			})
		}
		return nil, fmt.Errorf("workspace: adopt %q: %w", ws, err)
	}
	// THE TRANSFERRED SHIM'S SESSION IS ALREADY STARTED, as the comment above
	// says, so the entry Install just wrote says so too.
	f.noteSessionStarted(ws)
	return client, nil
}

// NoteAdoptedSession states that the shim installed for a workspace by a boot
// adoption holds its started session (a survivor that is not inert). Install
// leaves the fact false, because a relaunch installs a shim with none. The
// boot releases the reconnect holds itself, once the holds are restored.
func (f *Fleet) NoteAdoptedSession(ws ids.WorkspaceID) {
	f.noteSessionStarted(ws)
}

// watchInstalled opens an adopted shim's watches. The durable record is read
// for ONE decision only — whether there is a conversation here at all — because
// a workspace with no session record has nothing to watch. Every FACT about the
// session comes from the shim's re-announcement on the watch itself.
func (f *Fleet) watchInstalled(ctx context.Context, ws ids.WorkspaceID, c shimclient.Client, openAtAttach []sessionwatcher.OpenTurn) error {
	record, err := f.deps.DB.Workspace(ctx, ws)
	if err != nil {
		return fmt.Errorf("workspace: install a shim for %q: %w", ws, err)
	}
	log, err := f.deps.Log.Workspace(record.Dir)
	if err != nil {
		return fmt.Errorf("workspace: install a shim for %q: resolve log sink: %w", ws, err)
	}
	log = log.With(dlog.Context{dlog.KeyWorkspaceID: string(ws)})

	recorded, err := readRecordedSession(ctx, f.deps.DB, ws)
	if err != nil {
		return fmt.Errorf("workspace: install a shim for %q: read the session record: %w", ws, err)
	}
	if !recorded.hasConversation() {
		log.Debug(opFleetRollout, "the installed shim has no recorded conversation to watch", nil)
		return nil
	}

	watcher, err := f.startWatcher(ctx, log, ws, c, sessionwatcher.Session{OpenAtAttach: openAtAttach})
	if err != nil {
		log.Error(opFleetRollout, "could not open the adopted session's watches", dlog.Context{"cause": err.Error()})
		return fmt.Errorf("workspace: install a shim for %q: start the watcher: %w", ws, err)
	}
	f.mu.Lock()
	attached := false
	var displaced sessionwatcher.Watcher
	if current, ok := f.sessions[ws]; ok && current.client == c {
		attached = current.watcher != nil
		displaced = current.watcher
		current.watcher = watcher
		f.movedLocked()
	}
	f.mu.Unlock()
	// THE WATCHER THIS ONE REPLACES IS CLOSED, for the reason `remember`
	// states: the map entry is a watcher's only handle, and one overwritten
	// in place keeps its streams standing until they end on their own -- an
	// end nothing has been told about, which is recorded as a severing.
	if displaced != nil && displaced != watcher {
		f.closeDisplaced(ws, displaced, "the installed shim's watches replaced the previous fleet")
	}
	f.logTransition(ws, "watcher_attached", attached, true,
		dlog.Context{"shim_pid": c.PID()})
	log.Info(opFleetRollout, "opened the adopted session's watches", dlog.Context{
		"vendor_session_id": recorded.session.VendorSessionID, "shim_pid": c.PID(),
	})
	return nil
}

// Resume runs StartSession(resume) on c and, on success, opens the workspace's
// watches against it. It is GREEDY BY DESIGN: the resume is attempted at once
// rather than gated on a freshness guess, because a fast swap stays warm and
// the cold arm is the answer when it does not.
func (f *Fleet) Resume(ctx context.Context, ws ids.WorkspaceID, c shimclient.Client) (rollout.Resumed, error) {
	record, err := f.deps.DB.Workspace(ctx, ws)
	if err != nil {
		return rollout.Resumed{}, fmt.Errorf("workspace: resume %q: %w", ws, err)
	}
	log, err := f.deps.Log.Workspace(record.Dir)
	if err != nil {
		return rollout.Resumed{}, fmt.Errorf("workspace: resume %q: resolve log sink: %w", ws, err)
	}
	log = log.With(dlog.Context{dlog.KeyWorkspaceID: string(ws)})

	session, exists, err := f.deps.DB.Session(ctx, ws)
	if err != nil {
		return rollout.Resumed{}, fmt.Errorf("workspace: resume %q: read the session record: %w", ws, err)
	}
	// THE SAME TRANSCRIPT-AWARE CLASSIFIER THE COLD BRING-UP USES. A bounce
	// of a session that pre-minted a vendor id but never took a turn has no
	// transcript to resume, and naming it anyway earned `unknown_session` from
	// the shim with no client installed and every later prompt answered
	// `no_session`. It comes up FRESH instead, on the prelaunched shim, with
	// the abandoned id recorded as a fault.
	src, err := f.classifySource(ctx, log, ws, record.Dir, session, exists)
	if err != nil {
		return rollout.Resumed{}, fmt.Errorf("workspace: resume %q: %w", ws, err)
	}

	// THE BOUNCE IS ALSO HOW AN ACCOUNT SWITCH TAKES EFFECT (SelectAccount,
	// owner ruling 2026-09-13). The prelaunched shim above was spawned under
	// exactly this root, so the transcript has to be carried into it before
	// the resume is sent: a resume against a root that does not hold the
	// transcript is a resume of nothing.
	configDir := spawnRootFor(f.deps.Accounts, record.Dir, session)
	if session.ConfigDir != "" && session.ConfigDir != configDir {
		if err := f.portAcrossAccounts(ctx, log, record.Dir, session, configDir, src); err != nil {
			return rollout.Resumed{}, err
		}
	}

	// THE PRELAUNCHED SHIM HOLDS NO SESSION until this StartSession succeeds,
	// and that is KNOWN here rather than merely unread: a failed or retried
	// vendor start must not leave a later unforced bounce waiting on a
	// freeness its watcher can never state (Fleet.SessionAbsent).
	f.markSessionAbsent(ws, c)
	runCtx, finishRun := f.beginVendorStart(ctx, ws)
	src = src.withRecord(record)
	started, err := f.startSession(runCtx, log, ws, c, src, session, configDir, f.timing(ws, restarttiming.SessionRelaunch))
	finishRun()
	if err != nil {
		return rollout.Resumed{}, err
	}
	if started == nil {
		// The shim answered cold. The client stays installed: the gate's
		// answer re-opens the session through it, and the cold facts the shim
		// stated are handed back whole rather than reconstructed.
		f.mu.RLock()
		cold := f.lastCold[ws]
		f.mu.RUnlock()
		return rollout.Resumed{Cold: cold}, nil
	}

	// A resume keeps the session's host identity: the process rotated, the
	// session did not. A workspace whose session never came up before (a
	// restart after a failed first start) has none recorded: it takes the one
	// the fleet's entry carried across the install, else a new one -- never an
	// empty identity, which the session record refuses.
	hostSessionID := f.resumedHostSessionID(ws, session.HostSessionID)
	// THE SESSION FACTS ARE DURABLE BEFORE THE WATCH OPENS, as the cold
	// bring-up's are (Fleet.Start). The shim re-announces its session on every
	// new watch, and the watcher records the vendor id it states as the resume
	// handle (SetVendorSessionID), which writes the session row recordFacts
	// creates. A restart of a workspace whose first vendor start was rejected
	// has no row at all, and with the watch opened first that write could
	// land before the row existed: "wsm: not found" at ERROR for a session
	// coming up perfectly well (integration
	// TestARestartBringsUpAWorkspaceWhoseVendorWasRejected, 2026-10-08). A
	// failure to record is still returned, after the watch opens and the
	// session is held, so the session it resumed stays watched and usable.
	factsErr := f.recordFacts(ctx, log, ws, session, started, configDir, hostSessionID, c.PID())
	// THE WATCHER OUTLIVES THE CALL THAT OPENED IT. `ctx` here is the
	// relaunch's own, and it is cancelled the moment the relaunch returns:
	// handed straight to the watcher, it tore the freshly-opened fleet down
	// within a millisecond of opening it, and the watcher read the daemon's own
	// cancel back as `canceled: context canceled` on both standing streams --
	// two ERRORs, a `link_severed` WARN and its health fault, plus two h2c
	// CANCEL warnings on the shim, for a session that had just come up
	// (realtest sweep 2026-09-12T15:23:03.338). Both other sites that open a
	// fleet already detach the context for exactly this reason; this one did
	// not.
	watcher, err := f.startWatcher(ctx, log, ws, c, sessionwatcher.Session{Started: started})
	if err != nil {
		log.Error(opFleetRollout, "could not re-open the session's watches after a resume", dlog.Context{
			"cause": err.Error(),
		})
		return rollout.Resumed{}, errors.Join(fmt.Errorf("workspace: resume %q: start the watcher: %w", ws, err), factsErr)
	}
	if err := f.hold(ctx, log, ws, &live{client: c, watcher: watcher, hostSessionID: hostSessionID, sessionStarted: true}); err != nil {
		return rollout.Resumed{}, errors.Join(err, factsErr)
	}
	if factsErr != nil {
		return rollout.Resumed{}, factsErr
	}
	f.publishHost(ws)
	log.Info(opFleetRollout, "the session is up on the new shim", dlog.Context{
		"fresh": src.Fresh, "vendor_session_id": started.GetVendorSessionId(), "shim_pid": c.PID(),
	})
	f.deps.SessionsUp(ws)
	return rollout.Resumed{}, nil
}

// resumedHostSessionID answers the host identity a resumed session is filed
// under: RECORDED when the record names one, else the one the workspace's
// entry carries, else a newly minted one.
func (f *Fleet) resumedHostSessionID(ws ids.WorkspaceID, recorded string) string {
	if recorded != "" {
		return recorded
	}
	f.mu.RLock()
	carried := ""
	if entry, ok := f.sessions[ws]; ok {
		carried = entry.hostSessionID
	}
	f.mu.RUnlock()
	if carried != "" {
		return carried
	}
	return ids.NewHostSessionID()
}

// Hibernate stands a workspace's session down for the idle sweep. It is
// drain.Stand's first method; the fleet owns the client, so the controller
// never dials one.
func (f *Fleet) Hibernate(ctx context.Context, ws ids.WorkspaceID) (*shimv1.HibernateResponse, error) {
	client, ok := f.Client(ws)
	if !ok {
		return nil, fmt.Errorf("workspace: hibernate %q: %w", ws, drain.ErrNoLiveSession)
	}
	response, err := client.Hibernate(ctx, &shimv1.HibernateRequest{})
	if err != nil {
		return nil, err
	}
	f.deps.Log.Global().With(dlog.Context{dlog.KeyWorkspaceID: string(ws)}).Info(opFleetRollout,
		"hibernated the workspace session", dlog.Context{"shim_pid": client.PID()})
	return response, nil
}

// Serving reports whether this daemon holds a shim it can address for the
// workspace AND that shim holds a started session. It is drain.Stand's
// selection predicate, and it answers off Client so it cannot disagree with the
// directive it gates: a reaped client is a row awaiting teardown, not a
// session, and a workspace whose bring-up has not installed a client yet is not
// one either.
//
// THE SECOND HALF IS THE ONE THE FIRST DOES NOT COVER. A cold-gated bring-up
// and a relaunch's freshly installed shim both leave an ADDRESSABLE client with
// no session behind it, and the idle sweep then sent a Hibernate directive
// whose only possible answer was `no_session` -- every five minutes, forever,
// for a workspace whose session had never begun. The predicate's own contract
// already said a workspace "whose session is not up" is skipped; this is what
// makes that true.
func (f *Fleet) Serving(ws ids.WorkspaceID) bool {
	if _, ok := f.Client(ws); !ok {
		return false
	}
	return f.sessionStarted(ws)
}

// StartUnderWay reports whether a start of the workspace's session is under
// way: from the start gate's liveness check until the start returns.
//
// THE IDLE SWEEP SKIPS SUCH A WORKSPACE, AND ONLY THE SWEEP ASKS. A session
// reads started once the shim answers StartSession, but the start goes on to
// record the session's facts -- the engagement stamp among them -- and a sweep
// that reached it in between read the PREVIOUS engagement, found a reopened
// workspace idle for hours, and hibernated the shim the open was bringing up.
// It is NOT folded into Serving: the session-up edge that releases the held
// prompts is raised INSIDE the start, and a Serving that answered false there
// held every prompt that waited out a restart (2026-10-12).
func (f *Fleet) StartUnderWay(ws ids.WorkspaceID) bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.startsUnderWay[ws]
}

// AnyStartUnderWay reports whether a start of any workspace's session is under
// way (StartUnderWay), whoever asked for it: a prompt, a merge, a boot's or a
// takeover's bring-up.
func (f *Fleet) AnyStartUnderWay() bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return len(f.startsUnderWay) > 0
}

// KillSession ends a workspace's session: it ASKS THE SHIM to end the session
// first and only then stops the process.
//
// The order is the whole point of the verb's name. The drain's stand-down and
// the kill verb both need the shim to write its own terminals before its
// process goes, and a signal alone gives it no chance to. A shim that will not
// answer is not a reason to leave the process running, so after a failed or
// otherwise refused ask the stop below runs, and the refusal is evidence.
//
// AN UNFORCED KILL THE SHIM REFUSED OVER LIVE WORK STOPS NOTHING. The shim is
// the sole authority on stand-down, and its `live` refusal is an answer, not
// silence: the shim serves on and the call answers drain.ErrSessionLive, as
// the relaunch's unforced stand-down answers rollout.ErrStandDownLive. The
// idle sweep stopped such a shim over a live detached item while the relaunch
// path honored the same refusal in the same second (2026-11-28T01:39:15Z).
func (f *Fleet) KillSession(ctx context.Context, ws ids.WorkspaceID, force bool) error {
	if !force {
		return f.killSessionUnforced(ctx, ws)
	}
	f.oweCutTurn(ctx, ws)
	f.askForcedEnd(ctx, ws)
	return f.Stop(ctx, ws, true)
}

// askForcedEnd is a forced kill's first half: WS's shim is asked to end its
// session. A shim that does not answer is recorded and stops nothing, since the
// caller's Stop follows whatever it said.
func (f *Fleet) askForcedEnd(ctx context.Context, ws ids.WorkspaceID) {
	if shim, live := f.Shim(ws); live && f.sessionStarted(ws) {
		// THE WATCHER IS TOLD BEFORE THE VERB GOES. The shim ends its standing
		// streams as the session ends, and a watcher that has not been told
		// reads this daemon's own act as a transport fault: it records a
		// severing at ERROR, marks the link degraded, and reopens watches at a
		// shim the next line is about to stop. It stays OPEN, though — the
		// shim writes its terminals as the session ends, and the caller's Stop
		// is what closes it.
		if watcher, ok := f.sessionWatcher(ws); ok {
			watcher.SessionEnding("the daemon is ending the session")
		}
		// THE LATCH IS ARMED BEFORE THE ASK, so it is armed before the
		// ESCALATION the ask's failure leads to. The caller's `Fleet.Stop` is
		// unconditional, and a shim that never answered the rpc never latched
		// anything through it -- the realtest's preflight stood the daemon
		// down while both shims were hung, and the forced stop that followed
		// was recorded as `daemon.shimclient.exit` ERROR "shim died" plus four
		// `daemon.shimclient.redial` WARNs for a teardown this daemon ordered.
		ordered := shim.StandDown()
		if err := shim.KillSession(ctx, true); err != nil {
			f.logKillDidNotAnswer(ctx, ws, true, ordered, err)
		}
	} else if live {
		f.logNoSessionToKill(ctx, ws, true)
	}
}

// killSessionUnforced is KillSession's unforced arm: the ask goes first, and
// only a shim that did not refuse over live work is stopped.
//
// NOTHING IS ARMED BEFORE THE ASK, because a refusal leaves the shim serving
// and an armed latch or a told watcher would then read the next real fault on
// a live session as this daemon's own stand-down. The client latches the
// stand-down itself while the call is in flight and once the shim accepts it
// or its answer is lost (shimclient.Client.KillSession), so the streams the
// shim ends as it tears down still read as ordered; Stop below arms the rest.
//
// NO RESUMPTION IS OWED: an unforced kill the shim accepts ended no turn.
func (f *Fleet) killSessionUnforced(ctx context.Context, ws ids.WorkspaceID) error {
	shim, live := f.Shim(ws)
	switch {
	case live && f.sessionStarted(ws):
		err := shim.KillSession(ctx, false)
		if refusal, ok := AsShimRefusal(err); ok && refusal.Arm == ArmShimTurnLive {
			f.logFor(ctx, ws).Info(opBringUp, "the shim refused the unforced session kill: work is live in it, so it keeps serving and nothing is stopped",
				dlog.Context{dlog.KeyWorkspaceID: string(ws), "refusal": refusal.Arm, "detail": refusal.Detail})
			return fmt.Errorf("workspace: kill session %q: %w: %w", ws, drain.ErrSessionLive, err)
		}
		if err != nil {
			f.logKillDidNotAnswer(ctx, ws, false, true, err)
		}
	case live:
		f.logNoSessionToKill(ctx, ws, false)
	}
	return f.Stop(ctx, ws, false)
}

// logKillDidNotAnswer records a session kill the shim did not answer, ahead of
// the process stop that follows it regardless.
//
// IT IS INFO WHEN THIS DAEMON ORDERED THE STAND-DOWN, because then the
// escalation is the mechanism working: the verb's whole contract is that a
// shim which will not answer is still stopped, and the stop is this daemon's
// own act, recorded on its own. It stays WARN for a kill outside a stand-down
// this daemon ordered -- a DETACHED client arms nothing, because that process
// belongs to the successor daemon and this one is ending nothing of its.
//
// THE WORKSPACE IS READ WITHOUT THE ASK'S END: an ask that hung has used up the
// context it ran on, and that is the very ask this records.
func (f *Fleet) logKillDidNotAnswer(ctx context.Context, ws ids.WorkspaceID, force, ordered bool, cause error) {
	killUnanswered := logsite.Msg("the session kill did not answer; stopping the process anyway")
	log := f.logFor(context.WithoutCancel(ctx), ws)
	evidence := dlog.Context{dlog.KeyWorkspaceID: string(ws), "force": force, "cause": cause.Error()}
	if ordered {
		log.Log(dlog.LevelInfo, opBringUp, killUnanswered, evidence)
		return
	}
	log.Log(dlog.LevelWarn, opBringUp, killUnanswered, evidence)
}

// logNoSessionToKill records, at DEBUG, that a stand-down skipped the session
// directive because the shim holds no session. It is DEBUG because it is an
// ordinary shape -- a cold-gated workspace and a relaunch's prelaunched shim
// both reach it -- and the stop it precedes is recorded on its own.
func (f *Fleet) logNoSessionToKill(ctx context.Context, ws ids.WorkspaceID, force bool) {
	f.logFor(ctx, ws).Debug(opBringUp, "no session was started on this shim; stopping the process",
		dlog.Context{dlog.KeyWorkspaceID: string(ws), "force": force})
}

// HandOver ends this daemon's supervision of a workspace's shim for a handover:
// its watches are closed, then the client is detached, leaving the process
// running for the successor. It answers false when the workspace has no
// session here.
//
// THE WATCHES CLOSE WITH THE DETACH. A detach alone left the watch fleet
// standing on a shim that was now the successor's, so when the successor
// bounced that shim, every stream ended against a watcher nobody had told and
// the exiting incumbent recorded ERROR severings, a `link_severed` WARN and a
// health fault for a shim it no longer owned (live handover 2026-09-24T18:06).
// A closed watcher reads any later stream end as a torn-down stream, at DEBUG.
//
// A FAILED CLOSE IS RETURNED AND NOTHING IS DETACHED, so the transfer fails
// loudly rather than handing over a shim this daemon is still watching.
func (f *Fleet) HandOver(ws ids.WorkspaceID) (bool, error) {
	f.mu.Lock()
	// FROM HERE THE WORKSPACE IS THE SUCCESSOR'S, whether or not a shim is
	// held. A held shim is detached below, and a start whose shim that was
	// sees it taken (restate). The MARK is for the start that has not spawned
	// yet -- the window between its probe and its spawn, where the fleet
	// holds nothing to detach -- so its shim, once spawned, is left to the
	// successor rather than held and served (hold).
	f.handedOver[ws] = true
	f.movedLocked()
	session, ok := f.sessions[ws]
	var watcher sessionwatcher.Watcher
	var ahead *aheadSpawn
	if ok {
		watcher, ahead = session.watcher, session.ahead
		session.watcher = nil
	}
	f.mu.Unlock()
	if !ok {
		return false, nil
	}
	ahead.end()
	// The close runs OFF the lock: it joins the watcher's in-flight sink
	// dispatch, and those sinks read the fleet.
	if watcher != nil {
		if err := watcher.Close(); err != nil {
			return true, fmt.Errorf("workspace: hand over %q: close the watches: %w", ws, err)
		}
	}
	session.client.Detach()
	// A DETACHED CLIENT IS NO LONGER THIS FLEET'S, so it leaves the session
	// map with the detach. Left in it, Client answered a link that was
	// already closed, and Adopt returned that dead link instead of dialing:
	// an incumbent taking a handed-over workspace BACK (its adoption window
	// expired) re-attached nothing and served it through a closed client.
	f.mu.Lock()
	if f.sessions[ws] == session {
		f.removeStoodDownLocked(ws)
		delete(f.coldGates, ws)
		delete(f.lastCold, ws)
	}
	f.mu.Unlock()
	f.logTransition(ws, "session_live", true, false,
		dlog.Context{"reason": "handed_over", "shim_pid": session.client.PID()})
	f.deps.Log.Global().Info(opFleetRollout, "handed the workspace's shim over; its watches are closed and the process keeps running", dlog.Context{
		dlog.KeyWorkspaceID: string(ws), "shim_pid": session.client.PID(), "watched": watcher != nil,
	})
	return true, nil
}

// Reclaimed gives a handed-over workspace back to this daemon: a transfer
// that failed after HandOver is taken back (rollout's reclaim), and a start
// on it serves it again.
//
// A COLD GATE WHOSE ANSWER THE HANDOVER ENDED STANDS AGAIN HERE: the answer
// settled while the workspace was the successor's (SettleTakenColdGate), and
// the successor that would have raised the gate never took it.
func (f *Fleet) Reclaimed(ws ids.WorkspaceID) {
	f.mu.Lock()
	delete(f.handedOver, ws)
	gate, ok := f.coldGates[ws]
	if !ok || !gate.awaitsTakeBack {
		f.mu.Unlock()
		return
	}
	f.standTakenGateAgain(ws, gate)
	f.deps.Log.Global().Info(opFleetRollout, "the workspace was taken back after the handover ended its cold gate's answer; the gate stands again", dlog.Context{
		dlog.KeyWorkspaceID: string(ws), "vendor_session_id": gate.served.VendorSessionID,
	})
}

// ReclaimedFinished gives back a handed-over workspace that FINISHED during its
// transfer: a reopen's start serves it here again, and its cold gate is
// dropped, never stood again. A finish made by this daemon drops the gate as it
// stops the session, but one made by the other daemon reaches no gate kept
// here, and a menu left on a finished workspace is one nobody can answer. A
// gate whose answer has yet to settle is dropped too, so its settlement finds
// none (TakenGateGone).
func (f *Fleet) ReclaimedFinished(ws ids.WorkspaceID) {
	f.mu.Lock()
	delete(f.handedOver, ws)
	gate, gated := f.coldGates[ws]
	delete(f.coldGates, ws)
	delete(f.lastCold, ws)
	f.mu.Unlock()
	if !gated {
		return
	}
	f.retireGateViews(ws, gate, "finished_during_transfer")
	f.publishHost(ws)
	f.deps.Log.Global().Info(opFleetRollout, "the workspace finished during its transfer; the cold gate kept for its take-back is dropped", dlog.Context{
		dlog.KeyWorkspaceID: string(ws), "vendor_session_id": gate.served.VendorSessionID,
	})
}

// AwaitFacts blocks until the workspace's installed watcher has taken up the
// session facts, or ctx ends. It is what a MID-WORK adoption waits on before
// it lets a held prompt go: until the adopted shim's re-announcement lands,
// the watcher answers no turn in flight for a turn the shim is running, and a
// prompt delivered in that window would start a second turn beside it. A
// workspace with no watcher has no recorded conversation to announce, and
// answers at once.
func (f *Fleet) AwaitFacts(ctx context.Context, ws ids.WorkspaceID) error {
	f.mu.RLock()
	session, ok := f.sessions[ws]
	f.mu.RUnlock()
	if !ok || session.watcher == nil {
		return nil
	}
	if err := session.watcher.AwaitSessionFacts(ctx); err != nil {
		return fmt.Errorf("workspace: await the adopted session's facts on %q: %w", ws, err)
	}
	return nil
}

// ColdGateStanding answers the cold facts of the gate standing on a
// workspace, false when none stands. A handover carries them: the gate is
// daemon memory, and the successor raises it again over the parked shim it
// adopts (AdoptParked).
func (f *Fleet) ColdGateStanding(ws ids.WorkspaceID) (*conversationv1.SessionCold, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if _, ok := f.coldGates[ws]; !ok {
		return nil, false
	}
	cold := f.lastCold[ws]
	return cold, cold != nil
}

// AtColdGate reports whether a cold gate stands on the workspace: its session
// is parked on the gate's choice until the user answers it. The merge queue
// refuses to put such a workspace's merge back in line (merge.Deps.AtColdGate),
// since the gate would take it off again at once.
func (f *Fleet) AtColdGate(ws ids.WorkspaceID) bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	_, gated := f.coldGates[ws]
	return gated
}

// AdoptParked adopts a running shim whose session is PARKED AT ITS COLD GATE:
// a handover's successor taking over a workspace whose gate the incumbent
// served. The shim started no session -- it refused the resume `cold` before
// it took any lock -- so there is nothing to watch: the client is held exactly
// as the park holds it, with no watcher, and the gate is raised again from the
// carried facts, so the user's answer re-opens through this daemon.
func (f *Fleet) AdoptParked(ctx context.Context, ws ids.WorkspaceID, cold *conversationv1.SessionCold) (shimclient.Client, error) {
	if cold == nil {
		return nil, fmt.Errorf("workspace: adopt the parked shim of %q: no cold facts", ws)
	}
	record, err := f.deps.DB.Workspace(ctx, ws)
	if err != nil {
		return nil, fmt.Errorf("workspace: adopt the parked shim of %q: %w", ws, err)
	}
	log, err := f.deps.Log.Workspace(record.Dir)
	if err != nil {
		return nil, fmt.Errorf("workspace: adopt the parked shim of %q: resolve the workspace log sink: %w", ws, err)
	}
	log = log.With(dlog.Context{dlog.KeyWorkspaceID: string(ws)})
	session, _, err := f.deps.DB.Session(ctx, ws)
	if err != nil {
		log.Error(opFleetRollout, "could not read the parked session's record", dlog.Context{"cause": err.Error()})
		return nil, fmt.Errorf("workspace: adopt the parked shim of %q: read the session record: %w", ws, err)
	}
	socketPath, socket, socketErr := shimsocket.NewestLive(f.socketProbe, f.deps.SocketPath(ws))
	log.Debug(opFleetRollout, "resolved the parked shim's socket generation", dlog.Context{
		"socket": socketPath, "socket_state": socket.String(), "cause": errText(socketErr),
	})
	client, err := f.adoptBounded(ctx, log, ws, record.Dir, socketPath, "handover_parked")
	if err != nil {
		return nil, fmt.Errorf("workspace: adopt the parked shim of %q: %w", ws, err)
	}
	// THE CLAIM COMES BEFORE THE MAP WRITE, as Install's does: a refused claim
	// leaves no half-adoption, and the link this call dialed is let go --
	// DETACHED, never killed: the parked shim is the user's conversation
	// waiting on their answer.
	if err := f.claimServing(ctx, log, ws); err != nil {
		client.Detach()
		log.Info(opFleetRollout, "let go of the dialed parked shim after a refused claim; the process keeps running", dlog.Context{
			"shim_pid": client.PID(), "socket": socketPath,
		})
		return nil, fmt.Errorf("workspace: adopt the parked shim of %q: %w", ws, err)
	}
	if err := f.hold(ctx, log, ws, &live{client: client, hostSessionID: session.HostSessionID}); err != nil {
		return nil, fmt.Errorf("workspace: adopt the parked shim of %q: %w", ws, err)
	}
	configDir := spawnRootFor(f.deps.Accounts, record.Dir, session)
	f.standCarriedColdGate(ws, session.VendorSessionID, cold, configDir)
	log.Info(opFleetRollout, "adopted the running shim parked at its cold gate; the gate stands on this daemon", dlog.Context{
		"shim_pid": client.PID(), "vendor_session_id": session.VendorSessionID,
	})
	// A GATE RUNS NO SHIM (owner ruling, 2026-10-27): the carried gate is
	// recorded, so it is raised from the record from now on, and the adopted
	// shim is stood down.
	f.recordGate(ctx, log, ws, sessionstate.ColdGateRecord{VendorSessionID: session.VendorSessionID, Cold: cold, ConfigDir: configDir})
	f.Detach(ws, func(ctx context.Context) { f.standDownAtGate(ctx, ws) })
	return client, nil
}

// StandDownInert stands down the INERT SURVIVOR of a workspace this daemon
// was given with no shim: a process listening on the workspace's socket whose
// lock reads free, because it never took a session (a parked shim no carry
// named, a prelaunch). It adopts the survivor, holding it exactly as a parked
// one is held, and stands it down, so no listener is ever left with no daemon
// serving it. It answers the survivor's pid and true once it is stood down,
// and false, standing nothing down, when no survivor is there.
//
// IT RUNS UNDER THE WORKSPACE'S START GATE, so a bring-up can never overtake
// it. The takeover judges that a workspace runs nothing when it adopts it,
// and the stand-down follows only once the rest of the adoption is done: on
// 2026-11-25 at the 0.573.1 handover that rest took nine seconds, a merge's
// pick brought the workspace's session up meanwhile, and the stand-down took
// the shim the pick had just spawned for the survivor and stopped it under
// its ForkSession, failing the merge. Under the gate, a client the fleet
// already holds was installed by this daemon's own start or adoption, so it
// is no survivor and keeps serving; only a listener the fleet holds no
// client for is one.
func (f *Fleet) StandDownInert(ctx context.Context, ws ids.WorkspaceID) (int, bool, error) {
	gate := f.startGate(ws)
	gate.Lock()
	defer gate.Unlock()
	if client, ok := f.Client(ws); ok {
		f.logFor(ctx, ws).Info(opFleetRollout, "the workspace's shim is this daemon's own; it is no inert survivor and keeps serving", dlog.Context{
			dlog.KeyWorkspaceID: string(ws), "shim_pid": client.PID(),
		})
		return 0, false, nil
	}
	client, adopted, err := f.adoptInert(ctx, ws)
	if err != nil || !adopted {
		return 0, false, err
	}
	pid := client.PID()
	if err := f.StandDown(ctx, ws); err != nil {
		return pid, false, fmt.Errorf("workspace: stand down the inert survivor of %q: %w", ws, err)
	}
	return pid, true, nil
}

// StandDownFinished stands down the shim a FINISHED workspace still has: its
// finish's stop failed, the daemon making it ended first, or the shim was being
// adopted as the finish looked for one to stop. It answers the shim's pid and
// true once it is stood down, and false, standing nothing down, when none
// listens, or when the workspace is open again or purged.
//
// THIS DAEMON'S OWN IS STOPPED AS ITS FINISH STOPS IT (Stop), and a stop under
// way is waited for: a shim still ending is not a leftover to dial. For any
// other NOTHING IS CLAIMED OR HELD: a finished workspace is served by nobody
// (workspacestate.ErrFinished).
//
// THE CALLER HOLDS THE WORKSPACE'S STARTS (HoldStarts), so a reopen's start
// waits for it, and never has its own shim taken for the leftover.
func (f *Fleet) StandDownFinished(ctx context.Context, ws ids.WorkspaceID) (int, bool, error) {
	record, err := f.deps.DB.Workspace(ctx, ws)
	if errors.Is(err, statepkg.ErrNotFound) {
		// PURGED SINCE THE CALLER READ IT, which ended its session first.
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("workspace: stand down the leftover shim of %q: %w", ws, err)
	}
	if !record.Finished {
		return 0, false, nil
	}
	held, holding := f.Client(ws)
	// NOT StandDown, which records a cut turn for the next daemon to carry on:
	// nothing of a finished workspace goes on.
	if err := f.Stop(shimlife.WithStandDown(ctx, shimlife.StandDownKill), ws, true); err != nil {
		return 0, false, fmt.Errorf("workspace: stand down the leftover shim of %q: %w", ws, err)
	}
	if holding {
		return held.PID(), true, nil
	}
	client, _, err := f.dialListener(ctx, f.deps.Log.Global().With(dlog.Context{dlog.KeyWorkspaceID: string(ws)}), record, "finished_leftover")
	if err != nil {
		return 0, false, fmt.Errorf("workspace: stand down the leftover shim of %q: %w", ws, err)
	}
	if client == nil {
		return 0, false, nil
	}
	// ARMED BEFORE THE KILL, as teardown arms it: the exit is one this daemon
	// ordered.
	client.StandDown()
	if err := client.Kill(ctx, shimclient.KillAttribution{
		Actor: "workspace.stand_down_finished", Reason: "its workspace is finished and no daemon holds it",
	}); err != nil {
		return client.PID(), false, fmt.Errorf("workspace: stand down the leftover shim of %q: %w", ws, err)
	}
	return client.PID(), true, nil
}

// dialListener dials the shim listening on RECORD's socket, WHY naming whose
// it is, answering its socket too. No client is answered when none listens; a
// socket that cannot be probed is an error, never read as absent.
func (f *Fleet) dialListener(ctx context.Context, log dlog.Logger, record workspacestate.Workspace, why string) (shimclient.Client, string, error) {
	socketPath, socket, socketErr := shimsocket.NewestLive(f.socketProbe, f.deps.SocketPath(record.ID))
	switch socket {
	case shimsocket.StateLive:
	case shimsocket.StateUndetermined:
		return nil, "", fmt.Errorf("the socket probe could not tell: %v", socketErr)
	default:
		log.Debug(opFleetRollout, "no shim listens on the workspace's socket", dlog.Context{
			"socket": socketPath, "socket_state": socket.String(), "reason": why,
		})
		return nil, "", nil
	}
	client, err := f.adoptBounded(ctx, log, record.ID, record.Dir, socketPath, why)
	return client, socketPath, err
}

// adoptInert holds WS's inert survivor, StandDownInert's adoption, answering
// false, holding nothing, when no listener is there. It runs under the
// workspace's start gate, with no client held.
func (f *Fleet) adoptInert(ctx context.Context, ws ids.WorkspaceID) (shimclient.Client, bool, error) {
	record, err := f.deps.DB.Workspace(ctx, ws)
	if err != nil {
		return nil, false, fmt.Errorf("workspace: adopt the inert survivor of %q: %w", ws, err)
	}
	log, err := f.deps.Log.Workspace(record.Dir)
	if err != nil {
		return nil, false, fmt.Errorf("workspace: adopt the inert survivor of %q: resolve the workspace log sink: %w", ws, err)
	}
	log = log.With(dlog.Context{dlog.KeyWorkspaceID: string(ws)})
	client, socketPath, err := f.dialListener(ctx, log, record, "inert_survivor")
	if err != nil {
		return nil, false, fmt.Errorf("workspace: adopt the inert survivor of %q: %w", ws, err)
	}
	if client == nil {
		return nil, false, nil
	}
	// THE CLAIM COMES BEFORE THE MAP WRITE, as AdoptParked's does: a refused
	// claim leaves no half-adoption, and the dialed link is let go, never
	// killed.
	if err := f.claimServing(ctx, log, ws); err != nil {
		client.Detach()
		log.Info(opFleetRollout, "let go of the dialed inert survivor after a refused claim; the process keeps running", dlog.Context{
			"shim_pid": client.PID(), "socket": socketPath,
		})
		return nil, false, fmt.Errorf("workspace: adopt the inert survivor of %q: %w", ws, err)
	}
	if err := f.hold(ctx, log, ws, &live{client: client}); err != nil {
		return nil, false, fmt.Errorf("workspace: adopt the inert survivor of %q: %w", ws, err)
	}
	log.Info(opFleetRollout, "adopted the inert survivor nobody served", dlog.Context{"shim_pid": client.PID(), "socket": socketPath})
	return client, true, nil
}

// RaiseCarriedColdGate raises a carried cold gate over the parked shim a
// FRESH BOOT already adopted: a restart's replacement dials every surviving
// shim in its boot, parked ones included, and the gate -- daemon memory --
// comes across in the carry the outgoing daemon wrote. A workspace this
// daemon holds no shim for has nothing to raise the gate over.
func (f *Fleet) RaiseCarriedColdGate(ctx context.Context, ws ids.WorkspaceID, cold *conversationv1.SessionCold) error {
	if cold == nil {
		return fmt.Errorf("workspace: raise the carried cold gate of %q: no cold facts", ws)
	}
	if _, ok := f.Client(ws); !ok {
		return fmt.Errorf("workspace: raise the carried cold gate of %q: no shim is held for the workspace", ws)
	}
	record, err := f.deps.DB.Workspace(ctx, ws)
	if err != nil {
		return fmt.Errorf("workspace: raise the carried cold gate of %q: %w", ws, err)
	}
	session, _, err := f.deps.DB.Session(ctx, ws)
	if err != nil {
		return fmt.Errorf("workspace: raise the carried cold gate of %q: read the session record: %w", ws, err)
	}
	f.standCarriedColdGate(ws, session.VendorSessionID, cold, spawnRootFor(f.deps.Accounts, record.Dir, session))
	f.deps.Log.Global().With(dlog.Context{dlog.KeyWorkspaceID: string(ws)}).Info(opFleetRollout,
		"raised the carried cold gate over the adopted parked shim; the gate stands on this daemon", dlog.Context{
			"vendor_session_id": session.VendorSessionID,
		})
	return nil
}

// standCarriedColdGate stands a carried cold gate on this daemon over a held
// parked shim: whichever path adopted the shim, the gate is raised the one
// way.
//
// THE LINK IS RESTATED, as the park restates it: no session runs behind a
// parked shim, and without it the surfaces draw whatever link they last knew
// over the gate the user has to answer.
func (f *Fleet) standCarriedColdGate(ws ids.WorkspaceID, vendorSessionID string, cold *conversationv1.SessionCold, configDir string) {
	f.deps.Sinks.Footer.OnLink(ws, shimclient.LinkConnected)
	f.deps.Sinks.Topbar.OnLink(ws, shimclient.LinkConnected)
	f.deps.Sinks.Sidebar.OnLink(ws, shimclient.LinkConnected)
	f.raiseColdGate(ws, vendorSessionID, cold, configDir, RaiseStanding)
	f.publishHost(ws)
}

// StandDown is the rollout's stand-down: end the session, then stop the
// process, forced. It is KillSession under the name the rollout's contract
// gives it, so a handover that must stop a workspace it cannot transfer takes
// the same path -- watcher told first, terminals written, then the process --
// as every other stand-down in the daemon.
//
// THE ASK LEAVES THE KILL ITS ROOM (shimclient.GracefulKillBound) inside the
// caller's bound. An ask that hung to the bound's end left the kill no time to
// see the process go: a shim that was stopped was reported as one still
// running, and the faults that end with a shim stayed open.
func (f *Fleet) StandDown(ctx context.Context, ws ids.WorkspaceID) error {
	ctx = shimlife.WithStandDown(ctx, shimlife.StandDownHandover)
	f.oweCutTurn(ctx, ws)
	ask, end := ctx, context.CancelFunc(func() {})
	if bound, bounded := ctx.Deadline(); bounded {
		ask, end = clock.System{}.WithDeadline(ctx, bound.Add(-shimclient.GracefulKillBound))
	}
	f.askForcedEnd(ask, ws)
	end()
	return f.Stop(ctx, ws, true)
}

// The fleet IS the rollout's shim fleet, the drain's stand and the verbs'
// session surface. The assertions are here so a signature drift is a compile
// error at the definition rather than a nil interface at the composition root.
var (
	_ rollout.ShimFleet = (*Fleet)(nil)
	_ rollout.Freeness  = (*fleetFreeness)(nil)
	_ drain.Freeness    = (*fleetFreeness)(nil)
	_ drain.Stand       = (*Fleet)(nil)
	_ Sessions          = (*Fleet)(nil)
)

// fleetFreeness adapts the fleet to the per-workspace freeness answer the
// rollout and the drain wait on. It is a distinct type because both of their
// Freeness interfaces take the workspace explicitly while the fleet's own
// AwaitFree is already that shape — the adapter exists only to name the
// contract, so a change to either side fails here.
type fleetFreeness struct{ fleet *Fleet }

// Freeness answers the rollout's and the drain's shared freeness contract.
func (f *Fleet) Freeness() *fleetFreeness { return &fleetFreeness{fleet: f} }

func (a *fleetFreeness) Free(ws ids.WorkspaceID) bool { return a.fleet.Free(ws) }

func (a *fleetFreeness) AwaitFree(ctx context.Context, ws ids.WorkspaceID) error {
	return a.fleet.AwaitFree(ctx, ws)
}

// RaiseColdGate draws the ordinary cold gate for a workspace whose resume
// answered `cold`. It is rollout.ColdGateFunc: the relaunch engine learns the
// cold facts and the fleet, which owns the gate's menu, is what serves them.
func (f *Fleet) RaiseColdGate(_ context.Context, ws ids.WorkspaceID, cold *conversationv1.SessionCold) error {
	if cold == nil {
		return fmt.Errorf("workspace: raise the cold gate on %q: no cold facts", ws)
	}
	record, err := f.deps.DB.Workspace(context.Background(), ws)
	if err != nil {
		return fmt.Errorf("workspace: raise the cold gate on %q: %w", ws, err)
	}
	session, _, err := f.deps.DB.Session(context.Background(), ws)
	if err != nil {
		return fmt.Errorf("workspace: raise the cold gate on %q: read the session record: %w", ws, err)
	}
	// The relaunched shim was spawned under spawnRootFor (Prelaunch), so the
	// gate serves that account's menu.
	f.raiseColdGate(ws, session.VendorSessionID, cold, spawnRootFor(f.deps.Accounts, record.Dir, session), RaiseJudged)
	return nil
}

// ProbeLock probes ONE workspace's shim-held kernel lock from its worktree. It
// is rollout.LockProbeFunc and boot's probe in one behavior, so the two cannot
// disagree about which lock a workspace's is or about what "could not tell"
// means.
func (f *Fleet) ProbeLock(workspaceDir string) (sessionlock.State, error) {
	return f.probe(f.deps.LockDir, workspaceDir)
}
