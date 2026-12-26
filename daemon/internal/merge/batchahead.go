package merge

import (
	"context"
	"slices"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/logging/logsite"
)

// TWO BATCHES STAND READY AT ALL TIMES (owner ruling, 2026-12-25): the one at the
// head and one behind it, for as long as merges wait that a batch could take. A
// batch whose tests are being fixed is neither.
//
// EVERY BATCH BEHIND THE HEAD IS REBASED ONTO THE TARGET'S OWN TIP, never onto the
// batch ahead of it, whose tests are likelier to fail than to pass. Its conflicts
// are resolved while the head tests, and it is rebased again whenever the target
// moves. Only its tests and its landing wait for the head.
//
// ITS MERGES RUN THE HEAD'S OWN STEPS, as background runs (rebasewaiting.go): one
// merge at a time, up to the last one's tests (run.untilTestable).

// batchesWanted is how many batches stand ready while merges wait.
const batchesWanted = 2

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

// batchesShort reports whether MODE has fewer batches ready than batchesWanted,
// given the queue's stored ENTRIES.
func batchesShort(mode mergestate.QueueBatching, entries []mergestate.MergeQueueEntry) bool {
	ready := len(waitingBatches(mode, entries))
	if mode.Batch != nil {
		ready++
	}
	return ready < batchesWanted
}

// tendBatches has REPO's queue choose the batch it is short of and rebase the ones
// that wait, both beside whatever its head runs.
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
	if err == nil && len(entries) > 0 && batchesShort(mode, entries) {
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
	held, err := o.queueHeld(ctx, repo)
	if err != nil {
		return false, err
	}
	if held {
		if prepares, err := o.preparesBatch(ctx, repo); err != nil || !prepares {
			return false, err
		}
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
		// THE MERGE A REPAIR RETURNED IS LEFT TO THE HEAD: how its repair ended is
		// read from its record there, against the head its tests failed on.
		if !found || walk.ready || o.pendingResume(walk.next.Workspace) {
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
	out, err := r.upToItsTests(runCtx)
	moved, err := r.settleAhead(runCtx, out, err)
	o.redrawQueue(context.WithoutCancel(ctx), repo)
	// THE HEAD MAY WAIT FOR THIS VERY RUN (frontRebasing).
	o.kick(repo)
	return moved, err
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
		r.closeOpenRounds(settle, "abandoned")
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
