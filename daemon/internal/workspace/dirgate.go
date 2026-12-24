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
// the state root: one standing, empty directory per workspace, named by its id
// and removed by its purge (removeDirGate).
const directoryGatesDir = "directory-gates"

// dirGatePath is the directory whose kernel lock is WS's directory gate.
func (v *verbs) dirGatePath(ws ids.WorkspaceID) string {
	return filepath.Join(v.deps.StateDir, directoryGatesDir, string(ws))
}

// holdDirGate waits until this caller holds WS's DIRECTORY GATE and answers
// what gives it back. Whoever holds the gate is the only one that restores,
// opens or removes the workspace's directory. Its users are an Open, a
// registration that re-opens, the missing-directory settle, a retire, and a
// finish, which holds it until its worktree is gone (leaveTreeBehind).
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
	fields := dlog.Context{"workspace": string(ws), "gate": path}
	leave := v.dirGates.Lock(ws)
	// Mkdir and never MkdirAll: a state root that is gone is a failure, and is
	// not put back by a lock.
	for _, dir := range []string{filepath.Dir(path), path} {
		if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			leave()
			log.Error(op, "could not make the workspace's directory gate", dlog.WithCause(fields, err))
			return nil, fmt.Errorf("workspace %q: make its directory gate: %w", ws, err)
		}
	}
	release, err := recordlock.HoldDirectory(ctx, path, func() {
		log.Info(op, "another daemon is restoring or removing the workspace's directory; waiting for it to end", fields)
	})
	switch {
	case err != nil:
		leave()
		log.Error(op, "could not take the workspace's directory gate", dlog.WithCause(fields, err))
		return nil, fmt.Errorf("workspace %q: take its directory gate: %w", ws, err)
	case release == nil:
		leave()
		cause := context.Cause(ctx)
		log.Info(op, "the wait for the workspace's directory gate ended with its caller", dlog.WithCause(fields, cause))
		return nil, fmt.Errorf("workspace %q: wait for its directory gate: %w", ws, cause)
	}
	return func() {
		release()
		leave()
	}, nil
}

// removeDirGate removes the directory kept for WS's gate, as its purge's last
// step before the record goes. A purge owed refuses every open of the
// workspace (wsm.ErrPurgeOwed), so no one restores its directory again and the
// gate has nothing left to guard.
func (v *verbs) removeDirGate(ws ids.WorkspaceID) error {
	if err := os.Remove(v.dirGatePath(ws)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
