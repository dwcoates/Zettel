package merge

import (
	"context"
	"fmt"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/logging/logsite"
)

// This file is the RESOLVING REBASE of a merge an earlier build left out of
// line, and the settling of a rebase standing in a merge's worktree.
//
// ONLY THE HEAD AND THE BATCHES CHOSEN BEHIND IT REBASE (owner rulings, 2026-12-25;
// batchahead.go): any other merge waiting in line keeps its base, and a head whose rebase conflicts
// resolves it where it stands (stepsAside). Until then every landing rebased every waiting merge, and each
// one that conflicted was handed to its own session, up to 11 at once
// (2026-12-24), most to be rebased again at the next landing.
//
// A MERGE ALREADY OUT OF LINE FOR SUCH A CONFLICT
// (mergestate.MergeAsideWaitingConflicts), recorded by the build before this ruling,
// is still brought home: its session resolves the conflict and it returns to
// the line (resolveWaiting). Nothing steps a merge aside so any more.
//
// THE REBASE HOLDS THE MERGE LEASE ONLY WHILE IT RUNS. A waiting sync merge's
// requester stays usable (no hold from enqueue); during its rebase the lease
// holds its prompts, because the rebase rewrites the worktree its session
// works in. The lease is released the moment the rebase settles. It records
// no progress: a resolving rebase a restart cut runs again from its start
// once the boot takes its slot back.

// excludedUnderLease answers why nothing of a background run may touch its
// worktree, or "" when the run may: it is read once the run holds its
// workspace's merge lease, so no prompt can start a turn after the read.
//
// NO WRITER BUT THE MERGE WHILE IT HOLDS THE TREE. The worktree's writers are
// its session's turn and detached work, which freeness answers for -- but
// only in the daemon that serves the workspace: a session handed to a
// successor is no session here, and reads free while it still writes
// (2026-11-15: an exiting daemon rebased a worktree whose conflict turn was
// still regenerating protobuf bindings in it, and git refused the rebase over
// the turn's changes). So a workspace this daemon does not serve is never
// rebased here, and one that is busy waits for a later round.
func (r *run) excludedUnderLease() string {
	if !r.o.deps.Standing.ServesWorkspace(r.ws) {
		return "this daemon no longer serves the workspace"
	}
	if !r.o.deps.Freeness.Free(r.ws) {
		return fmt.Sprintf("the workspace is busy: %v", r.o.deps.Freeness.Blockers(r.ws))
	}
	return ""
}

// rebaseInBackground is a waiting member's rebase proper.
func (r *run) rebaseInBackground(ctx context.Context, fields dlog.Context) backgroundEnd {
	notReady := logsite.Msg("a waiting merge's worktree is not ready to rebase; it keeps its base this round")
	const op = "daemon.merge.rebase_waiting"
	o, log := r.o, r.o.log(ctx, r.ws)
	subject, err := o.resolveSubject(ctx, r)
	if err != nil {
		return backgroundEnd{err: fmt.Errorf("could not resolve what the waiting merge lands: %w", err)}
	}
	r.mu.Lock()
	r.subject = subject
	r.mu.Unlock()
	targetBranch, err := r.git.CurrentBranch(ctx, subject.targetDir)
	if err != nil {
		return backgroundEnd{err: fmt.Errorf("merge: reading the branch checked out in %s: %w", subject.targetDir, err)}
	}
	tip, err := r.git.ResolveRef(ctx, subject.targetDir, "HEAD")
	if err != nil {
		return backgroundEnd{err: fmt.Errorf("merge: resolving %s's tip: %w", subject.targetDir, err)}
	}
	// A REBASE THE MERGE'S OWN REPAIR RESOLVED IS CONTINUED AND KEPT, before
	// the branch rebases onto the tip from its resolved commits (rebaseFrom).
	// Its worktree stands mid-rebase, so the requester's-own checks below
	// read only a worktree with no rebase standing.
	resolved, err := r.settleStandingRebase(ctx, tip)
	if err != nil {
		return backgroundEnd{err: err}
	}
	if resolved == nil {
		if skip := r.backgroundSkip(ctx); skip != "" {
			log.Log(dlog.LevelInfo, op, notReady, withField(fields, "why", skip))
			return backgroundEnd{}
		}
	}
	if err := r.takeSession(ctx); err != nil {
		return backgroundEnd{err: err}
	}
	if err := r.openLedger(ctx); err != nil {
		return backgroundEnd{err: err}
	}
	if resolved == nil {
		// A BRANCH THE TARGET ALREADY CONTAINS is left to the front, which
		// concludes it with nothing to land (alreadyOn).
		contained, err := r.landedOn(ctx, tip, targetBranch)
		if err != nil {
			return backgroundEnd{err: err}
		}
		if contained {
			return backgroundEnd{}
		}
	}
	switch {
	case resolved == nil:
		log.Info(op, "the merge holds the resolving-conflicts slot; it rebases onto the target's tip, its session resolving the conflicts", withField(fields, "onto", tip))
	default:
		log.Info(op, "a waiting merge's worktree holds the rebase its own conflict repair worked on; it is continued and kept, then rebased onto the target's tip", withField(fields, "onto", tip))
	}
	gaveUp, err := r.untilCommitted(ctx, tip, targetBranch, func() (*outcome, error) { return r.rebaseFrom(ctx, tip, targetBranch, resolved) })
	if err == nil && gaveUp == nil {
		log.Info(op, "the waiting merge stands on the target's new tip", fields)
	}
	return backgroundEnd{gaveUp: gaveUp, err: err}
}

