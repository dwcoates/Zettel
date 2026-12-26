package merge

import (
	"context"
	"errors"

	"zettel/daemon/internal/dlog"
)

// This file is the MAIN SYNC'S HOLD on a repository's target: the daemon's
// fast-forward of the main checkout to its upstream (internal/mainsync) and a
// merge landing in the same checkout must never run at once, since both move
// the one branch in the one worktree.
//
// THE QUEUE IS THE ONE WRITER OF THE TARGET, so the sync asks it. The hold is
// marked under mu FIRST, and only then is the durable queue read: a merge
// whose admission began before the mark has its entry in the queue already
// (an entry is enqueued before it is admitted), so the read finds it and the
// hold is refused; a merge admitted after the mark sees it and waits
// (admitFront). Neither order lets the two run together.
//
// A MERGE QUEUE LEAD'S LANDING IS NO ENTRY OF THE QUEUE, and one may be running
// that another daemon started, so the sync takes the main checkout's own lock as
// well (checkoutlock.go) and is refused while a landing holds it.

// HoldTargetForSync implements Orchestrator.
func (o *orchestrator) HoldTargetForSync(ctx context.Context, dir string) (func(), bool, error) {
	const op = "daemon.merge.sync_hold"
	repo, err := o.repoKeyFor(ctx, dir)
	if err != nil {
		return nil, false, err
	}
	o.mu.Lock()
	if o.running[repo] != nil || len(o.chains[repo]) > 0 || o.syncing[repo] {
		o.mu.Unlock()
		return nil, false, nil
	}
	o.syncing[repo] = true
	o.mu.Unlock()
	unmark := func() {
		o.mu.Lock()
		delete(o.syncing, repo)
		o.mu.Unlock()
		o.kick(repo)
	}
	entries, err := o.deps.DB.MergeQueue(ctx, repo)
	if err != nil {
		unmark()
		return nil, false, err
	}
	if len(admissible(inLine(entries))) > 0 {
		unmark()
		return nil, false, nil
	}
	lock, err := o.holdMainCheckout(ctx, repo, 0)
	if err != nil {
		unmark()
		if errors.Is(err, errMainCheckoutHeld) {
			o.deps.Log.Global().Info(op, "a landing is writing the main checkout; the main sync is refused", dlog.Context{"repo": string(repo), "cause": err.Error()})
			return nil, false, nil
		}
		return nil, false, err
	}
	o.deps.Log.Global().Debug(op, "a main sync holds the repository's target; no merge is admitted until it releases", dlog.Context{"repo": string(repo)})
	return func() { lock.LetGo(); unmark() }, true, nil
}
