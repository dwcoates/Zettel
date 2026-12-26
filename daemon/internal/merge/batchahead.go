package merge

import (
	"context"
	"fmt"
	"slices"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/logging/logsite"
)

// EVERY BATCH BEHIND THE HEAD IS REBASED ONTO THE TARGET'S OWN TIP, never onto the
// batch ahead of it, whose tests are likelier to fail than to pass. Its conflicts
// are resolved while the head tests, and it is rebased again whenever the target
// moves or a merge is added to it. Only its tests and its landing wait for the head.
//
// ITS MERGES RUN THE HEAD'S OWN STEPS, as background runs (rebasewaiting.go): one
// merge at a time, up to the last one's tests (run.untilTestable).

// waitingBatches are the batches of MODE that wait behind the head with nothing of
// them repaired, given the queue's stored ENTRIES, in the order they take it: a
// fixed one first.
func waitingBatches(mode mergestate.QueueBatching, entries []mergestate.MergeQueueEntry) []mergestate.QueueBatch {
	var fixed, others []mergestate.QueueBatch
	for _, b := range mode.Repairing {
		switch {
		case !batchBackInLine(b, entries) || len(batchMembersIn(b, entries)) == 0:
		case b.Repaired:
			fixed = append(fixed, b)
		default:
			others = append(others, b)
		}
	}
	return append(fixed, others...)
}

// tendBatches has REPO's lead asked where its waiting merges go and the batches behind
// the head rebased, both beside whatever its head runs.
func (o *orchestrator) tendBatches(repo mergestate.RepoKey) {
	if !o.async {
		return
	}
	o.oncePerQueue(o.batchTending, repo, o.tendBatchesOnce)
}

// tendBatchesOnce is one tending of REPO, its failure recorded.
func (o *orchestrator) tendBatchesOnce(ctx context.Context, repo mergestate.RepoKey) {
	mode, err := o.deps.DB.QueueBatchingOf(ctx, repo)
	if err == nil && !mode.Enabled {
		return
	}
	var entries []mergestate.MergeQueueEntry
	if err == nil {
		entries, err = o.deps.DB.MergeQueue(ctx, repo)
	}
	var view batchView
	if err == nil {
		view, err = o.batchViewOf(ctx, repo, entries)
	}
	if err == nil && view.mayOffer(mode) {
		o.startBatchRound(repo)
	}
	for again := err == nil; again; {
		again, err = o.rebaseAhead(ctx, repo)
	}
	if err != nil {
		o.deployCheckFailedUnder(ctx, opBatching, dlog.Context{"repo": string(repo)},
			logsite.Msg("the batches behind the queue's head could not be got ready; the queue's next change tries again"), err)
	}
}

// rebaseAhead brings one merge of a batch waiting in REPO's queue onto what it
// stands on, and answers whether there may be another to bring.
func (o *orchestrator) rebaseAhead(ctx context.Context, repo mergestate.RepoKey) (bool, error) {
	hold, err := o.batchHoldOf(ctx, repo)
	if err != nil || hold.stopped {
		return false, err
	}
	mode, err := o.deps.DB.QueueBatchingOf(ctx, repo)
	if err != nil || !mode.Enabled {
		return false, err
	}
	entries, err := o.deps.DB.MergeQueue(ctx, repo)
	if err != nil {
		return false, err
	}
	for _, batch := range waitingBatches(mode, entries) {
		walk, found, err := o.walkOf(ctx, repo, batch, entries)
		if err != nil {
			return false, err
		}
		if !found || walk.ready {
			continue
		}
		// THE LAST MERGE, BACK FROM ITS REPAIR, IS LEFT TO THE HEAD: how its repair
		// ended is read from its record there, against the head its tests failed on.
		// With merges added behind it, it is no longer the one that tests, so nothing
		// is left to read (letRepairGo).
		if repaired := o.pendingResume(walk.next.Workspace); repaired && walk.last {
			continue
		}
		entry := entries[slices.IndexFunc(entries, func(e mergestate.MergeQueueEntry) bool { return e.Workspace == walk.next.Workspace })]
		if _, away := o.awayOf(entry); away {
			continue
		}
		moved, err := o.runAhead(ctx, repo, entry)
		if err != nil || moved {
			return moved, err
		}
	}
	return false, nil
}

// runAhead runs the merge of ENTRY, in a batch behind the head, up to its tests, and
// answers whether that changed anything. A workspace at work is waited for; one
// held by another lease offers its queue again once that changes (LeaseChanged).
func (o *orchestrator) runAhead(ctx context.Context, repo mergestate.RepoKey, entry mergestate.MergeQueueEntry) (bool, error) {
	ws := entry.Workspace
	// A CONFLICT TURN A RESTART LEFT RUNNING ends before its rebase is taken up.
	if waited, err := o.awaitTurns(ctx, ws); err != nil || waited {
		return waited, err
	}
	runCtx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	r := o.newBackgroundRun(runCtx, cancel, repo, ws, entry.EnqueuedAt.UnixMilli())
	r.source = entry.Source
	if !o.registerBackground(r) {
		return false, nil
	}
	defer close(r.finished)
	lease, err := o.deps.DB.AcquireLeaseAs(ctx, ws, o.ledgerOfEntry(entry), sessionstate.HolderMerge, sessionstate.PolicyHold)
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "repo": string(repo)}
	if other, held := heldByAnother(err); held {
		o.unregisterBackground(r)
		o.mu.Lock()
		o.leaseWaits[ws] = repo
		o.mu.Unlock()
		o.log(ctx, ws).Info(opBatching, "the merge's workspace is held by another lease; its batch is got ready once that lease changes", withField(fields, "holder", other.Holder.String()))
		return false, nil
	}
	if err != nil {
		o.unregisterBackground(r)
		return false, err
	}
	r.lease = lease
	o.deps.Queue.OnLeaseChanged(ws)
	if why := r.excludedUnderLease(); why != "" {
		r.giveBack(context.WithoutCancel(ctx))
		o.log(ctx, ws).Info(opBatching, "the merge's workspace cannot be rebased now; its batch is got ready at the queue's next change", withField(fields, "why", why))
		return false, nil
	}
	if err := o.letRepairGo(ctx, repo, ws, lease); err != nil {
		r.giveBack(context.WithoutCancel(ctx))
		return false, err
	}
	out, err := r.upToItsTests(runCtx)
	moved, err := r.settleAhead(runCtx, out, err)
	o.redrawQueue(context.WithoutCancel(ctx), repo)
	// THE HEAD MAY WAIT FOR THIS VERY RUN (frontRebasing).
	o.kick(repo)
	return moved, err
}

