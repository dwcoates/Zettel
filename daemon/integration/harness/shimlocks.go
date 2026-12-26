package harness

import (
	"context"
	"fmt"
	"path/filepath"

	"zettel/daemon/internal/sessionlock"
)

// HeldShimLocks answers the lock files of KIND ("workspace" or "session") in
// LOCKDIR whose kernel lock is held. A live shim holds one of each itself: the
// `shim-lock` it spawns takes the lock on the shim's own open file and exits,
// so no process but the shim shows that a lock is held.
func HeldShimLocks(lockDir, kind string) ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(lockDir, kind+"-*.lock"))
	if err != nil {
		return nil, fmt.Errorf("list the %s locks in %s: %w", kind, lockDir, err)
	}
	var held []string
	for _, path := range paths {
		state, err := sessionlock.Probe(path)
		if err != nil {
			return nil, err
		}
		if state == sessionlock.StateHeld {
			held = append(held, path)
		}
	}
	return held, nil
}

// AwaitShimLockFree waits in the kernel until the lock at PATH is let go, and
// answers an error when CTX ends first. It waits rather than probes because the
// sidecar takes a free lock for an instant to read it, which one probe would
// report as a shim still holding it.
func AwaitShimLockFree(ctx context.Context, path string) error {
	state, err := sessionlock.AwaitFree(ctx, path)
	if err != nil {
		return err
	}
	if state != sessionlock.StateFree {
		return fmt.Errorf("the lock %s is still %s: %w", path, state, context.Cause(ctx))
	}
	return nil
}