// backgroundEnd is how a waiting member's rebase ended: an error, an outcome
// its conflict resolution gave up on, or neither when it settled.
type backgroundEnd struct {
	gaveUp *outcome
	err    error
}

// settleBackground lands a waiting member's rebase on its one end.
//
// THE DAEMON'S EXIT PUTS THE BRANCH BACK. A background rebase records nothing
// to resume from, so one the exit cut is aborted: the branch keeps its base
// and the member catches up at a later landing. Every other failure, and a
// conflict its session gave up on, ends the merge as it would at the front,
// because the rebase is the same step.
func (r *run) settleBackground(ctx context.Context, end backgroundEnd) {
	settle := context.WithoutCancel(ctx)
	switch {
	case r.exiting():
		r.standDownBackground(settle)
	case (end.err != nil || end.gaveUp != nil) && r.abandonedFor() == "" && r.o.mergeDisabled(settle, r.ws):
		r.giveBackDisabled(settle)
	case end.err != nil:
		r.end(ctx, end.err)
	case end.gaveUp != nil:
		_ = r.finish(settle, *end.gaveUp)
	default:
		r.giveBack(settle)
		if err := r.o.returnRemediated(settle, r.ws, r.repo); err != nil {
			r.o.log(settle, r.ws).Error(opRemediate, "could not return the merge whose resolving rebase settled to the line; it stays out of line, holding its slot, until the next boot",
				dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "repo": string(r.repo), "error": err.Error()})
		}
	}
}

// resolveWaiting is the resolving-conflicts slot's work for WS, a waiting
// merge whose background rebase conflicted: its RESOLVING REBASE, a background
// rebase whose session resolves its conflicts in place, after which the merge
// returns to the line (settleBackground). A workspace that is busy or held by
// another lease cannot be rebased now: the merge returns to the line at once,
// recorded at INFO, giving the slot on, and meets the conflict at the head.
func (o *orchestrator) resolveWaiting(ctx context.Context, repo mergestate.RepoKey, ws ids.WorkspaceID) {
	const op = "daemon.merge.rebase_waiting"
	log := o.log(ctx, ws)
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "repo": string(repo)}
	settle := context.WithoutCancel(ctx)
	giveUp := func(message logsite.Message) {
		log.Log(dlog.LevelInfo, op, message, fields)
		if err := o.returnRemediated(settle, ws, repo); err != nil {
			log.Error(op, "could not return the merge to the line; it stays out of line, holding its slot, until the next boot", withField(fields, "error", err.Error()))
		}
	}
	entry, err := o.entryOf(ctx, repo, ws)
	if err != nil {
		log.Error(op, "could not read the entry of the merge holding the resolving-conflicts slot; it stays out of line until the next boot", withField(fields, "error", err.Error()))
		return
	}
	queuedMS, err := enqueuedMS(entry)
	if err != nil {
		log.Error(op, "could not read when the merge holding the resolving-conflicts slot was queued; it stays out of line until the next boot", withField(fields, "error", err.Error()))
		return
	}
	runCtx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	r := o.newBackgroundRun(runCtx, cancel, repo, ws, queuedMS)
	r.source = entry.Source
	if !o.registerBackground(r) {
		giveUp(logsite.Msg("the merge holding the resolving-conflicts slot has another run in this daemon; it returns to the line"))
		return
	}
	defer close(r.finished)
	lease, err := o.deps.DB.AcquireLeaseAs(ctx, ws, o.ledgerOfEntry(entry), sessionstate.HolderMerge, sessionstate.PolicyHold)
	if other, held := heldByAnother(err); held {
		fields["holder"], fields["lease"] = other.Holder.String(), string(other.Lease)
		o.unregisterBackground(r)
		giveUp(logsite.Msg("the merge holding the resolving-conflicts slot has its workspace held by another lease; it returns to the line and meets the conflict at the head"))
		return
	}
	if err != nil {
		o.unregisterBackground(r)
		log.Error(op, "could not take the merge lease for the resolving rebase; the merge stays out of line until the next boot", withField(fields, "error", err.Error()))
		return
	}
	r.lease = lease
	o.deps.Queue.OnLeaseChanged(ws)
	if !o.deps.Standing.ServesWorkspace(ws) {
		// THE SLOT IS THE SERVING DAEMON'S: the workspace's merges went with
		// it, and its take-back there arms the slot again.
		r.giveBack(settle)
		log.Info(op, "the merge holding the resolving-conflicts slot belongs to a workspace this daemon no longer serves; the daemon that serves it takes up the slot", fields)
		return
	}
	if why := r.excludedUnderLease(); why != "" {
		fields["why"] = why
		r.giveBack(settle)
		giveUp(logsite.Msg("the merge holding the resolving-conflicts slot has a busy workspace; it returns to the line and meets the conflict at the head"))
		return
	}
	r.settleBackground(runCtx, r.rebaseInBackground(runCtx, fields))
}

