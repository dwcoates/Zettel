package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/worktreedir"
	"zettel/daemon/internal/worktreereap"
	"zettel/logging/clock"
)

// envWorktreeReapIdle is the landed-worktree reaper's idle threshold: how long
// a worktree must have shown no activity before it is eligible. It is an
// OPERATOR knob, a Go duration; unset is worktreereap.DefaultIdleAfter.
const envWorktreeReapIdle = "ZETTEL_WORKTREE_REAP_IDLE"

// envWorktreeReapExpire is the reaper's expiry: how long a worktree that never
// lands may exist, over unbroken repository activity, before it is preserved
// and removed. It is an OPERATOR knob, a Go duration; unset is
// worktreereap.DefaultExpireAfter.
const envWorktreeReapExpire = "ZETTEL_WORKTREE_REAP_EXPIRE"

// envWorktreeReapClosedExpire is how long a CLOSED workspace's worktree may go
// untouched before it is preserved and removed. It is an OPERATOR knob, a Go
// duration; unset is worktreereap.DefaultClosedExpireAfter.
const envWorktreeReapClosedExpire = "ZETTEL_WORKTREE_REAP_CLOSED_EXPIRE"

// worktreeReapLockName is the sweep's cross-process lock, in the kernel-lock
// directory: two services never sweep at once.
const worktreeReapLockName = "worktree-reap.lock"

// worktreeSweepCompletedFile is when the last full sweep completed, under the
// state root's sweeps directory.
const worktreeSweepCompletedFile = "worktree-sweep.json"

// worktreeSweepCompletedPath is the ONE path of that record.
func worktreeSweepCompletedPath(sweepsDir string) string {
	return filepath.Join(sweepsDir, worktreeSweepCompletedFile)
}

// worktreeLockPath is the ONE path of the worktree lock the reaper sweeps
// under, so two services (an incumbent and its replacement) never sweep at
// once.
func worktreeLockPath(runDir string) string {
	return filepath.Join(runDir, worktreeReapLockName)
}

// resolveWorktreeReapIdle reads the idle threshold's override. Empty is the
// default; a malformed or non-positive value is a REFUSAL.
func resolveWorktreeReapIdle(value string) (time.Duration, error) {
	return resolveKnob(envWorktreeReapIdle, value, worktreereap.DefaultIdleAfter)
}

// resolveWorktreeReapExpire reads the expiry's override.
func resolveWorktreeReapExpire(value string) (time.Duration, error) {
	return resolveKnob(envWorktreeReapExpire, value, worktreereap.DefaultExpireAfter)
}

// resolveWorktreeReapClosedExpire reads the closed-workspace expiry's override.
func resolveWorktreeReapClosedExpire(value string) (time.Duration, error) {
	return resolveKnob(envWorktreeReapClosedExpire, value, worktreereap.DefaultClosedExpireAfter)
}

// buildWorktreeReaper builds the landed-worktree reaper from its three knobs.
// A refused knob is a BOOT FATAL, recorded here.
func buildWorktreeReaper(git worktreereap.Git, registry worktreereap.Registry, live func() ([]ids.WorkspaceID, error), runDir, sweepsDir string, log dlog.Logger) (*worktreereap.Reaper, error) {
	var (
		idle, expire, closedExpire time.Duration
		err                        error
	)
	if idle, err = resolveWorktreeReapIdle(os.Getenv(envWorktreeReapIdle)); err != nil {
		return nil, refusedWindow(log, err)
	}
	if expire, err = resolveWorktreeReapExpire(os.Getenv(envWorktreeReapExpire)); err != nil {
		return nil, refusedWindow(log, err)
	}
	if closedExpire, err = resolveWorktreeReapClosedExpire(os.Getenv(envWorktreeReapClosedExpire)); err != nil {
		return nil, refusedWindow(log, err)
	}
	reaper, err := worktreereap.New(worktreereap.Deps{
		Git:               git,
		Registry:          registry,
		LiveSessions:      live,
		Clock:             clock.System{},
		LockPath:          worktreeLockPath(runDir),
		CompletedPath:     worktreeSweepCompletedPath(sweepsDir),
		IdleAfter:         idle,
		ExpireAfter:       expire,
		ClosedExpireAfter: closedExpire,
		StartDelay:        worktreereap.DefaultStartDelay,
		Every:             worktreereap.DefaultEvery,
		// The leftovers lie where WorktreeDir makes worktrees.
		WorktreeParent: worktreedir.Parent,
		Log:            log,
	})
	if err != nil {
		return nil, fmt.Errorf("zettel-resources: build the landed-worktree reaper: %w", err)
	}
	log.Debug(opBuild, "the landed-worktree reaper is built", dlog.Context{
		"idle_after": idle.String(), "expire_after": expire.String(), "closed_expire_after": closedExpire.String(),
	})
	return reaper, nil
}

// refusedWindow records a refused reaper knob.
func refusedWindow(log dlog.Logger, err error) error {
	log.Error(opBuild, "a landed-worktree reaper window was refused", dlog.Context{"cause": err.Error()})
	return err
}
