package workspace

import (
	"context"
	"errors"
	"fmt"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/restarttiming"
	"zettel/daemon/internal/shimlife"
)

// A NEW WORKSPACE'S SHIM IS SPAWNED WHILE THE CREATE IS STILL AT WORK. A shim
// takes about 0.2s to boot and needs nothing but the workspace's row, its
// directory and its recorded spawn facts; admitting the workspace, drawing the
// roster and composing the first prompt need no shim. So the create runs the
// two side by side (create.go), and starts the session once both are done.

// aheadSpawn is a shim spawned ahead of its session's start: when the spawn
// began, how long it took until the shim was held, and the close of the
// resource window opened over it, all of which the start it was spawned for
// counts as its own.
type aheadSpawn struct {
	began       time.Time
	took        time.Duration
	closeWindow func()
}

// end closes the spawn's resource window, for the start that took the shim up
// and for whatever lets the shim go before one does: a stop, a reap, a handover
// or a replacement. A session no shim was spawned ahead of has none to end.
func (a *aheadSpawn) end() {
	if a != nil {
		a.closeWindow()
	}
}

// SpawnAhead implements Sessions: it spawns the shim of WS, a workspace being
// created, and holds it with no session on it. The Start that follows finds it
// held and starts the session on it (reuseOrBringUp).
//
// IT DRAWS NOTHING. The workspace is not on the roster yet, and a fact pushed
// for a workspace the roster does not carry is an invariant violation there
// (sidebar logFor). So a failure is recorded and answered, never noted on a
// view: the create that asked for it fails, and undoes the workspace.
//
// IT RUNS UNDER THE START GATE, as every spawn does: a forget ends it, and the
// Start waits for it rather than spawning beside it. ANOTHER START MAY HAVE
// COME FIRST, since the workspace's row stands: the shim that start brought up
// is the workspace's, and nothing is spawned beside it.
func (f *Fleet) SpawnAhead(ctx context.Context, ws ids.WorkspaceID) error {
	gate := f.startGate(ws)
	gate.Lock()
	defer gate.Unlock()
	spawnCtx, done, err := f.enterStart(ctx, ws)
	if err != nil {
		return err
	}
	defer done()
	f.retireReaped(ws)
	if _, idle := f.idleHeld(ws); idle || f.Live(ws) {
		f.deps.Log.Global().Info(opBringUp, "another start brought up the new workspace's shim first; none is spawned ahead", dlog.Context{
			dlog.KeyWorkspaceID: string(ws), "held": idle,
		})
		return nil
	}
	f.markStarting(ws, true)
	defer f.markStarting(ws, false)
	cause, _ := shimlife.StartOf(ctx)
	fresh := cause != shimlife.StartFork
	ahead := &aheadSpawn{began: f.now(), closeWindow: f.openStartWindow(ws)}
	// THE WINDOW STAYS OPEN ONLY OVER A SHIM LEFT HELD: a spawn that failed or
	// panicked ends it here, and whoever takes or lets go the shim ends it after.
	held := false
	defer func() {
		if !held {
			ahead.end()
		}
	}()
	if err := endedByFence(spawnCtx, ws, f.spawnAhead(spawnCtx, ws, fresh, ahead)); err != nil {
		// A SPAWN ITS CREATE ENDED IS NO FAILED START: the create failed of
		// something else, or its caller went away, and no start was asked.
		if ctx.Err() != nil {
			return err
		}
		// A SPAWN THAT FAILED IS THE WHOLE OF A FAILED START: none follows it.
		timing := f.timing(ws, startKind(fresh, false))
		timing.since(restarttiming.SessionShim, ahead.began, err)
		timing.total(ahead.began, err)
		f.observeShimStart(ctx, ws, ahead.began, err)
		return err
	}
	held = true
	return nil
}