// standDownBackground gives back what a waiting member's rebase holds when
// the daemon's exit cut it: the rebase standing in its worktree is aborted
// (abortStandingRebase), or left standing while its session's turn still
// works there.
func (r *run) standDownBackground(ctx context.Context) {
	const op = "daemon.merge.rebase_waiting"
	log := r.o.log(ctx, r.ws)
	fields := dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "lease": string(r.lease.ID)}
	if r.abortStandingRebase(ctx, op, fields, true) {
		log.Info(op, "the daemon's exit cut a waiting merge's rebase; it was aborted, and the branch keeps its base", fields)
	}
	r.giveBack(ctx)
}

// abortStandingRebase aborts the rebase a run left standing in its worktree,
// so the branch keeps its base, and reports whether one was aborted. It goes
// through the git client itself, because the run's own gate is stopped by the
// time a run is let go. A rebase the workspace's own turn still works under is
// left standing, recorded at INFO, for the next run to settle
// (settleStandingRebase). So is, when KEEPRESOLVED (the merge keeps its queue
// entry), the rebase its own conflict repair worked on, as its entry records
// it: only a rebase no repair worked on is a cut run's to abort. A rebase or
// an entry that cannot be read, and a rebase that cannot be aborted, are
// recorded at ERROR under OP with FIELDS, and left as git left them.
func (r *run) abortStandingRebase(ctx context.Context, op string, fields dlog.Context, keepResolved bool) bool {
	log := r.o.log(ctx, r.ws)
	r.mu.Lock()
	dir := r.subject.dir
	r.mu.Unlock()
	if dir == "" {
		return false
	}
	standing, err := r.o.deps.Git.RebaseInProgress(ctx, dir)
	if err != nil {
		log.Error(op, "could not read whether a rebase stands in the merge's worktree; it is left as git left it", withField(withField(fields, "dir", dir), "error", err.Error()))
		return false
	}
	if !standing {
		return false
	}
	if !r.o.deps.Freeness.Free(r.ws) {
		// THE MERGE NEVER ACTS ON A TREE ITS OWN TURN STILL WRITES: the
		// conflict turn the rebase prompted runs on in the session
		// (2026-11-15: an abort here reverted a worktree under the turn
		// regenerating bindings in it). The rebase is left standing, and
		// the next run settles it once it holds the free tree
		// (settleStandingRebase).
		log.Info(op, "a rebase stands in the merge's worktree while its session's turn still works there; the rebase is left standing for the next run to clear once the turn ended",
			withField(withField(fields, "dir", dir), "blockers", r.o.deps.Freeness.Blockers(r.ws)))
		return false
	}
	if keepResolved {
		entry, err := r.o.entryOf(ctx, r.repo, r.ws)
		if err != nil {
			log.Error(op, "could not read whether the merge's own repair resolved the rebase standing in its worktree; it is left as git left it", withField(withField(fields, "dir", dir), "error", err.Error()))
			return false
		}
		if resolved := entry.Resolved; resolved != nil {
			log.Info(op, "the rebase standing in the merge's worktree is the one its own conflict repair worked on; it is left standing for the next run to continue",
				withField(withField(withField(fields, "dir", dir), "resolved_tip", resolved.Tip), "resolved_turn", string(resolved.Turn)))
			return false
		}
	}
	if err := r.o.deps.Git.AbortRebase(ctx, dir); err != nil {
		log.Error(op, "could not abort the rebase standing in the merge's worktree; it is left as git left it", withField(withField(fields, "dir", dir), "error", err.Error()))
		return false
	}
	return true
}

