package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"sync"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/workspacestate"
)

// AN OPEN WORKSPACE WHOSE DIRECTORY IS GONE IS SETTLED IN ONE PLACE (owner
// ruling, 2026-10-06): recreated from its branch when there is one to restore
// from, and closed by the daemon only when there is nothing to restore -- the
// branch is gone too, or the workspace was merged (its tree removed on
// purpose). The boot's missing-directory step and the roster's publish both
// ask here. The publish used to close such a row outright, so a worktree
// deleted while the daemon ran was never recreated: on 2026-10-24 a cleanup of
// the worktrees closed dozens of workspaces whose branches all survived, and
// they left the roster with their merge queue entries.

// ErrWorktreeOwed refuses a session start in a workspace whose worktree is
// still owed (workspacestate.Workspace.WorktreeOwed).
var ErrWorktreeOwed = errors.New("workspace: the workspace still owes its worktree")

// SettleMissingDirectory settles the OPEN workspace ws, whose directory a stat
// found gone with statErr, answering whether it was recreated. Its row is read
// again first, and one closed meanwhile or owing a nuke is left as it is. Every outcome
// is recorded under op, the step that asked: a recreation and the ruled
// automatic close at INFO, a close that could not be written at ERROR. One
// another daemon may still hold is left alone (leftToAnother) until
// SettleLeftDirectories. A
// restore git could not perform is the restorer's own ERROR, and the row is
// then closed like an unrestorable one, so the caller finishes and an
// explicit open retries the restore and surfaces its failure. Only a failed
// read or close is returned as an error.
func (v *verbs) SettleMissingDirectory(ctx context.Context, op string, ws workspacestate.Workspace, statErr error) (bool, error) {
	log := v.deps.Log.Global()
	fields := dlog.Context{
		dlog.KeyWorkspaceID:  string(ws.ID),
		dlog.KeyWorkspaceDir: ws.Dir,
		"error":              statErr.Error(),
	}
	// THE SETTLE TAKES THE WORKSPACE'S DIRECTORY GATE (holdDirGate), so it
	// never restores beside an Open restoring the same directory.
	release, err := v.holdDirGate(ctx, log, op, ws.ID)
	if err != nil {
		return false, fmt.Errorf("settle the missing directory: %w", err)
	}
	defer release()
	// THE ROW IS READ AGAIN, AFTER THE STAT THAT FOUND THE DIRECTORY GONE.
	// The caller's row was read BEFORE that stat, and every teardown writes
	// its row first (a landing stamps merged_at and closes it, a nuke stamps
	// what it owes) and only then removes the tree. So a row read after the
	// stat carries the teardown that removed the directory, and a stale one
	// can never send a restore into a removal still holding the branch
	// (deploy 2026-11-17T00:29:50: `worktree add` met the branch at the
	// landing's `.removing` path, exit 128).
	fresh, err := v.deps.DB.Workspace(ctx, ws.ID)
	if err != nil {
		fields["cause"] = err.Error()
		log.Error(op, "could not read again the workspace whose directory is gone; it is left as it is", fields)
		return false, fmt.Errorf("read the missing-directory workspace %q again: %w", ws.ID, err)
	}
	ws = fresh
	// A WORKSPACE THAT OWES ITS WORKTREE IS LEFT FOR ITS OWED CREATE
	// (workspacestate.Workspace.WorktreeOwed): its directory was never made, so it is
	// neither restored nor closed here.
	if ws.WorktreeOwed() {
		log.Info(op, "the workspace's directory is not made yet because it still owes its worktree; it is left for its owed create", fields)
		return false, nil
	}
	if ws.Finished {
		log.Info(op, "the workspace directory is gone and the workspace was closed meanwhile; it is left closed", fields)
		return false, nil
	}
	// A WORKSPACE THAT OWES A NUKE IS LEFT FOR THE NUKE: its tree is gone
	// because the nuke set it aside, and restoring it from the branch the
	// nuke has yet to delete would bring back what is being destroyed.
	if ws.PurgeOwedAt != nil {
		log.Info(op, "the workspace directory is gone because a nuke is under way; it is left for the nuke to finish", fields)
		return false, nil
	}
	if v.leftToAnother(ctx, log, op, ws, fields) {
		return false, nil
	}
	// THE DIRECTORY IS STATTED AGAIN, UNDER THE GATE. An Open that held the
	// gate first may have restored it, and a `worktree add` into the
	// directory it made would fail and close the workspace it just brought
	// back. The views are bound and the naming published here all the same,
	// as a restore does, so a recreated answer always means a bound
	// workspace, whoever brought the directory back.
	if _, err := os.Stat(ws.Dir); err == nil {
		wsLog := v.deps.Log.WorkspaceOrCentral(ws.Dir).With(dlog.Context{dlog.KeyWorkspaceID: string(ws.ID)})
		if err := v.bringUpViewsAlone(ctx, wsLog, ws); err != nil {
			return false, fmt.Errorf("bring up the views of %q, restored meanwhile: %w", ws.ID, err)
		}
		log.Info(op, "the workspace directory was gone and was restored meanwhile; its views are bound", fields)
		return true, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		fields["cause"] = err.Error()
		log.Error(op, "could not tell again whether the workspace directory is gone; it is left as it is", fields)
		return false, fmt.Errorf("stat the missing-directory workspace %q again: %w", ws.ID, err)
	}
	// A REPOSITORY'S LEAD STAYS OPEN, its main checkout gone or not (owner
	// ruling, 2026-12-05): there is no branch to restore the checkout from,
	// and the lead is never closed. The repository itself is gone, which the
	// boot's retirement of gone repositories settles (wsm.ForgetRepository).
	if ws.Leads == workspacestate.SpaceRepository {
		log.Error(op, "the repository's main checkout is gone; its lead stays open until the repository is retired", fields)
		return false, nil
	}
	restored, err := v.RestoreMissingWorktree(ctx, op, ws)
	if restored {
		log.Info(op, "the workspace directory was gone; its worktree was recreated from its branch", fields)
		return true, nil
	}
	if err != nil {
		fields["restore_error"] = err.Error()
	}
	// A WORKSPACE WHOSE DIRECTORY IS GONE FOR GOOD IS ABANDONED: nothing is
	// left of its worktree to deliver or land.
	if err := v.deps.DB.MarkFinished(ctx, ws.ID, workspacestate.Finish{At: v.now(), By: workspacestate.FinishByDaemon, Outcome: workspacestate.OutcomeAbandoned}); err != nil {
		fields["cause"] = err.Error()
		log.Error(op, "a workspace whose directory is gone could not be finished", fields)
		return false, fmt.Errorf("finish the missing-directory workspace %q: %w", ws.ID, err)
	}
	log.Info(op, "the workspace directory is gone; the workspace is finished as abandoned", fields)
	return false, nil
}

