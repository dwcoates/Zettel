package merge

import (
	"context"
	"errors"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/wsm"
)

// This file is a merge whose workspace is DISABLED (zettel.v1
// .SetWorkspaceDisabled): it runs no session, so nothing could resolve the
// merge's conflicts or fix its failing tests.
//
//   - THE MERGE KEEPS ITS PLACE IN LINE AND IS SKIPPED until the workspace is
//     enabled, as one at its cold gate is. The queue reads the workspace's own
//     record with the entry (wsm.MergeQueueEntry.Disabled), never a mark of its
//     own, so the two cannot disagree: it is not admitted, not rebased behind a
//     landing, given no repair, and its cold gate is not answered.
//   - A MERGE BEING WORKED ON GOES BACK TO ITS PLACE (CauseDisabled) and runs
//     again from its start. A failure that reaches its end first, the refused
//     session or the turn the disable ended, is no failure of the merge
//     (putBackDisabled, giveBackDisabled).
//   - AN ENABLE TAKES IT UP AGAIN: its standing cold gate is answered, its
//     repair starts, and the queue looks at its line.
//
// Before this (2026-12-24) every landing rebased the disabled merges behind it,
// and each that conflicted left the queue as failed.

// opDisabled is every record of a merge whose workspace is disabled.
const opDisabled = "daemon.merge.disabled"

// DisabledChanged is told WS was disabled or enabled, once it is recorded. It
// is applied in order with WS's cold gate's edges, off the caller's goroutine.
func (o *orchestrator) DisabledChanged(ws ids.WorkspaceID, disabled bool) {
	kind := edgeEnabled
	if disabled {
		kind = edgeDisabled
	}
	o.queueColdGateEdge(coldGateEdge{ws: ws, kind: kind})
}

// mergeDisabled reports whether WS's merge stands in a queue with its
// workspace disabled. A read that fails is recorded at ERROR and answers
// false, so the merge goes on as an enabled one does.
func (o *orchestrator) mergeDisabled(ctx context.Context, ws ids.WorkspaceID) bool {
	repo, err := o.queueOf(ctx, ws)
	if _, refused := Refused(err); refused {
		return false
	}
	if err == nil {
		var entry wsm.MergeQueueEntry
		if entry, err = o.entryOf(ctx, repo, ws); err == nil {
			return entry.Disabled
		}
	}
	if !errors.Is(err, errNoQueueEntry) {
		o.log(ctx, ws).Error(opDisabled, "could not read whether the merge's workspace is disabled; the merge is treated as an enabled one's", dlog.Context{
			dlog.KeyWorkspaceID: string(ws), "error": err.Error()})
	}
	return false
}

// workspaceDisabled puts the merge WS is being worked on back at its place.
func (o *orchestrator) workspaceDisabled(ctx context.Context, ws ids.WorkspaceID) {
	repo, ok := o.coldGateQueue(ctx, ws, "disabled")
	if !ok {
		return
	}
	log, fields := o.log(ctx, ws), dlog.Context{dlog.KeyWorkspaceID: string(ws), "repo": string(repo)}
	worked := false
	err := o.lineWrite(repo, func() error {
		entry, err := o.entryOf(ctx, repo, ws)
		if err != nil {
			return err
		}
		o.mu.Lock()
		defer o.mu.Unlock()
		r, running := o.runsByWorkspace[ws]
		_, pending := o.resumes[ws]
		// A MERGE THAT STEPPED ASIDE IS OUT OF LINE though its run still lets
		// go: it is left to its repair, which is not started while the
		// workspace is disabled (armRepairs).
		worked = (running && !r.background && entry.State != wsm.MergeRemediating) || (pending && entry.State == wsm.MergeAdmitted)
		// THE RUN IS CLAIMED UNDER THE LINE LOCK, as a cold gate's raise claims
		// it (coldGateRaised), so it does not step aside once this read it.
		if running && !r.background && !r.suspending && r.abandonedBy == "" && entry.State == wsm.MergeAdmitted {
			r.abandonedBy = CauseDisabled
		}
		return nil
	})
	if errors.Is(err, errNoQueueEntry) {
		log.Debug(opDisabled, "the disabled workspace's merge left its queue first", fields)
		return
	}
	if err != nil {
		log.Error(opDisabled, "could not read the merge of a disabled workspace", withField(fields, "error", err.Error()))
		return
	}
	if worked {
		err := o.dequeue(ctx, ws, CauseDisabled)
		if errors.Is(err, errMergeHandedOn) {
			log.Info(opDisabled, "the workspace was disabled after its merge was handed on; the daemon that owns the merge skips it", withField(fields, "cause", err.Error()))
			return
		}
		if err != nil {
			log.Error(opDisabled, "could not put the merge of a disabled workspace back at its place in line", withField(fields, "error", err.Error()))
			return
		}
	}
	log.Info(opDisabled, "the workspace is disabled; its merge keeps its place in line and is skipped until it is enabled", withField(fields, "worked_on", worked))
	o.redrawAndKick(ctx, repo, ws)
}