// spawnAhead is SpawnAhead's body, under the start gate: it holds the shim with
// AHEAD, once it has timed the spawn into it. FRESH says the session to come
// starts a new conversation rather than a fork's.
func (f *Fleet) spawnAhead(ctx context.Context, ws ids.WorkspaceID, fresh bool, ahead *aheadSpawn) error {
	settled := context.WithoutCancel(ctx) // see start
	record, err := f.deps.DB.Workspace(settled, ws)
	if err != nil {
		f.deps.Log.Global().Error(opBringUp, "could not read the workspace to spawn its shim ahead of its session", dlog.WithCause(dlog.Context{dlog.KeyWorkspaceID: string(ws)}, err))
		return fmt.Errorf("spawn a shim ahead for %q: %w", ws, err)
	}
	log, err := f.deps.Log.Workspace(record.Dir)
	if err != nil {
		f.deps.Log.Global().Error(opBringUp, "could not resolve the log sink of a workspace whose shim is spawned ahead of its session", dlog.WithCause(dlog.Context{dlog.KeyWorkspaceID: string(ws), "dir": record.Dir}, err))
		return fmt.Errorf("spawn a shim ahead for %q: resolve log sink: %w", ws, err)
	}
	log = log.With(dlog.Context{dlog.KeyWorkspaceID: string(ws)})
	session, _, err := f.deps.DB.Session(settled, ws)
	if err != nil {
		log.Error(opBringUp, "could not read the session record to spawn a shim ahead of its session", dlog.WithCause(nil, err))
		return fmt.Errorf("spawn a shim ahead for %q: read the session record: %w", ws, err)
	}
	configDir := accountRootFor(f.deps.Accounts, record.Dir, session)
	// THE SESSION'S HOST IDENTITY IS DECIDED HERE, as a start decides it
	// (timedStart), because the shim is stamped with it at its spawn; the start
	// that follows takes it from the held shim.
	hostSessionID, _ := f.startIdentity(ws, session, configDir, fresh)
	log = stampSession(log, hostSessionID)
	// THE SOURCE IS FRESH FOR A FORK TOO: a shim with no session yet is no
	// history source, and the start says what it becomes (reuseOrBringUp).
	client, path, err := f.bringUpClient(ctx, log, ws, record.Dir, f.deps.SocketPath(ws), configDir, hostSessionID, source{Fresh: true})
	if err != nil {
		return err
	}
	ahead.took = f.now().Sub(ahead.began)
	if err := f.hold(ctx, log, ws, &live{client: client, hostSessionID: hostSessionID, configDir: configDir, sessionAbsent: true, freshStart: true, ahead: ahead}); err != nil {
		return err
	}
	// THE SHIM IS HELD BEFORE THIS IS CHECKED, so the undo of the create the
	// panic fails finds it and stops it.
	if path != pathSpawned {
		panic(fmt.Sprintf("workspace: %q is being created, so nothing can be listening for it, yet its shim came by path %d and not by a spawn", ws, path))
	}
	log.Info(opBringUp, "spawned a new workspace's shim ahead of its session; it is held until the create starts the session on it", dlog.Context{
		"shim_pid": client.PID(), "took_ms": ahead.took.Milliseconds(),
	})
	return nil
}

// takeAhead answers the ahead spawn of WS's held shim and forgets it, so only
// the first start after the spawn is timed from it; nil when the shim held, if
// any, was not spawned ahead. It runs under the start gate.
func (f *Fleet) takeAhead(ws ids.WorkspaceID) *aheadSpawn {
	f.mu.Lock()
	defer f.mu.Unlock()
	session, ok := f.sessions[ws]
	if !ok {
		return nil
	}
	ahead := session.ahead
	session.ahead = nil
	return ahead
}

// shimAhead is a create's hold on the shim being spawned beside it.
type shimAhead struct {
	cancel context.CancelFunc
	done   chan struct{}
	// err is the spawn's outcome, written before done is closed.
	err error
}

// spawnShimAhead begins the spawn of WS's shim beside the create (SpawnAhead).
// The create waits for it (await) or, failing, ends it (abandon): no spawn
// outlives its create.
func (v *verbs) spawnShimAhead(ctx context.Context, ws ids.WorkspaceID) *shimAhead {
	ctx, cancel := context.WithCancel(ctx)
	ahead := &shimAhead{cancel: cancel, done: make(chan struct{})}
	inflight.Go(func() {
		defer close(ahead.done)
		ahead.err = v.spawnAheadTrapped(ctx, ws)
	})
	return ahead
}

// spawnAheadTrapped is the spawn on a goroutine of its own, where a panic is
// trapped as the create's own is: the create fails with it, undoes what it
// built, and the daemon panics again (trapCreatePanic).
func (v *verbs) spawnAheadTrapped(ctx context.Context, ws ids.WorkspaceID) (err error) {
	defer trapCreatePanic(&err)
	return v.deps.Sessions.SpawnAhead(ctx, ws)
}

// await waits for the spawn and answers how it ended.
func (a *shimAhead) await() error {
	<-a.done
	a.cancel()
	return a.err
}

// abandon ends the spawn of a create that failed with CAUSE, whatever the spawn
// has reached, and returns once nothing of it still runs. It answers CAUSE,
// joined with the spawn's panic when it panicked and CAUSE is not that panic:
// any other end of the spawn (a failure recorded where it happened, this
// cancellation, the workspace forgotten) is no news to a create that has
// already failed.
func (a *shimAhead) abandon(cause error) error {
	a.cancel()
	err := a.await()
	var panicked *CreatePanicError
	if errors.As(err, &panicked) && !errors.Is(cause, err) {
		return errors.Join(cause, err)
	}
	return cause
}