// leftToAnother reports whether WS, an open workspace whose directory is gone,
// is not this daemon's to settle yet, and notes it for SettleLeftDirectories:
//
//   - A rename's move is under way. The directory went where the move puts it,
//     and only the end of the move, or its finish after a crash, says where
//     that is. Restored at the old place, the
//     workspace would have two worktrees, and the move could not end.
//   - Another daemon still serves it. A daemon that joined an older one draws
//     the whole roster, the workspaces the older one is working in included, and
//     finishing one of those took it out from under the daemon running it.
//
// A read that cannot tell is recorded at ERROR and leaves it alone too.
//
// IT IS NOTED BEFORE THE READS. A move that ends settles what was left alone
// after it (rollout's finishOnceLetGo), so a read that found the move under way
// was made before that settle, and the note is there for it.
func (v *verbs) leftToAnother(ctx context.Context, log dlog.Logger, op string, ws workspacestate.Workspace, fields dlog.Context) bool {
	v.leftDirs.add(ws.ID)
	move, owed, err := v.deps.DB.OwedMoveOf(ctx, ws.ID)
	var elder ids.InstanceID
	if err == nil && !(owed && move.Moving) {
		elder, err = v.deps.Sessions.ServedByElder(ctx, ws.ID)
	}
	switch {
	case err != nil:
		log.Error(op, "could not tell whether another daemon holds the workspace whose directory is gone; it is left as it is", dlog.WithCause(fields, err))
	case owed && move.Moving:
		log.Info(op, "the workspace directory is gone because a rename is moving it; it is left for the move to end", dlog.Merge(fields, dlog.Context{"to_dir": move.To.Dir}))
	case elder != "":
		log.Info(op, "the workspace directory is gone and another daemon still serves the workspace; it is left to that daemon", dlog.Merge(fields, dlog.Context{"serving_daemon": string(elder)}))
	default:
		v.leftDirs.remove(ws.ID)
		return false
	}
	return true
}

// leftDirs are the workspaces whose gone directory this daemon left alone
// (leftToAnother).
type leftDirs struct {
	mu  sync.Mutex
	all map[ids.WorkspaceID]bool
}

func (l *leftDirs) add(ws ids.WorkspaceID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.all == nil {
		l.all = map[ids.WorkspaceID]bool{}
	}
	l.all[ws] = true
}

func (l *leftDirs) remove(ws ids.WorkspaceID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.all, ws)
}

// take answers every one left, in order, and forgets them.
func (l *leftDirs) take() []ids.WorkspaceID {
	l.mu.Lock()
	defer l.mu.Unlock()
	left := slices.Sorted(maps.Keys(l.all))
	l.all = nil
	return left
}

// errLeftGone is what the stat that found a left directory gone comes to by the
// time it is judged again.
var errLeftGone = errors.New("the directory was gone when it was left alone")

// SettleLeftDirectories implements Verbs: every workspace whose gone directory
// was left alone is judged again, and the roster is published once more when
// there was one. One that cannot be read or settled is recorded, and the rest
// still are.
func (v *verbs) SettleLeftDirectories(ctx context.Context) {
	left := v.leftDirs.take()
	if len(left) == 0 {
		return
	}
	log := v.deps.Log.Global()
	for _, id := range left {
		ws, err := v.deps.DB.Workspace(ctx, id)
		if errors.Is(err, state.ErrNotFound) {
			log.Debug(opRegister, "a workspace whose gone directory was left alone was forgotten meanwhile", dlog.Context{dlog.KeyWorkspaceID: string(id)})
			continue
		}
		if err != nil {
			log.Error(opRegister, "could not read a workspace whose gone directory was left alone; the next boot settles it", dlog.WithCause(dlog.Context{dlog.KeyWorkspaceID: string(id)}, err))
			continue
		}
		// IT READS THE ROW AND THE DIRECTORY AGAIN ITSELF, binds the views of
		// one whose directory is back, and records its own failure.
		_, _ = v.SettleMissingDirectory(ctx, opRegister, ws, errLeftGone)
	}
	v.republishRegistry(ctx, log, opRegister)
}
