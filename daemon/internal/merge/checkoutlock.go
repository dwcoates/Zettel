package merge

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/recordlock"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/stateroot"
)

// This file is the MAIN CHECKOUT'S LOCK: every write this daemon makes to a
// repository's main checkout is made under it, taken through holdMainCheckout
// alone. The writers are a merge queue lead's landing (landingscript.go), a
// queued merge's own, its tag and its batch's included (holdTarget), the main sync
// (HoldTargetForSync) and the routing brief's commit (HoldCheckout).
//
// THE QUEUE'S MEMORY CANNOT KEEP THEM APART. A lead's landing may outlive the
// daemon that started it (landingscript.go), and the next one knows nothing of
// it. So the lock is the kernel's, and the landing's script holds it itself
// (recordlock.Inheritable): it is free once the script and everything it
// started have ended, however they did.
//
// A bin/land-direct.sh run by hand takes no lock and stays outside, and so do a
// repository's own lifecycle scripts, whatever they write.

// mainCheckoutWait is how long a landing waits for the main checkout's other
// writer. The longest is a landing the last daemon left running: one took 2.6s
// to 6.4s from its gate's pass to its record, measured in the daemon's log over
// the 30 hours before 2026-12-24, and it began before the wait did. 16s is 2.5
// times the worst.
const mainCheckoutWait = 16 * time.Second

// errMainCheckoutHeld says another writer held the main checkout for the whole
// wait.
var errMainCheckoutHeld = errors.New("another writer still holds the main checkout")

// mainCheckoutLock is the lock file of REPO's main checkout. It is keyed as the
// store spells the queue, so two spellings of one repository share it.
func (o *orchestrator) mainCheckoutLock(repo mergestate.RepoKey) string {
	return filepath.Join(o.lockDir, repoLockFile("checkout", canonicalKey(repo)))
}

// holdMainCheckout is THE ONE WAY TO WRITE REPO'S MAIN CHECKOUT: it answers the
// lock the write is made under, waiting up to WAIT for another writer to end
// (zero waits for none). One still writing then is errMainCheckoutHeld, naming
// the lock; a CTX that ended first answers its cause.
func (o *orchestrator) holdMainCheckout(ctx context.Context, repo mergestate.RepoKey, wait time.Duration) (*recordlock.Inheritable, error) {
	const op = "daemon.merge.main_checkout"
	path := o.mainCheckoutLock(repo)
	// The locks' directory lies in the state root, which is never put back.
	if err := stateroot.MkdirBelow(filepath.Dir(o.lockDir), o.lockDir, 0o755); err != nil {
		return nil, fmt.Errorf("merge: make the repository locks' directory: %w", err)
	}
	lock, err := recordlock.TryHoldInheritable(path)
	if err != nil {
		return nil, fmt.Errorf("merge: take the main checkout's lock: %w", err)
	}
	if lock != nil {
		return lock, nil
	}
	held := fmt.Errorf("merge: the main checkout's lock %s was not free within %s: %w", path, wait, errMainCheckoutHeld)
	if wait <= 0 {
		return nil, held
	}
	fields := dlog.Context{"repo": string(repo), "lock": path, "bound": wait.String()}
	o.deps.Log.Global().Info(op, "waiting for the main checkout's other writer to end", fields)
	began := o.deps.Now()
	bounded, stop := o.deps.Waits.WithTimeout(ctx, wait)
	defer stop()
	lock, err = recordlock.HoldInheritable(bounded, path, func() {})
	switch {
	case err != nil:
		return nil, fmt.Errorf("merge: wait for the main checkout's lock: %w", err)
	case lock == nil && ctx.Err() != nil:
		return nil, context.Cause(ctx)
	case lock == nil:
		return nil, held
	}
	o.deps.Log.Global().Info(op, "the main checkout's other writer ended", withField(fields, "waited_ms", o.deps.Now().Sub(began).Milliseconds()))
	return lock, nil
}

// HoldCheckout implements Orchestrator.
func (o *orchestrator) HoldCheckout(ctx context.Context, dir string) (func(), error) {
	repo, err := o.repoKeyFor(ctx, dir)
	if err != nil {
		return nil, err
	}
	lock, err := o.holdMainCheckout(ctx, repo, mainCheckoutWait)
	if err != nil {
		return nil, err
	}
	return lock.LetGo, nil
}