// workspaceEnabled takes WS's merge up again where it stands.
func (o *orchestrator) workspaceEnabled(ctx context.Context, ws ids.WorkspaceID) {
	// An answer the disable refused is no answer spent.
	o.coldMu.Lock()
	delete(o.coldFailed, ws)
	o.coldMu.Unlock()
	repo, ok := o.coldGateQueue(ctx, ws, "enabled")
	if !ok {
		return
	}
	log, fields := o.log(ctx, ws), dlog.Context{dlog.KeyWorkspaceID: string(ws), "repo": string(repo)}
	entry, err := o.entryOf(ctx, repo, ws)
	if errors.Is(err, errNoQueueEntry) {
		log.Debug(opDisabled, "the enabled workspace's merge left its queue first", fields)
		return
	}
	if err != nil {
		log.Error(opDisabled, "could not read the merge of an enabled workspace; it is taken up at the queue's next look", withField(fields, "error", err.Error()))
		return
	}
	log.Info(opDisabled, "the workspace is enabled; its merge is taken up again at its place in line", withField(fields, "cold_gated", entry.ColdGated))
	if entry.ColdGated {
		// The mark goes when no gate stands; a gate that stands is answered.
		o.recoverColdGated(ctx, repo, entry)
		if marked, err := o.entryOf(ctx, repo, ws); err == nil && marked.ColdGated {
			o.compactQueuedColdGate(ctx, ws, true)
		}
	}
	o.redrawAndKick(ctx, repo, ws)
}

// redrawAndKick starts the repairs whose slot WS's change granted, republishes
// REPO's queue and has it looked at.
func (o *orchestrator) redrawAndKick(ctx context.Context, repo wsm.RepoKey, ws ids.WorkspaceID) {
	o.armRepairs(ctx, repo)
	if err := o.republishQueue(ctx, repo); err != nil {
		o.log(ctx, ws).Error(opDisabled, "could not republish the queue of a workspace disabled or enabled", dlog.Context{
			dlog.KeyWorkspaceID: string(ws), "repo": string(repo), "error": err.Error()})
	}
	o.kick(repo)
}

// putBackDisabled ends a run at the head that failed for WHY while its
// workspace is disabled: the merge goes back to its place, and it answers true.
// A run whose workspace is enabled is left to its failure.
func (r *run) putBackDisabled(ctx context.Context, why string) bool {
	if r.background || !r.o.mergeDisabled(ctx, r.ws) {
		return false
	}
	r.o.log(ctx, r.ws).Info(opDisabled, "the merge needed its workspace's session, which is disabled; it goes back to its place in line", dlog.Context{
		dlog.KeyWorkspaceID: string(r.ws), "repo": string(r.repo), "cause": why})
	r.abandonTerminal(ctx, CauseDisabled)
	return true
}

// giveBackDisabled ends a resolving rebase whose workspace was disabled under
// it: the merge returns to the line, skipped there. The rebase its repair
// worked on stays standing, so what is resolved is kept and the next run
// continues it (abortStandingRebase); any other is aborted.
func (r *run) giveBackDisabled(ctx context.Context) {
	o, log := r.o, r.o.log(ctx, r.ws)
	fields := dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "repo": string(r.repo)}
	r.abortStandingRebase(ctx, opDisabled, fields, true)
	r.closeOpenRounds(ctx, "abandoned")
	r.giveBack(ctx)
	log.Info(opDisabled, "the workspace was disabled while it resolved its merge's conflicts; the merge returns to the line", fields)
	if err := o.returnRemediated(ctx, r.ws, r.repo); err != nil {
		log.Error(opDisabled, "could not return the disabled workspace's merge to the line; it stays out of line, holding its slot, until the next boot", withField(fields, "error", err.Error()))
	}
}