// standingVerdict is what a run that is about to rebase does with the rebase
// standing in its worktree (decideStandingRebase).
type standingVerdict int

const (
	// noRebaseStanding: nothing stands, and the run rebases afresh.
	noRebaseStanding standingVerdict = iota + 1
	// continueResolved: the rebase is the one the merge's own conflict repair
	// worked on, onto the tip the run would rebase onto; it is continued.
	continueResolved
	// continueThenRebase: the merge's own repair worked on the rebase, and
	// the target moved since; it is continued onto the tip it was resolved
	// on and kept, and the branch then rebases onto the new tip from its
	// resolved commits.
	continueThenRebase
	// checkFinished: no rebase stands, but the merge's own repair worked on
	// one and finished it, with no run there to read what it left; it is
	// checked as a finished one is.
	checkFinished
	// abortCutLeftover: no repair of the merge's own worked on the rebase,
	// so a cut run left it standing; it is aborted.
	abortCutLeftover
)

// String names the verdict in records.
func (v standingVerdict) String() string {
	switch v {
	case noRebaseStanding:
		return "none_standing"
	case continueResolved:
		return "continue_resolved"
	case continueThenRebase:
		return "continue_then_rebase"
	case checkFinished:
		return "check_finished"
	case abortCutLeftover:
		return "abort_cut_leftover"
	}
	panic(fmt.Sprintf("merge: standingVerdict(%d) names no verdict", int(v)))
}

// decideStandingRebase decides what a run about to rebase onto TIP does with
// the rebase in its worktree: STANDING is whether one stands, and RESOLVED the
// rebase the merge's own conflict repair worked on, as its queue entry
// records it (mergestate.ResolvedRebase), nil when it records none. FINISHED is
// whether the branch left the head that rebase began at for its tip.
//
// "RESOLVED BY THIS MERGE'S REPAIR" IS A RECORDED FACT, never read off the
// worktree (2026-11-20: sidebar-roster-streams' resolved rebase was taken for
// a cut run's leftover, aborted at every start, and its conflict met again on
// the same tip, forever). A resolved rebase is ALWAYS continued, and a moved
// target only adds the rebase onto its new tip after it (2026-11-20:
// gh-workflow-run-subscribe's resolution was aborted at every landing); any
// other standing rebase is a cut run's, and aborted.
func decideStandingRebase(standing, finished bool, resolved *mergestate.ResolvedRebase, tip string) standingVerdict {
	switch {
	case !standing && resolved != nil && finished:
		return checkFinished
	case !standing:
		return noRebaseStanding
	case resolved == nil:
		return abortCutLeftover
	case resolved.Tip != tip:
		return continueThenRebase
	}
	return continueResolved
}

// settleStandingRebase settles the rebase standing in the worktree before a
// run rebases onto TIP (decideStandingRebase), and answers the resolved
// rebase to continue, nil when the run rebases afresh. It is called only by a
// run that holds the workspace's lease with the workspace free -- no turn and
// no detached work, so no writer -- and before the run reads or rebases the
// tree: a fresh rebase never starts over another's. A resolved rebase that no
// longer stands is cleared from the entry. The decision is recorded at INFO
// with its context.
func (r *run) settleStandingRebase(ctx context.Context, tip string) (*mergestate.ResolvedRebase, error) {
	const op = "daemon.merge.rebase"
	dir := r.subject.dir
	standing, err := r.git.RebaseInProgress(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("merge: reading whether a rebase stands in %s: %w", dir, err)
	}
	entry, err := r.o.entryOf(ctx, r.repo, r.ws)
	if err != nil {
		return nil, fmt.Errorf("merge: reading whether the merge's own repair resolved the rebase in %s: %w", dir, err)
	}
	resolved := entry.Resolved
	finished := false
	if resolved != nil && !standing {
		if finished, err = r.finishedRebase(ctx, *resolved); err != nil {
			return nil, err
		}
	}
	verdict := decideStandingRebase(standing, finished, resolved, tip)
	fields := dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "lease": string(r.lease.ID), "worktree": dir, "tip": tip,
		"standing": standing, "finished": finished, "verdict": verdict.String()}
	if resolved != nil {
		fields["resolved_tip"], fields["resolved_branch_head"], fields["resolved_turn"] = resolved.Tip, resolved.BranchHead, string(resolved.Turn)
	}
	log := r.o.log(ctx, r.ws)
	switch verdict {
	case continueResolved:
		log.Info(op, "the rebase the merge's own conflict repair worked on stands on the tip it rebases onto; it is continued, never started over", fields)
		return resolved, nil
	case continueThenRebase:
		log.Info(op, "the target moved since the merge's own conflict repair worked on the rebase standing; it is continued and kept, never aborted, and the branch then rebases onto the new tip", fields)
		return resolved, nil
	case checkFinished:
		log.Info(op, "the merge's own conflict repair finished its rebase with no run there to read it; what it left is checked before the branch is rebased on", fields)
		return resolved, nil
	case abortCutLeftover:
		if err := r.git.AbortRebase(ctx, dir); err != nil {
			return nil, fmt.Errorf("merge: aborting the rebase a cut run left standing in %s: %w", dir, err)
		}
		log.Info(op, "a rebase a cut run left standing for its turn was aborted now that the workspace is free; the branch is back at its base", fields)
	case noRebaseStanding:
		if resolved != nil {
			if _, err := r.o.deps.DB.ClearResolvedRebase(ctx, r.repo, r.ws); err != nil {
				return nil, fmt.Errorf("merge: clearing the resolved rebase recorded for %s, which no longer stands: %w", dir, err)
			}
		}
	}
	return nil, nil
}

