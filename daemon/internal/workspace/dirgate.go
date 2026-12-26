package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/recordlock"
)

// directoryGatesDir is where the workspaces' directory gates are kept, under
// the state root: one empty directory per gate held, named by its workspace's id
// and removed as the gate is given back.
const directoryGatesDir = "directory-gates"

// dirGatePath is the directory whose kernel lock is WS's directory gate.
func (v *verbs) dirGatePath(ws ids.WorkspaceID) string {
	return filepath.Join(v.deps.StateDir, directoryGatesDir, string(ws))
}

// HoldDirectory implements Verbs: holdDirGate for the merge queue, whose
// landings finish workspaces and remove their worktrees themselves.
func (v *verbs) HoldDirectory(ctx context.Context, op string, ws ids.WorkspaceID) (func(), error) {
	return v.holdDirGate(ctx, v.deps.Log.Global(), op, ws)
}

// holdDirGate waits until this caller holds WS's DIRECTORY GATE and answers
// what gives it back. Whoever holds the gate is the only one that restores,
// opens, moves or removes the workspace's directory. Its users are an Open, a
// registration that re-opens, the missing-directory settle, a rename's owed
// move, a retire, a purge, and every end of a workspace, which holds it from
// before the workspace is finished until its worktree is gone: a finish
// (leaveTreeBehind), an intake's retirement, a creation's undo, and a landing
// (merge's holdClosing).
//
// THE GATE HOLDS ACROSS DAEMONS. During a handover two daemons run on one
// state root, and a finish on the older one frees the workspace's serving
// before its worktree is gone. The successor may then re-open the workspace,
// so a gate kept in one process alone would let it start a session in a tree
// the other is removing. It is therefore a mutex among this process's callers
// (dirGates) and then a kernel lock, which a daemon's death gives back.
//
// WS IS A REGISTERED WORKSPACE: its id names the directory kept for the gate.
//
// A failure is recorded here, once, under OP, and nothing is held.
func (v *verbs) holdDirGate(ctx context.Context, log dlog.Logger, op string, ws ids.WorkspaceID) (func(), error) {
	path := v.dirGatePath(ws)
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "gate": path}
	standDown := func() (func(), error) {
		cause := context.Cause(ctx)
		log.Info(op, "the wait for the workspace's directory gate ended with its caller", dlog.WithCause(fields, cause))
		return nil, fmt.Errorf("workspace %q: wait for its directory gate: %w", ws, cause)
	}
	leave, held := v.dirGates.LockContext(ctx, ws)
	if !held {
		return standDown()
	}
	// Mkdir and never MkdirAll: a state root that is gone is a failure, and is
	// not put back by a lock.
	if err := os.Mkdir(filepath.Dir(path), 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		leave()
		log.Error(op, "could not make the directory the workspaces' directory gates are kept in", dlog.WithCause(fields, err))
		return nil, fmt.Errorf("workspace %q: make room for its directory gate: %w", ws, err)
	}
	release, err := recordlock.HoldMadeDirectory(ctx, path, func() {
		log.Info(op, "another daemon is restoring or removing the workspace's directory; waiting for it to end", fields)
	})
	switch {
	case err != nil:
		leave()
		log.Error(op, "could not take the workspace's directory gate", dlog.WithCause(fields, err))
		return nil, fmt.Errorf("workspace %q: take its directory gate: %w", ws, err)
	case release == nil:
		leave()
		return standDown()
	}
	return func() {
		if err := release(); err != nil {
			// THE GATE IS GIVEN BACK ALL THE SAME; what is left is an empty
			// directory the next holder takes as it is.
			log.Error(op, "gave the workspace's directory gate back, and could not remove its directory", dlog.WithCause(fields, err))
		}
		leave()
	}, nil
}