// letRepairGo ends the record WS's merge, held under LEASE, was to resume its tests'
// repair from, when it has one: merges were added to its batch behind it, so the batch
// is tested whole by its last merge, and what the repair committed is judged there. The
// merge is then brought into its batch as any other is. The turn the repair displaced
// goes back to its workspace, held until LEASE is let go.
func (o *orchestrator) letRepairGo(ctx context.Context, repo mergestate.RepoKey, ws ids.WorkspaceID, lease sessionstate.Lease) error {
	o.mu.Lock()
	doc, resuming := o.resumes[ws]
	o.mu.Unlock()
	if !resuming {
		return nil
	}
	// THE DURABLE RECORD GOES FIRST: a daemon that ends between the two finds an
	// ordinary merge in line.
	if _, err := o.deps.DB.DropMergeProgress(ctx, lease.ID); err != nil {
		return fmt.Errorf("merge: dropping the repair record of %s, which merges were added behind: %w", ws, err)
	}
	o.mu.Lock()
	delete(o.resumes, ws)
	o.mu.Unlock()
	r := o.buildRun(ctx, func(error) {}, repo, ws, doc.QueuedMS)
	r.lease = lease
	r.restoreFrom(doc)
	r.closeOpenRounds(ctx, sessionstate.TabOutcomeSucceeded)
	r.resubmitDisplaced(ctx)
	o.log(ctx, ws).Info(opBatching, "merges were added behind a merge whose tests were fixed; it is brought into its batch, which is tested whole", dlog.Context{
		dlog.KeyWorkspaceID: string(ws), "repo": string(repo), "lease": string(lease.ID), "step": doc.Step})
	return nil
}

// upToItsTests is the background run's work: the steps of a merge at the head, which
// end before its tests (untilTestable).
func (r *run) upToItsTests(ctx context.Context) (outcome, error) {
	subject, err := r.o.resolveSubject(ctx, r)
	if err != nil {
		return outcome{}, err
	}
	r.mu.Lock()
	r.subject = subject
	r.mu.Unlock()
	if err := r.takeSession(ctx); err != nil {
		return outcome{}, err
	}
	if err := r.openLedger(ctx); err != nil {
		return outcome{}, err
	}
	return r.process(ctx)
}

// settleAhead ends a run ahead of the head on OUT and FAILED, its one end, and
// answers whether the batch moved. What fails the merge at the head fails it here,
// because the steps are the same; the rest of its batch goes on without it.
func (r *run) settleAhead(ctx context.Context, out outcome, failed error) (bool, error) {
	settle := context.WithoutCancel(ctx)
	o := r.o
	fields := dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "repo": string(r.repo), "lease": string(r.lease.ID)}
	cause := r.abandonedFor()
	switch {
	case r.exiting():
		r.standDownBackground(settle)
		return false, nil
	case cause != "":
		r.abandonTerminal(settle, cause)
	case (failed != nil || out.failed != "") && o.mergeDisabled(settle, r.ws):
		r.abortStandingRebase(settle, opDisabled, fields, true)
		r.closeOpenRounds(settle, sessionstate.TabOutcomeAbandoned)
		r.giveBack(settle)
		o.log(settle, r.ws).Info(opDisabled, "the workspace was disabled while its merge was rebased ahead of its batch's turn; the merge waits in line", fields)
	case failed != nil:
		r.end(ctx, failed)
	case out.failed != "":
		return true, r.finish(settle, out)
	case out.alreadyOn != "":
		// THE TARGET CARRIES IT: it leaves its batch and concludes at the head.
		_, err := o.updateBatching(settle, r.repo, func(m *mergestate.QueueBatching) error {
			leaveQueueBatch(m, r.ws)
			if !slices.Contains(m.Ending, r.ws) {
				m.Ending = append(m.Ending, r.ws)
			}
			return nil
		})
		r.giveBack(settle)
		return err == nil, err
	default:
		r.giveBack(settle)
	}
	return true, nil
}

// batchNamed answers the batch of MODE called NAME, at the head or behind it, nil
// for none.
func batchNamed(mode *mergestate.QueueBatching, name string) *mergestate.QueueBatch {
	if mode.Batch != nil && mode.Batch.Name == name {
		return mode.Batch
	}
	for i := range mode.Repairing {
		if mode.Repairing[i].Name == name {
			return &mode.Repairing[i]
		}
	}
	return nil
}

// batchMemberOf answers WS's place in the batch of MODE that holds it, nil for none.
func batchMemberOf(mode *mergestate.QueueBatching, ws ids.WorkspaceID) *mergestate.BatchMember {
	batch := mode.BatchOf(ws)
	if batch == nil {
		return nil
	}
	return &batch.Members[slices.IndexFunc(batch.Members, func(m mergestate.BatchMember) bool { return m.Workspace == ws })]
}