// finishedRebase reports whether the branch stands on RESOLVED's tip, having
// left the head that rebase began at.
func (r *run) finishedRebase(ctx context.Context, resolved mergestate.ResolvedRebase) (bool, error) {
	dir, branch := r.subject.dir, r.subject.branch
	head, err := r.git.ResolveRef(ctx, dir, branch)
	if err != nil {
		return false, fmt.Errorf("merge: resolving %s to tell whether its conflict repair finished its rebase: %w", branch, err)
	}
	if head == resolved.BranchHead {
		return false, nil
	}
	onTip, err := r.git.IsAncestor(ctx, dir, resolved.Tip, branch)
	if err != nil {
		return false, fmt.Errorf("merge: asking whether %s stands on %s, the tip its conflict repair rebased it onto: %w", branch, short(resolved.Tip), err)
	}
	return onTip, nil
}

// registerBackground registers a waiting member's rebase by its workspace,
// and refuses one the drain or a merge already running there would race.
func (o *orchestrator) registerBackground(r *run) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.draining || o.runsByWorkspace[r.ws] != nil || o.inChainLocked(r.repo, r.ws) || o.isTakenAwayLocked(r.ws) {
		return false
	}
	// THE HEAD ADMISSION HOLDS THE WORKSPACE (claimFront): it found no run of
	// it and is taking its merge lease, or its run is starting.
	if _, claimed := o.frontClaims[r.ws]; claimed {
		return false
	}
	o.runsByWorkspace[r.ws] = r
	return true
}

// unregisterBackground retires a waiting member's registration.
func (o *orchestrator) unregisterBackground(r *run) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.runsByWorkspace[r.ws] == r {
		delete(o.runsByWorkspace, r.ws)
	}
}

// backgroundSkip answers why the member's worktree cannot be rebased now, or
// "" when it can: uncommitted changes, or another branch checked out, are the
// requester's own and are never touched.
func (r *run) backgroundSkip(ctx context.Context) string {
	clean, err := r.git.IsClean(ctx, r.subject.dir)
	if err != nil {
		return fmt.Sprintf("could not read whether the worktree is clean: %v", err)
	}
	if !clean {
		return "the worktree has uncommitted changes"
	}
	checkedOut, err := r.git.CurrentBranch(ctx, r.subject.dir)
	if err != nil {
		return fmt.Sprintf("could not read the branch checked out: %v", err)
	}
	if checkedOut != r.subject.branch {
		return fmt.Sprintf("the worktree has %q checked out, not %s", checkedOut, r.subject.branch)
	}
	return ""
}

// giveBack releases the occupancy, the lease and the registration a waiting
// member's rebase holds.
func (r *run) giveBack(ctx context.Context) {
	const op = "daemon.merge.rebase_waiting"
	if r.releaseOccupancy != nil {
		r.releaseOccupancy()
	}
	if err := r.o.deps.DB.ReleaseLease(ctx, r.lease.ID); err != nil {
		r.o.log(ctx, r.ws).Error(op, "could not release the lease of a waiting merge's rebase", dlog.Context{
			dlog.KeyWorkspaceID: string(r.ws), "lease": string(r.lease.ID), "error": err.Error()})
	}
	r.o.deps.Queue.OnLeaseChanged(r.ws)
	r.o.unregisterBackground(r)
}
