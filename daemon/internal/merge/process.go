package merge

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"zettel/logging/logsite"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/ctxend"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/gitclient"
	"zettel/daemon/internal/lifecycleconfig"
	"zettel/daemon/internal/resolve/footer"
	"zettel/daemon/internal/shorthash"
	"zettel/daemon/internal/wsm"
)

// This file is the Emacs-repo method: the process a merge goes through once it
// is popped from the queue's head (owner, 2026-09-29/30).
//
//	rebasing   replay the branch onto the target's tip, commit by commit, in
//	           the worktree checked out on the branch;
//	conflicts  a replayed commit that conflicts is resolved by the requester's
//	           session; the rebase then continues. If the resolution gives up
//	           the merge FAILS (area conflicts) and the rebase is LEFT IN
//	           PROGRESS where it stopped, for the user to carry on;
//	testing    the gate runs on the rebased branch in its worktree;
//	fixing     failed suites are fixed by the requester's session, attempt x of
//	           MaxFixAttempts, then tested again; the last attempt failing
//	           FAILS the merge (area tests);
//	committing if the target moved since this attempt's rebase began, the
//	           whole process STARTS OVER on the new tip; otherwise the merge
//	           commit of the gated branch onto the tip is made of the branch's
//	           own tree, checking nothing out, and the target is
//	           fast-forwarded to it.
//
// A merge of a batch the merge queue lead chose takes the same steps on the merge
// before it, which is its tip here; batchplace.go holds what differs.
//
// THE TARGET NEVER CARRIES AN UNGATED COMMIT. The branch is rebased onto the
// exact tip the merge commit is made on, so the merge commit's tree IS the tree
// the gate passed, and is recorded as that very tree once git confirms the head
// descends from the tip (gitclient.CommitMerge); a target that moved is never
// merged onto, only started over on; and the target moves by one fast-forward,
// which git refuses if anything moved it in between.

// process runs the Emacs-repo method, starting over for as long as the target
// moves under it. A merge whose turn in its batch is not now goes back to its
// place in line (errNotItsTurn).
func (r *run) process(ctx context.Context) (outcome, error) {
	for {
		out, again, err := r.attempt(ctx)
		if errors.Is(err, errNotItsTurn) {
			return outcome{abandoned: CauseBatchMoved}, nil
		}
		if err != nil || !again {
			return out, err
		}
	}
}

// attempt is one pass of the process on the target's tip as it stands now. It
// answers again=true when the target moved before committing, and the process
// starts over.
//
// A RESUMED RUN'S FIRST PASS IS THE DEAD RUN'S PASS: it goes on from the step
// the record names, on the tip the record names (resumeAttempt). Every later
// pass is a fresh one.
func (r *run) attempt(ctx context.Context) (outcome, bool, error) {
	if err := stillWanted(ctx); err != nil {
		return outcome{}, false, err
	}
	if res, ok := r.resumingAt(TabRebasing, TabConflicts, TabTests, TabFixes, TabCommitting); ok {
		return r.resumeAttempt(ctx, res)
	}
	r.doneResumingAt(TabPreDeploy)
	target := r.subject.targetDir
	targetBranch, err := r.git.CurrentBranch(ctx, target)
	if err != nil {
		return outcome{}, false, fmt.Errorf("merge: reading the branch checked out in %s: %w", target, err)
	}
	if targetBranch == "" {
		return outcome{}, false, fmt.Errorf("merge: the merge target %s has no branch checked out to land on", target)
	}
	member, ending, err := r.placeInBatch(ctx)
	if err != nil {
		return outcome{}, false, err
	}
	if member != nil {
		out, err := r.concludeLanded(ctx, *member, targetBranch)
		return out, false, err
	}
	tip, err := r.targetTip(ctx)
	if err != nil {
		return outcome{}, false, err
	}
	if r.batch != nil {
		tip = r.batch.onto
	}
	// A BRANCH ALREADY ON THE TARGET HAS LANDED: there is nothing to rebase,
	// gate or commit.
	if out, landed, err := r.concludeOn(ctx, tip, targetBranch); err != nil || landed {
		return out, false, err
	}
	if ending {
		return outcome{}, false, r.notEnding(ctx)
	}
	if err := r.takeBase(ctx, tip); err != nil {
		return outcome{}, false, err
	}
	if gaveUp, err := r.rebase(ctx, tip, targetBranch); err != nil || gaveUp != nil {
		if gaveUp != nil {
			return *gaveUp, false, nil
		}
		return outcome{}, false, err
	}
	r.settledOn(tip)
	return r.afterRebase(ctx, tip, targetBranch, r.fixesUsed, false)
}

// targetTip resolves the merge target's tip as it stands now.
func (r *run) targetTip(ctx context.Context) (string, error) {
	target := r.subject.targetDir
	now, err := r.git.ResolveRef(ctx, target, "HEAD")
	if err != nil {
		return "", fmt.Errorf("merge: resolving %s's tip: %w", target, err)
	}
	return now, nil
}

// goOnAfterResumedStep takes a resumed merge on once the step it resumed at
// finished on tip: a target that moved while the merge was suspended sends it
// back to the rebase step on the new tip first, since a gate on a tip the
// target left can never land (owner ruling, 2026-10-12); otherwise the gate
// runs on tip, from fixing attempt fromAttempt.
func (r *run) goOnAfterResumedStep(ctx context.Context, tip, targetBranch string, fromAttempt int) (outcome, bool, error) {
	now, err := r.landsOn(ctx)
	if err != nil {
		return outcome{}, false, err
	}
	if now != tip {
		return r.rebaseOntoMoved(ctx, tip, now, targetBranch, fromAttempt)
	}
	return r.afterRebase(ctx, tip, targetBranch, fromAttempt, false)
}

// rebaseOntoMoved takes a merge resumed after its rebase step, whose target
// moved from tip to now while it was suspended (a restart, a pause, a race to
// land it lost), back to the rebase step on now; the gate then runs on the new
// tip, keeping its fixing attempts.
func (r *run) rebaseOntoMoved(ctx context.Context, tip, now, targetBranch string, fromAttempt int) (outcome, bool, error) {
	r.o.log(ctx, r.ws).Info("daemon.merge.resume", "the target moved while the merge was suspended; it rebases onto the new tip before it goes on", dlog.Context{
		dlog.KeyWorkspaceID: string(r.ws), "lease": string(r.lease.ID), "target": targetBranch, "rebased_on": tip, "tip": now})
	if out, landed, err := r.concludeOn(ctx, now, targetBranch); err != nil || landed {
		if landed {
			r.retireTestRun(ctx, "the target's new tip already carries the branch's work")
		}
		return out, false, err
	}
	if gaveUp, err := r.rebase(ctx, now, targetBranch); err != nil || gaveUp != nil {
		if gaveUp != nil {
			return *gaveUp, false, nil
		}
		return outcome{}, false, err
	}
	r.settledOn(now)
	return r.afterRebase(ctx, now, targetBranch, fromAttempt, false)
}

// afterRebase is the attempt once its branch stands on tip: the gate (with its
// fixing attempts from fromAttempt on), then the commit; or, for a merge another
// of its batch follows, its merge into the batch, which that one tests (bringIn). resumeTests runs the
// first gate in the tests round the record left live rather than a new one.
func (r *run) afterRebase(ctx context.Context, tip, targetBranch string, fromAttempt int, resumeTests bool) (outcome, bool, error) {
	if r.batch != nil && !r.batch.last {
		return r.bringIn(ctx, tip, targetBranch)
	}
	head, gaveUp, err := r.testAndFix(ctx, tip, targetBranch, fromAttempt, resumeTests)
	if err != nil {
		return outcome{}, false, err
	}
	if gaveUp != nil {
		out, err := r.testsGaveUp(ctx, *gaveUp)
		return out, false, err
	}
	return r.commit(ctx, tip, head, targetBranch)
}

// resumeAttempt goes on with the attempt a restart interrupted, from the step
// its record names.
func (r *run) resumeAttempt(ctx context.Context, res *progressDoc) (outcome, bool, error) {
	r.doneResuming()
	tip, targetBranch := res.Tip, res.TargetBranch
	if tip == "" || targetBranch == "" {
		return *r.contradiction(ctx, fmt.Sprintf("the record of its %s step names no tip or target branch", res.Step)), false, nil
	}
	p := &replay{round: r.activeRound(), commits: fromCommitDocs(res.Commits), done: res.Replayed, head: res.BranchHead, tip: tip}
	finish := func(gaveUp *outcome, err error) (outcome, bool, error, bool) {
		if gaveUp != nil {
			return *gaveUp, false, nil, true
		}
		if err != nil {
			return outcome{}, false, err, true
		}
		return outcome{}, false, nil, false
	}
	switch res.Step {
	case TabRebasing:
		if out, again, err, done := finish(r.resumeRebase(ctx, p, tip, targetBranch, res.BranchHead)); done {
			return out, again, err
		}
		r.settledOn(tip)
		return r.goOnAfterResumedStep(ctx, tip, targetBranch, r.fixesUsed)
	case TabConflicts:
		if out, again, err, done := finish(r.resumeConflict(ctx, p, tip, targetBranch, res)); done {
			return out, again, err
		}
		r.settledOn(tip)
		return r.goOnAfterResumedStep(ctx, tip, targetBranch, r.fixesUsed)
	case TabTests:
		if gaveUp, err := r.rebaseSettled(ctx, tip, targetBranch); err != nil || gaveUp != nil {
			out, again, err, _ := finish(gaveUp, err)
			return out, again, err
		}
		now, err := r.landsOn(ctx)
		if err != nil {
			return outcome{}, false, err
		}
		if now != tip || (r.batch != nil && !r.batch.last) {
			// A GATE ON A TIP THE TARGET LEFT can never land: the merge goes
			// back to the rebase step first (owner ruling, 2026-10-12).
			round := r.activeRound()
			const moved = "the daemon restarted under this run and the target moved; the branch rebases onto its new tip first"
			r.retireTestRun(ctx, moved)
			r.endRun(ctx, round, moved, nil, nil, "restarted")
			return r.rebaseOntoMoved(ctx, tip, now, targetBranch, res.FixAttempt)
		}
		r.o.log(ctx, r.ws).Info("daemon.merge.resume", "the test gate the restart cut watches its run on the test service again, or starts one", dlog.Context{
			dlog.KeyWorkspaceID: string(r.ws), "lease": string(r.lease.ID), "round": r.activeRound().n, "attempt": res.FixAttempt})
		return r.afterRebase(ctx, tip, targetBranch, res.FixAttempt, true)
	case TabFixes:
		if _, err := r.landsOn(ctx); err != nil {
			return outcome{}, false, err
		}
		if gaveUp, err := r.resumeFix(ctx, res, targetBranch); err != nil || gaveUp != nil {
			if gaveUp != nil {
				out, err := r.testsGaveUp(ctx, *gaveUp)
				return out, false, err
			}
			return outcome{}, false, err
		}
		return r.goOnAfterResumedStep(ctx, tip, targetBranch, res.FixAttempt)
	default:
		return r.resumeCommit(ctx, res)
	}
}

// landedOn answers whether the target's tip already carries the branch: the
// branch is an ancestor of tip, or merging it into tip would change nothing,
// because its work reached the target under other commits. A rebase of the
// second kind drops every commit of the branch as empty, which keptCommits
// would refuse as lost work (2026-11-17 13:44: workspace-cycle-skip-folded's
// one commit was already on master as b9dff7395a, and its merge failed). The
// tree comparison tells the two apart: a branch whose work the tip lacks
// changes the merged tree, or conflicts, so it still rebases and is still
// guarded.
func (r *run) landedOn(ctx context.Context, tip, targetBranch string) (bool, error) {
	dir, branch := r.subject.dir, r.subject.branch
	ancestor, err := r.git.IsAncestor(ctx, dir, branch, tip)
	if err != nil {
		return false, fmt.Errorf("merge: asking whether %s is already on %s: %w", branch, targetBranch, err)
	}
	if ancestor {
		return true, nil
	}
	merged, err := r.git.MergeTree(ctx, dir, tip, branch)
	if err != nil {
		return false, fmt.Errorf("merge: asking whether %s's work is already on %s: %w", branch, targetBranch, err)
	}
	if merged.Conflicted {
		return false, nil
	}
	tipTree, err := r.git.TreeOf(ctx, dir, tip)
	if err != nil {
		return false, fmt.Errorf("merge: reading the tree of %s's tip %s: %w", targetBranch, short(tip), err)
	}
	if merged.Tree != tipTree {
		return false, nil
	}
	r.o.log(ctx, r.ws).Info("daemon.merge.rebase", "the target's tip already carries the branch's work under other commits; merging it would change nothing", dlog.Context{
		dlog.KeyWorkspaceID: string(r.ws), "branch": branch, "target": targetBranch, "tip": tip, "tree": tipTree})
	return true, nil
}

// concludeIfLanded concludes the merge as already on the target when tip
// carries the branch (landedOn), and answers landed false otherwise.
func (r *run) concludeIfLanded(ctx context.Context, tip, targetBranch string) (outcome, bool, error) {
	contained, err := r.landedOn(ctx, tip, targetBranch)
	if err != nil || !contained {
		return outcome{}, false, err
	}
	out, err := r.alreadyOn(ctx, targetBranch)
	return out, true, err
}

// alreadyOn concludes a merge whose branch the target already contains: it has
// landed, with nothing to merge and nothing to deploy, and says so.
func (r *run) alreadyOn(ctx context.Context, targetBranch string) (outcome, error) {
	round := r.openTab(ctx, TabRebasing)
	r.rebasing.Span.relive(round.started.UnixMilli())
	r.rebasing.Lines = append(r.rebasing.Lines, textLine(fmt.Sprintf("already on %s; nothing to merge", targetBranch)))
	r.rebasing.Span.settle(r.o.nowMS(), "")
	r.publishRebasing(false)
	r.closeTab(ctx, round, "succeeded")
	tip, err := r.git.ResolveRef(ctx, r.subject.dir, r.subject.branch)
	if err != nil {
		return outcome{}, fmt.Errorf("merge: resolving %s: %w", r.subject.branch, err)
	}
	r.o.log(ctx, r.ws).Info("daemon.merge.rebase", "the branch is already on its target; the merge concludes with nothing to land", dlog.Context{
		dlog.KeyWorkspaceID: string(r.ws), "branch": r.subject.branch, "target": targetBranch, "tip": tip})
	return outcome{landed: tip, target: targetBranch, alreadyOn: targetBranch}, nil
}

// replay is one rebase's progress: the ledger round it stands in, the commits
// it replays and how many are done. What the bubble draws of it is the
// rebasing view (nested.go).
type replay struct {
	round   tabRound
	commits []gitclient.Commit
	done    int
	// head is the branch's head before the rebase began (progressDoc
	// .BranchHead): where a rebase that dropped every commit puts it back
	// (keptCommits).
	head string
	// tip is the target's tip the rebase replays onto.
	tip string
	// conflicts is how many conflicts of it were handed to a session.
	conflicts int
	// continued is whether the rebase is the one the merge's own conflict
	// repair worked on, continued rather than started (continueResolved):
	// a git-only rebase that meets a conflict in it leaves it standing.
	continued bool
}

// rebase replays the branch onto tip: in git's object database, the branch and
// its worktree moved once at the end, or commit by commit in the branch's
// worktree when only a real rebase will do (startRebase). It answers the
// failed outcome when a conflict's resolution gave up, and an error when a
// rebase command failed outright; in both cases the rebase is left exactly
// where git left it.
func (r *run) rebase(ctx context.Context, tip, targetBranch string) (*outcome, error) {
	return r.untilCommitted(ctx, tip, targetBranch, func() (*outcome, error) { return r.rebaseOnce(ctx, tip, targetBranch) })
}

// worktreeDirty is how one rebase attempt ends when the worktree it would
// rebase has uncommitted changes: found by the clean check before it, or by
// git refusing to start over them (gitclient.ErrDirtyWorktree). Nothing was
// replayed and no rebase stands.
type worktreeDirty struct {
	dir string
	// refused is git's own refusal, nil when the clean check found the
	// changes first.
	refused error
}

func (d *worktreeDirty) Error() string {
	if d.refused != nil {
		return fmt.Sprintf("merge: git refused to rebase over the uncommitted changes in %s: %v", d.dir, d.refused)
	}
	return fmt.Sprintf("merge: the worktree %s has uncommitted changes, so it cannot be rebased", d.dir)
}

// untilCommitted runs the rebase FIRST attempts, and once more after each time
// it met uncommitted changes and the workspace's session was prompted to
// commit them (BriefRebaseCommit), while the merge keeps its place: the
// changes are the requester's, and a rebase never goes over work it would
// lose. A retry is a fresh rebaseOnce, so it replays exactly what the
// commits made the branch. The prompts are MaxCommitPrompts for the whole rebase; a worktree still dirty
// after the last fails the merge in its conflicts.
func (r *run) untilCommitted(ctx context.Context, tip, targetBranch string, first func() (*outcome, error)) (*outcome, error) {
	const op = "daemon.merge.rebase"
	attempt, used := first, 0
	for {
		out, err := attempt()
		var dirty *worktreeDirty
		if !errors.As(err, &dirty) {
			return out, err
		}
		fields := dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "lease": string(r.lease.ID), "worktree": dirty.dir, "refused_by_git": dirty.refused != nil}
		r.o.log(ctx, r.ws).Info(op, "the rebase met uncommitted changes in the worktree; the workspace is prompted to commit them and the merge keeps its place", fields)
		clean, err := r.promptUntilCommitted(ctx, commitAsk{
			op:        op,
			brief:     BriefRebaseCommit,
			reading:   "before its rebase starts again",
			origin:    conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_CONFLICT_REPAIR,
			vars:      r.commitBriefVars(targetBranch),
			prompted:  logsite.Msg("the worktree the merge rebases has uncommitted changes; the workspace is prompted to commit them"),
			committed: logsite.Msg("the worktree's changes are committed; the rebase starts again"),
		}, &used)
		if err != nil {
			return nil, err
		}
		if !clean {
			why := fmt.Sprintf("the worktree %s still has uncommitted changes after %d prompts to commit them, so %s cannot be rebased", r.subject.dir, MaxCommitPrompts, r.subject.branch)
			r.o.log(ctx, r.ws).Info(op, "the worktree stayed dirty after the last prompt to commit; the merge fails", withField(fields, "why", why))
			out := failedIn(footer.FailedConflicts, why)
			return &out, nil
		}
		attempt = func() (*outcome, error) { return r.rebaseOnce(ctx, tip, targetBranch) }
	}
}

// rebaseOnce is one attempt at the rebase: the rebase standing in the
// worktree settled (settleStandingRebase), then the branch rebased from it
// (rebaseFrom).
func (r *run) rebaseOnce(ctx context.Context, tip, targetBranch string) (*outcome, error) {
	resolved, err := r.settleStandingRebase(ctx, tip)
	if err != nil {
		return nil, err
	}
	return r.rebaseFrom(ctx, tip, targetBranch, resolved)
}

// rebaseFrom rebases the branch onto TIP once the rebase standing in its
// worktree was settled: RESOLVED, when not nil, is the rebase the merge's own
// conflict repair worked on, continued first.
//
// A RESOLUTION IS NEVER LOST TO A MOVED TARGET (2026-11-20:
// gh-workflow-run-subscribe met the same conflict after every landing). The
// resolved rebase is continued onto the tip it was resolved on, so the branch
// moves to the resolved commits, and only then is it rebased onto TIP, from
// them: a conflict met there aborts to the resolved commits, never to the
// branch's old base.
func (r *run) rebaseFrom(ctx context.Context, tip, targetBranch string, resolved *wsm.ResolvedRebase) (*outcome, error) {
	const op = "daemon.merge.rebase"
	dir, branch := r.subject.dir, r.subject.branch
	if resolved != nil {
		gaveUp, err := r.continueResolved(ctx, targetBranch, *resolved)
		if err != nil || gaveUp != nil || resolved.Tip == tip {
			return gaveUp, err
		}
		r.settledOn(resolved.Tip)
		r.o.log(ctx, r.ws).Info(op, "the resolved rebase is continued and kept; the branch now rebases from its resolved commits onto the target's new tip", dlog.Context{
			dlog.KeyWorkspaceID: string(r.ws), "branch": branch, "worktree": dir, "resolved_tip": resolved.Tip, "onto": tip})
	}
	clean, err := r.git.IsClean(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("merge: reading whether %s is clean: %w", dir, err)
	}
	if !clean {
		return nil, &worktreeDirty{dir: dir}
	}
	checkedOut, err := r.git.CurrentBranch(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("merge: reading the branch checked out in %s: %w", dir, err)
	}
	if checkedOut != branch {
		return nil, fmt.Errorf("merge: the worktree %s has %q checked out, not %s", dir, checkedOut, branch)
	}
	// THE BRANCH'S HEAD IS READ BEFORE ITS COMMITS ARE LISTED, so a commit made
	// at any moment after is one the rebase, whichever way it runs, finds the
	// branch moved by (gitclient.ErrBranchMoved), never one it drops.
	head, err := r.git.ResolveRef(ctx, dir, branch)
	if err != nil {
		return nil, fmt.Errorf("merge: resolving %s before its rebase: %w", branch, err)
	}
	// ONLY THE BRANCH'S OWN COMMITS ARE REPLAYED: those since its chain base,
	// so a merge ahead of it that did not land leaves nothing of its own
	// behind in this branch.
	commits, err := r.git.CommitsBetween(ctx, dir, r.ownBase(tip), branch)
	if err != nil {
		return nil, fmt.Errorf("merge: listing what %s replays onto %s: %w", branch, short(tip), err)
	}
	p := &replay{round: r.openTab(ctx, TabRebasing), commits: commits, head: head, tip: tip}
	r.rebasing.beginReplay(commits, p.round.started.UnixMilli())
	based, err := r.git.IsAncestor(ctx, dir, tip, branch)
	if err != nil {
		return nil, fmt.Errorf("merge: asking whether %s is already on %s's tip: %w", branch, targetBranch, err)
	}
	if based && r.chainBase != "" && r.chainBase != tip {
		// A BRANCH STANDING ON A MERGE AHEAD that is not on tip is not on tip,
		// whatever tip it also descends from: that merge's commits must go.
		onTip, err := r.git.IsAncestor(ctx, dir, r.chainBase, tip)
		if err != nil {
			return nil, fmt.Errorf("merge: asking whether %s's chain base %s is on %s: %w", branch, short(r.chainBase), short(tip), err)
		}
		based = onTip
	}
	if based {
		// ALREADY ON THE TIP: the branch was rebased before (a start-over whose
		// target did not move after all, or an author who rebased by hand), so
		// there is nothing to replay.
		p.done = len(commits)
		now := r.o.nowMS()
		r.rebasing.reachCommit(len(commits), now)
		r.rebasing.Lines = append(r.rebasing.Lines, textLine(fmt.Sprintf("%s is already on %s's tip; nothing to replay", branch, targetBranch)))
		r.rebasing.Span.settle(now, "")
		r.setStep(ctx, footer.StepRebasing, func(f *footer.MergeFacts) { f.Replayed, f.Total = p.done, len(commits) })
		r.publishReplay()
		r.closeTab(ctx, p.round, "succeeded")
		return nil, nil
	}
	if len(commits) == 0 {
		r.settleRebasing(ctx, p, "nothing to replay")
		return nil, fmt.Errorf("merge: %s is not on %s's tip, yet has no commit to replay onto it", branch, targetBranch)
	}
	replaying, err := r.replaying(ctx, len(commits), branch, targetBranch, tip)
	if err != nil {
		return nil, err
	}
	r.setStep(ctx, footer.StepRebasing, func(f *footer.MergeFacts) {
		f.Total = len(commits)
		f.Line = rebaseCommandLine(replayCommand)
	})
	r.rebasing.Lines = append(r.rebasing.Lines, replaying)
	r.rebasing.reachCommit(0, r.o.nowMS())
	r.publishReplay()
	if err := r.recordRebase(ctx, targetBranch, tip, head, commits); err != nil {
		return nil, err
	}
	r.o.log(ctx, r.ws).Info(op, "rebasing the branch onto the target's tip", dlog.Context{
		dlog.KeyWorkspaceID: string(r.ws), "branch": branch, "worktree": dir, "onto": tip, "commits": len(commits)})
	return r.startRebase(ctx, p, tip, targetBranch)
}

// The two ways a rebase runs, as its record and its count name them.
const (
	// RebaseInObjects is a rebase worked out in git's object database, with
	// one move of the branch and its worktree at the end.
	RebaseInObjects = "in_objects"
	// RebaseInWorktree is a rebase git ran commit by commit in the worktree.
	RebaseInWorktree = "in_worktree"
	// RebaseNoReason is the reason a RebaseInObjects is counted under; a
	// RebaseInWorktree's is a gitclient.ReplayReason.
	RebaseNoReason = "none"
	// RebaseUndecided is the path recorded for a rebase that failed or was
	// stopped before it took either way. It is never counted.
	RebaseUndecided = "undecided"
)

// startRebase replays P's commits onto TIP from the start, the record of the
// rebase already written, and follows the rebase to its end.
//
// A CLEAN REBASE NEVER TOUCHES THE WORKTREE UNTIL ITS ONE MOVE
// (gitclient.ReplayCommits, MoveToReplay). Only a rebase the replay refuses, a
// conflict above all, runs commit by commit in the worktree, from the start:
// that is the rebase a session can resolve, a later run can continue, and an
// abandonment can abort.
//
// NOTHING IS RECORDED BETWEEN THE REPLAY AND ITS MOVE, because nothing has
// happened to the branch: a stop before the move is read back as a rebase that
// had not begun, and one after it as a rebase that finished (resumeRebase).
//
// WHICH WAY IT RAN IS COUNTED AND RECORDED, once per rebase started, with the
// reason when it ran in the worktree: otherwise nobody would see every rebase
// go back to the slow way. The record is of every rebase, one that failed or
// was stopped with its error, and its duration holds the turns that resolved
// its conflicts, which it counts. The count is of those that took one of the
// two ways, so none of a replay or a move that failed outright. A rebase a
// later run finds standing or finished, after a restart or a conflict resolved
// out of line, is the same rebase: neither counted nor recorded again. One a
// restart cut before anything moved is started again, and is recorded, and
// counted once it takes a way, as any start is.
func (r *run) startRebase(ctx context.Context, p *replay, tip, targetBranch string) (ended *outcome, err error) {
	dir, began := r.subject.dir, r.o.deps.Now()
	path, reason, replayed := RebaseUndecided, RebaseNoReason, gitclient.Replay{}
	defer func() {
		fields := dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "branch": r.subject.branch, "worktree": dir, "onto": tip,
			"path": path, "reason": reason, "detail": replayed.Detail, "commits": len(p.commits), "batches": replayed.Batches, "conflicts": p.conflicts,
			"duration_ms": r.o.deps.Now().Sub(began).Milliseconds()}
		if err != nil {
			fields["error"] = err.Error()
		}
		r.o.log(ctx, r.ws).Info("daemon.merge.rebase_path", "the rebase ended", fields)
	}()
	replayed, err = r.git.ReplayCommits(ctx, dir, tip, shasOf(p.commits), p.head)
	if err == nil && replayed.Refused == "" {
		// A MERGE ABANDONED MEANWHILE MOVES NOTHING, and draws no move.
		if err := stillWanted(ctx); err != nil {
			return nil, err
		}
		r.drawRebaseCommand(moveCommand(replayed))
		var moved gitclient.Replay
		if moved, err = r.git.MoveToReplay(ctx, dir, replayed); err == nil {
			replayed = moved
		}
	}
	if err != nil {
		return r.replayLoop(ctx, p, gitclient.RebaseStep{}, err, tip, targetBranch)
	}
	path = RebaseInObjects
	if replayed.Refused != "" {
		path, reason = RebaseInWorktree, string(replayed.Refused)
	}
	r.o.deps.Meter.CountRebase(r.repoName, path, reason)
	if replayed.Refused == "" {
		r.replayedTogether(p)
		return r.replayLoop(ctx, p, gitclient.RebaseStep{Done: true}, nil, tip, targetBranch)
	}
	r.drawRebaseCommand(pickLine(p.commits[0]))
	step, err := r.git.StartRebase(ctx, dir, tip, shasOf(p.commits), p.head)
	return r.replayLoop(ctx, p, step, err, tip, targetBranch)
}

// continueResolved goes on with RESOLVED, the rebase onto its own tip the
// merge's own conflict repair worked on, which stands in the worktree: its
// commits are what the branch, still at its head before the rebase, replays,
// its record is written as any rebase's (recordRebase), and it goes on from
// where git stopped it (resumeRebase) -- a conflict still unresolved is
// prompted again, and the rest is continued. A git-only rebase prompts
// nothing: a conflict it meets leaves the rebase standing (conflict).
func (r *run) continueResolved(ctx context.Context, targetBranch string, resolved wsm.ResolvedRebase) (*outcome, error) {
	dir, branch, tip := r.subject.dir, r.subject.branch, resolved.Tip
	commits, err := r.git.CommitsBetween(ctx, dir, r.ownBase(tip), branch)
	if err != nil {
		return nil, fmt.Errorf("merge: listing what %s replays onto %s: %w", branch, short(tip), err)
	}
	p := &replay{round: r.openTab(ctx, TabRebasing), commits: commits, head: resolved.BranchHead, tip: tip, continued: true}
	r.rebasing.beginReplay(commits, p.round.started.UnixMilli())
	if err := r.recordRebase(ctx, targetBranch, tip, resolved.BranchHead, commits); err != nil {
		return nil, err
	}
	return r.resumeRebase(ctx, p, tip, targetBranch, resolved.BranchHead)
}

// recordRebase writes the record of a rebase of COMMITS onto TIP, the
// target TARGETBRANCH's tip, from the branch's HEAD, before the rebase's
// first command: every rebase's one record, whose every earlier step's facts
// it clears.
//
// THE REBASE'S RECORD NAMES THE TIP, THE COMMITS AND THE BRANCH'S HEAD
// BEFORE IT: a resume reads where git stopped against exactly these.
func (r *run) recordRebase(ctx context.Context, targetBranch, tip, head string, commits []gitclient.Commit) error {
	if err := r.keepBase(ctx, tip); err != nil {
		return err
	}
	return r.checkpoint(ctx, TabRebasing, func(d *progressDoc) {
		d.TargetBranch, d.Tip, d.BranchHead = targetBranch, tip, head
		d.Commits, d.Replayed = toCommitDocs(commits), 0
		d.Turn, d.ConflictFiles, d.FixAttempt, d.Head, d.MergeCommit = "", nil, 0, "", ""
		d.setFailingRun(failingRun{})
	})
}

// shasOf answers the shas of commits, in order: what a rebase replays.
func shasOf(commits []gitclient.Commit) []string {
	shas := make([]string, len(commits))
	for i, c := range commits {
		shas[i] = c.SHA
	}
	return shas
}

// replayLoop follows a rebase from where one command left it to its end: each
// replayed commit recorded, each conflict handed to the requester's session.
func (r *run) replayLoop(ctx context.Context, p *replay, step gitclient.RebaseStep, err error, tip, targetBranch string) (*outcome, error) {
	dir, branch := r.subject.dir, r.subject.branch
	// resolvedAt is the commit the last step stopped on with rerere's
	// resolution staged, -1 when the last step was no such stop.
	resolvedAt := -1
	for {
		if err != nil {
			// A REBASE THE GATE STOPPED DID NOT FAIL: the exit's, or the run's
			// own end, says what became of the merge.
			var refused *gitRefused
			if errors.Is(err, errMergeStopping) || errors.As(err, &refused) {
				return nil, err
			}
			if errors.Is(err, gitclient.ErrDirtyWorktree) {
				r.settleRebasing(ctx, p, "the worktree had uncommitted changes; nothing was replayed")
				return nil, &worktreeDirty{dir: dir, refused: err}
			}
			r.rebaseFailed(ctx, p, err)
			return nil, fmt.Errorf("merge: rebasing %s onto %s: %w", branch, short(tip), err)
		}
		if len(step.Conflicted) > 0 {
			resolvedAt = -1
			// THE CONTINUE'S FAILURE BELOW IS THE LOOP'S OWN err, so the
			// conflict's has a name of its own and hides it from nobody.
			gaveUp, conflictErr := r.conflict(ctx, p, step.Conflicted, targetBranch)
			if conflictErr != nil || gaveUp != nil {
				return gaveUp, conflictErr
			}
			step, err = r.git.ContinueRebase(ctx, dir)
			continue
		}
		if len(step.Resolved) > 0 {
			// A CONFLICT ALREADY RESOLVED ONCE IS NEVER PROMPTED AGAIN: rerere
			// staged the resolution the session recorded for this same
			// conflict, and the rebase only waits to be continued.
			i := p.commitAt()
			commit := p.commits[i]
			// A CONTINUE THAT LEAVES THE REBASE STOPPED ON THE SAME RESOLVED
			// COMMIT MOVED NOTHING: git refused to commit the staged
			// resolution, and continuing again would only be refused again.
			if resolvedAt == i {
				err = fmt.Errorf("the rebase stayed stopped on %s after it was continued: git did not commit the resolution rerere staged in %s",
					short(commit.SHA), strings.Join(step.Resolved, ", "))
				r.o.log(ctx, r.ws).Error("daemon.merge.rerere", "continuing a rerere-resolved commit left the rebase where it stood", dlog.Context{
					dlog.KeyWorkspaceID: string(r.ws), "commit": commit.SHA, "files": strings.Join(step.Resolved, ", "), "worktree": dir})
				continue
			}
			resolvedAt = i
			r.rebasing.Commits[i].Lines = append(r.rebasing.Commits[i].Lines, fmt.Sprintf("conflicted in %d file(s), resolved as before", len(step.Resolved)))
			r.publishCommit(i, false)
			r.o.log(ctx, r.ws).Info("daemon.merge.rerere", "a replayed commit conflicted as before; the recorded resolution was reused and nothing is prompted", dlog.Context{
				dlog.KeyWorkspaceID: string(r.ws), "commit": commit.SHA, "files": strings.Join(step.Resolved, ", "), "worktree": dir})
			step, err = r.git.ContinueRebase(ctx, dir)
			continue
		}
		resolvedAt = -1
		if step.Done {
			landed, err := r.keptCommits(ctx, p, tip, targetBranch)
			if err != nil {
				return nil, err
			}
			// THE RESOLVED REBASE STANDS NO LONGER: the fact it was recorded
			// by (promptConflict) is retired with it, so no later rebase is
			// ever taken for it. A merge it concludes keeps it until its
			// entry goes with the conclusion, so a restart before the
			// conclusion is recorded reads the same declaration again.
			if landed == nil {
				if _, err := r.o.deps.DB.ClearResolvedRebase(ctx, r.repo, r.ws); err != nil {
					return nil, fmt.Errorf("merge: clearing the resolved rebase of %s once its rebase onto %s finished: %w", branch, short(tip), err)
				}
			}
			r.replayed(ctx, p, true)
			return landed, nil
		}
		r.replayed(ctx, p, false)
		if err := r.checkpoint(ctx, TabRebasing, func(d *progressDoc) { d.Replayed = p.done }); err != nil {
			return nil, err
		}
		if err := stillWanted(ctx); err != nil {
			return nil, err
		}
		step, err = r.git.ContinueRebase(ctx, dir)
	}
}

// keptCommits refuses a finished rebase that left the branch with no commit
// of its own, putting the branch back at P's head, where it stood before the
// rebase: a replay that drops every commit lands nothing, and finishing it
// threw the branch's work away (2026-11-16: github-outage-notices-off's two
// commits were dropped by its conflict resolution, and its merge then failed
// on a branch left empty on master's tip). The merge fails loudly naming
// both; nothing is lost.
//
// A DROP THE CONFLICT RESOLUTION DECLARED IS NO LOSS (2026-12-14:
// purge-unregistered-worktree's one commit duplicated a fix already on
// master, and its merge failed at ERROR). When the resolved rebase carries
// its repairing turn's declaration that the target already carries all of
// the branch's work (wsm.ResolvedRebase.AlreadyLanded), a rebase that drops
// every commit leaves the branch on the tip, where the declaration says its
// work is: the merge at the front concludes as already on the target with
// nothing to land, and a waiting merge's rebase leaves that conclusion to the
// front (landedOn). A declared rebase that still KEEPS a commit contradicts
// its declaration, and fails loudly as an undeclared drop does, the branch
// put back. It answers the concluded outcome, nil when the merge goes on.
func (r *run) keptCommits(ctx context.Context, p *replay, tip, targetBranch string) (*outcome, error) {
	dir, branch := r.subject.dir, r.subject.branch
	if len(p.commits) == 0 {
		return nil, nil
	}
	empty, err := r.git.IsAncestor(ctx, dir, branch, tip)
	if err != nil {
		return nil, fmt.Errorf("merge: asking whether the rebase left %s any commit beyond %s: %w", branch, short(tip), err)
	}
	entry, err := r.o.entryOf(ctx, r.repo, r.ws)
	if err != nil {
		return nil, fmt.Errorf("merge: reading whether the conflict resolution of %s declared its work already on %s: %w", branch, targetBranch, err)
	}
	declared := ""
	if entry.Resolved != nil {
		declared = entry.Resolved.AlreadyLanded
	}
	fields := dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "branch": branch, "worktree": dir, "tip": tip, "head": p.head, "commits": len(p.commits)}
	switch {
	case !empty && declared == "":
		return nil, nil
	case empty && declared != "" && r.onAnotherMerge():
		// WHAT CARRIES THE WORK HAS NOT LANDED, so the branch keeps it.
		if err := r.git.RestoreBranchHead(ctx, dir, p.head); err != nil {
			return nil, fmt.Errorf("merge: putting %s back at %s, whose work another merge of its batch brings: %w", branch, short(p.head), err)
		}
		if _, err := r.o.deps.DB.ClearResolvedRebase(ctx, r.repo, r.ws); err != nil {
			return nil, fmt.Errorf("merge: clearing the resolved rebase of %s, whose work another merge of its batch brings: %w", branch, err)
		}
		r.settleRebasing(ctx, p, "another merge of the batch brings this work already")
		return nil, r.leaveEmptyHanded(ctx)
	case empty && declared != "":
		return r.declaredLanded(ctx, tip, targetBranch, withField(fields, "declared", declared)), nil
	case !empty:
		return nil, r.putBack(ctx, p, withField(fields, "declared", declared), true,
			fmt.Sprintf("the rebase of %s onto %s kept a commit of the work its conflict resolution declared already on %s (%s)", branch, targetBranch, targetBranch, declared))
	}
	return nil, r.putBack(ctx, p, fields, false,
		fmt.Sprintf("the rebase of %s onto %s dropped all %d of its commits", branch, targetBranch, len(p.commits)))
}

// declaredLanded concludes a rebase onto TIP that dropped every commit its
// conflict resolution declared already on TARGETBRANCH (keptCommits): the
// branch stays on the tip, and the merge at the front concludes as already on the target,
// with nothing to land. A waiting merge's rebase concludes nothing, and the
// front finds its branch already on the target (landedOn). FIELDS carry the
// rebase and the declaration.
func (r *run) declaredLanded(ctx context.Context, tip, targetBranch string, fields dlog.Context) *outcome {
	r.rebasing.Lines = append(r.rebasing.Lines, textLine(fmt.Sprintf("the conflict resolution found the branch's work already on %s; nothing to merge", targetBranch)))
	if r.background {
		r.o.log(ctx, r.ws).Info("daemon.merge.rebase", "the rebase dropped every commit its conflict resolution declared already on the target; the branch stands on the tip, and the merge concludes with nothing to land once it heads the queue", fields)
		return nil
	}
	r.o.log(ctx, r.ws).Info("daemon.merge.rebase", "the rebase dropped every commit its conflict resolution declared already on the target; the merge concludes with nothing to land", fields)
	return &outcome{landed: tip, target: targetBranch, alreadyOn: targetBranch}
}

// putBack puts the branch back at P's head, where it stood before a rebase
// whose result keptCommits refuses, records the refusal at ERROR under FIELDS,
// and answers the merge's failure, opening on WHAT. CONTRADICTED is a rebase
// that kept a commit its conflict resolution declared already on the target;
// otherwise the rebase dropped every commit undeclared.
func (r *run) putBack(ctx context.Context, p *replay, fields dlog.Context, contradicted bool, what string) error {
	branch, log := r.subject.branch, r.o.log(ctx, r.ws)
	fields = withField(fields, "refused", what)
	if p.head == "" {
		log.Error("daemon.merge.rebase", "the rebase's result is refused, and no head before it was recorded to put the branch back at", fields)
		r.rebaseFailed(ctx, p, errors.New(what))
		return fmt.Errorf("merge: %s, and no head before it was recorded", what)
	}
	if err := r.git.RestoreBranchHead(ctx, r.subject.dir, p.head); err != nil {
		log.Error("daemon.merge.rebase", "the rebase's result is refused, and the branch could not be put back where it stood", withField(fields, "error", err.Error()))
		r.rebaseFailed(ctx, p, err)
		return fmt.Errorf("merge: %s, and putting it back at %s failed: %w", what, short(p.head), err)
	}
	if contradicted {
		log.Error("daemon.merge.rebase", "the conflict resolution declared the branch's work already on the target, yet the rebase kept a commit of it; the branch is put back where it stood before the rebase and the merge fails", fields)
	} else {
		log.Error("daemon.merge.rebase", "the rebase dropped every commit of the branch; the branch is put back where it stood before the rebase and the merge fails", fields)
	}
	r.rebaseFailed(ctx, p, errors.New(what))
	return fmt.Errorf("merge: %s; %s is put back at %s", what, branch, short(p.head))
}

// resumeRebase goes on with a rebase a restart interrupted, from where GIT
// says it stopped -- which the record cannot know to the commit, because the
// command that moved it may have finished after the record was written.
//
// What a rebase step can leave is exactly this: a rebase standing in the
// worktree (stopped at a break, or at a conflict), the branch on the tip (the
// last command finished it), or the branch where it stood before the rebase
// (the first command never ran). Anything else contradicts the record.
func (r *run) resumeRebase(ctx context.Context, p *replay, tip, targetBranch, branchHead string) (*outcome, error) {
	const op = "daemon.merge.resume"
	dir, branch := r.subject.dir, r.subject.branch
	if len(p.commits) == 0 {
		return r.contradiction(ctx, "the record of the rebase names no commit it replays"), nil
	}
	standing, err := r.git.RebaseInProgress(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("merge: reading whether a rebase stands in %s: %w", dir, err)
	}
	if standing {
		files, err := r.git.ConflictedFiles(ctx, dir)
		if err != nil {
			return nil, fmt.Errorf("merge: reading what conflicts in %s: %w", dir, err)
		}
		onTip, err := r.git.CommitsBetween(ctx, dir, tip, "HEAD")
		if err != nil {
			return nil, fmt.Errorf("merge: counting what stands on %s in %s: %w", short(tip), dir, err)
		}
		if len(onTip) >= len(p.commits) {
			return r.contradiction(ctx, fmt.Sprintf("a rebase still stands in %s with %d commits on %s, but the record replays only %d",
				dir, len(onTip), short(tip), len(p.commits))), nil
		}
		p.done = len(onTip)
		r.o.log(ctx, r.ws).Info(op, "the rebase goes on where git stopped it", dlog.Context{
			dlog.KeyWorkspaceID: string(r.ws), "worktree": dir, "replayed": p.done, "total": len(p.commits), "conflicted": len(files)})
		r.setStep(ctx, footer.StepRebasing, func(f *footer.MergeFacts) {
			f.Replayed, f.Total = p.done, len(p.commits)
			f.Line = rebaseCommandLine(pickLine(p.commits[p.done]))
		})
		r.resumeReplay(p)
		r.publishReplay()
		if len(files) > 0 {
			return r.replayLoop(ctx, p, gitclient.RebaseStep{Conflicted: files}, nil, tip, targetBranch)
		}
		step, err := r.git.ContinueRebase(ctx, dir)
		return r.replayLoop(ctx, p, step, err, tip, targetBranch)
	}
	onTip, err := r.git.IsAncestor(ctx, dir, tip, branch)
	if err != nil {
		return nil, fmt.Errorf("merge: asking whether %s is on %s's tip: %w", branch, targetBranch, err)
	}
	if onTip {
		r.o.log(ctx, r.ws).Info(op, "the rebase had finished before the restart; the merge goes on to its tests", dlog.Context{
			dlog.KeyWorkspaceID: string(r.ws), "worktree": dir, "total": len(p.commits)})
		p.done = max(len(p.commits)-1, 0)
		r.resumeReplay(p)
		landed, err := r.keptCommits(ctx, p, tip, targetBranch)
		if err != nil {
			return nil, err
		}
		r.replayed(ctx, p, true)
		return landed, nil
	}
	head, err := r.git.ResolveRef(ctx, dir, branch)
	if err != nil {
		return nil, fmt.Errorf("merge: resolving %s: %w", branch, err)
	}
	if head == branchHead && p.done == 0 {
		r.o.log(ctx, r.ws).Info(op, "the rebase had not begun before the restart; it begins now", dlog.Context{
			dlog.KeyWorkspaceID: string(r.ws), "worktree": dir, "total": len(p.commits)})
		return r.untilCommitted(ctx, tip, targetBranch, func() (*outcome, error) {
			r.resumeReplay(p)
			r.publishReplay()
			r.drawRebaseCommand(replayCommand)
			return r.startRebase(ctx, p, tip, targetBranch)
		})
	}
	return r.contradiction(ctx, fmt.Sprintf("no rebase stands in %s, and %s is at %s: neither on %s's tip %s nor at %s, where it stood before the recorded rebase",
		dir, branch, short(head), targetBranch, short(tip), short(branchHead))), nil
}

// rebaseSettled checks what a resumed step after the rebase stands on: no
// rebase in the worktree, and the branch on the tip it was rebased onto.
func (r *run) rebaseSettled(ctx context.Context, tip, targetBranch string) (*outcome, error) {
	dir, branch := r.subject.dir, r.subject.branch
	standing, err := r.git.RebaseInProgress(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("merge: reading whether a rebase stands in %s: %w", dir, err)
	}
	if standing {
		return r.contradiction(ctx, fmt.Sprintf("the record says the rebase of %s finished, but a rebase stands in %s", branch, dir)), nil
	}
	onTip, err := r.git.IsAncestor(ctx, dir, tip, branch)
	if err != nil {
		return nil, fmt.Errorf("merge: asking whether %s is on %s's tip: %w", branch, targetBranch, err)
	}
	if !onTip {
		return r.contradiction(ctx, fmt.Sprintf("the record says %s was rebased onto %s's tip %s, but it is not on it", branch, targetBranch, short(tip))), nil
	}
	return nil, nil
}

// replayed records one commit replayed. A rebase that finished is complete
// whatever the count read: every commit is on the tip.
func (r *run) replayed(ctx context.Context, p *replay, done bool) {
	i := p.commitAt()
	p.done++
	if done {
		p.done = len(p.commits)
	}
	now := r.o.nowMS()
	r.rebasing.commitReplayed(i, p.done, now)
	if done {
		r.rebasing.reachCommit(len(p.commits), now)
		r.rebasing.Span.settle(now, "")
		r.updateFacts(func(f *footer.MergeFacts) { f.Replayed, f.Line = p.done, nil })
		r.publishReplay()
		r.closeTab(ctx, p.round, "succeeded")
		return
	}
	r.rebasing.reachCommit(p.done, now)
	next := p.commits[p.done]
	r.updateFacts(func(f *footer.MergeFacts) { f.Replayed, f.Line = p.done, rebaseCommandLine(pickLine(next)) })
	r.publishRebasing(false)
	r.publishCommit(i, false)
	r.publishCommit(p.done, false)
}

// replayedTogether stands every commit of P but the last on the tip, each with
// its own line: the one move that finished the rebase put them there at once.
// The last is the finished rebase's to record (replayed).
func (r *run) replayedTogether(p *replay) {
	now := r.o.nowMS()
	p.done = len(p.commits) - 1
	for i := range p.done {
		r.rebasing.commitReplayed(i, i+1, now)
	}
}

// drawRebaseCommand draws TEXT as the rebase command running now.
func (r *run) drawRebaseCommand(text string) {
	r.updateFacts(func(f *footer.MergeFacts) { f.Line = rebaseCommandLine(text) })
}

// rebaseFailed settles the rebasing tab and the footer's line on a rebase
// command that failed outright, with its first error line.
func (r *run) rebaseFailed(ctx context.Context, p *replay, err error) {
	line := failureLine(err)
	r.updateFacts(func(f *footer.MergeFacts) { f.Line = rebaseFailureLine() })
	const summary = "the rebase failed"
	now := r.o.nowMS()
	if len(p.commits) > 0 {
		c := &r.rebasing.Commits[p.commitAt()]
		c.Lines = append(c.Lines, "failed: "+line)
		if !c.Span.begun() {
			c.Span.StartedMS = now
		}
		c.Span.settle(now, summary)
	} else {
		r.rebasing.Lines = append(r.rebasing.Lines, textLine("failed: "+line))
	}
	r.settleRebasing(ctx, p, summary)
}

// settleRebasing settles the rebasing tab and its ledger round as failed.
func (r *run) settleRebasing(ctx context.Context, p *replay, summary string) {
	r.rebasing.Span.settle(r.o.nowMS(), summary)
	r.publishReplay()
	r.closeTab(ctx, p.round, "failed")
}

// conflict hands a replayed commit's conflicts to the requester's session and
// answers the failed outcome when the resolution gave up. On a resolution the
// rebase continues in a new rebasing round.
func (r *run) conflict(ctx context.Context, p *replay, files []string, targetBranch string) (*outcome, error) {
	const op = "daemon.merge.conflicts"
	i := p.commitAt()
	commit := p.commits[i]
	// THE ATTEMPTS COUNT PER COMMIT (owner ruling, 2026-10-12): a conflict on
	// a commit the rebase has not met before starts its count afresh, so a
	// rebase that advanced is never failed for the attempts an earlier commit
	// took.
	if r.conflictCommit != commit.SHA {
		r.conflictCommit, r.conflictAttempts = commit.SHA, 0
	}
	r.conflictAttempts++
	p.conflicts++
	r.rebasing.Commits[i].Lines = append(r.rebasing.Commits[i].Lines, fmt.Sprintf("conflicted in %d file(s)", len(files)))
	// THE LEDGER'S REBASING ROUND ENDS AT THE CONFLICT, and the rebase goes on
	// in a new one once it is resolved. The bubble's rebasing tab and this
	// commit's subtab stay live across the resolution.
	r.closeTab(ctx, p.round, "failed")
	r.o.log(ctx, r.ws).Info(op, "a replayed commit conflicted; the requester's session resolves it", dlog.Context{
		dlog.KeyWorkspaceID: string(r.ws), "commit": commit.SHA, "files": strings.Join(files, ", "), "worktree": r.subject.dir,
		"attempt": r.conflictAttempts, "of": MaxConflictAttempts})
	return r.promptConflict(ctx, p, commit, files, targetBranch)
}

// promptConflict hands one conflict to the requester's session in a new
// conflicts round, and reads the resolution's end. It spends no attempt: the
// caller counted it, or -- a resolution a restart cut -- it is not counted.
func (r *run) promptConflict(ctx context.Context, p *replay, commit gitclient.Commit, files []string, targetBranch string) (*outcome, error) {
	i := p.commitAt()
	round := r.openTab(ctx, TabConflicts)
	r.rebasing.Commits[i].Conflict = &conflictView{Span: span{StartedMS: round.started.UnixMilli()}, Files: append([]string(nil), files...)}
	r.drawConflict(ctx, round, i, len(files))
	text, err := r.conflictBrief(commit, files, targetBranch)
	if err != nil {
		return nil, err
	}
	turn := wsm.NewTurnID()
	// THE REBASE THE TURN RESOLVES IS THE MERGE'S OWN STATE before the turn
	// exists (wsm.RecordResolvedRebase): whatever cuts this run, the next
	// one continues the rebase rather than aborting it as a cut run's
	// leftover (settleStandingRebase).
	if err := r.o.deps.DB.RecordResolvedRebase(ctx, r.repo, r.ws, wsm.ResolvedRebase{Tip: p.tip, BranchHead: p.head, Turn: turn}); err != nil {
		return nil, fmt.Errorf("merge: recording the rebase of %s onto %s that turn %s resolves: %w", r.subject.branch, short(p.tip), turn, err)
	}
	// THE HEAD RESOLVES IN PLACE, whoever waits behind it (stepsAside): the
	// next merge starts no rebase while this one's stands.
	close, err := r.handOff(ctx, AsideForConflicts, turn, text, func(d *progressDoc) {
		d.Replayed, d.ConflictFiles, d.Turn = p.done, files, string(turn)
	})
	if err != nil {
		return nil, err
	}
	return r.conflictSettled(ctx, p, round, close, commit, targetBranch, false)
}

// cutByRestart reports whether a merge turn ended because the session it ran
// in went away under a restart rather than by the agent's own hand: a turn the
// daemon reconciled with no terminal (orphaned), or -- read back on a resume --
// one whose agent died while the merge was suspended. Such a step reruns
// without spending an attempt.
func cutByRestart(close wsm.TurnClose, resumed bool) bool {
	return close == wsm.CloseOrphaned || (resumed && close == wsm.CloseAgentDied)
}

// stoppedByQueue reports whether a merge turn read back on a resume was
// killed by a hard stop of the queue (HardStop): the turn the merge recorded
// is the one the hard stop wrote down before it interrupted it. Like a cut by
// a restart, such a step reruns without spending an attempt.
func (r *run) stoppedByQueue(close wsm.TurnClose, resumed bool) bool {
	if !resumed || close != wsm.CloseKilled {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stoppedTurn != ""
}

// cutShort names what cut a merge turn short so that its step is prompted
// again without spending an attempt -- "a restart" (cutByRestart) or "the
// queue's hard stop" (stoppedByQueue) -- and answers "" for a turn that ended
// by its own hand.
func (r *run) cutShort(close wsm.TurnClose, resumed bool) string {
	switch {
	case cutByRestart(close, resumed):
		return "a restart"
	case r.stoppedByQueue(close, resumed):
		return "the queue's hard stop"
	}
	return ""
}

// MaxConflictAttempts is how many resolution attempts one commit's conflict
// gets IN A ROW before the merge fails in conflicts: one failure of the
// rebase-then-resolve cycle is one resolution attempt that left the commit
// unresolved (its turn failed, or files still conflict). A resolution that
// resolves starts the count over, and so does a conflict on another commit; an
// attempt a restart cut is prompted again and never counts. The bound is
// owner-ruled (2026-10-12): AGENTS.md, "The merge
// queue's test gate and remediation contract".
const MaxConflictAttempts = 5

// conflictBrief composes the conflict resolution's brief.
func (r *run) conflictBrief(commit gitclient.Commit, files []string, targetBranch string) (string, error) {
	text, err := r.o.deps.Briefs(BriefConflictResolve, map[string]string{
		"conflict_commit":  commitLine(commit.SHA, commit.Subject),
		"source_branch":    r.subject.branch,
		"worktree_dir":     r.subject.dir,
		"target_branch":    r.briefTarget(targetBranch),
		"conflicted_files": strings.Join(files, ", "),
		"after_give_up":    r.afterGiveUp(),
	})
	if err != nil {
		return "", fmt.Errorf("merge: composing the conflict brief: %w", err)
	}
	return text, nil
}

// afterGiveUp is what a repair brief says becomes of its agent once it gives
// the merge up. It is the ONE home of that sentence, which both repair briefs
// splice in: the merge runs in place, and hands its workspace back.
func (r *run) afterGiveUp() string {
	return afterGiveUpInPlace
}

// afterGiveUpInPlace is afterGiveUp's sentence in the workspace whose own
// branch the merge lands.
const afterGiveUpInPlace = "The workspace is yours again."

// conflictSettled reads the conflict resolution's end: the failed outcome when
// it gave up, or a new rebasing round the rebase continues in.
func (r *run) conflictSettled(ctx context.Context, p *replay, round tabRound, close wsm.TurnClose, commit gitclient.Commit, targetBranch string, resumed bool) (*outcome, error) {
	const op = "daemon.merge.conflicts"
	if err := stillWanted(ctx); err != nil {
		return nil, err
	}
	remaining, err := r.git.ConflictedFiles(ctx, r.subject.dir)
	if err != nil {
		return nil, fmt.Errorf("merge: reading what still conflicts in %s: %w", r.subject.dir, err)
	}
	// A RESOLUTION A RESTART CUT SHORT IS PROMPTED AGAIN AND NEVER COUNTS
	// (owner ruling, 2026-10-12): it did not fail, it was interrupted. So is
	// one a hard stop of the queue interrupted.
	cut := r.cutShort(close, resumed)
	stopped := r.stoppedByQueue(close, resumed)
	if cut != "" && len(remaining) > 0 {
		r.settleAgentic()
		r.settleConflictAttempt(p, cut+" cut this resolution short; it is prompted again")
		r.closeTab(ctx, round, "restarted")
		r.o.log(ctx, r.ws).Info(op, "{cut} cut the conflict resolution short; it is prompted again and spends no attempt", dlog.Context{
			"cut": cut, dlog.KeyWorkspaceID: string(r.ws), "commit": commit.SHA, "close": close.String(), "attempt": r.conflictAttempts, "of": MaxConflictAttempts})
		return r.promptConflict(ctx, p, commit, remaining, targetBranch)
	}
	why := ""
	switch {
	case close.Failed() && !stopped:
		why = fmt.Sprintf("the conflict resolution's turn ended %s", close)
	case len(remaining) > 0:
		why = fmt.Sprintf("%d file(s) still conflict: %s", len(remaining), strings.Join(remaining, ", "))
	}
	// A RESOLUTION THAT DID NOT RESOLVE IS TRIED AGAIN on the same commit, up
	// to MaxConflictAttempts in a row (owner ruling, 2026-10-12); only then
	// does the merge fail.
	if why != "" && r.conflictAttempts < MaxConflictAttempts {
		r.settleAgentic()
		retry := fmt.Sprintf("attempt %d of %d did not resolve it (%s); trying again", r.conflictAttempts, MaxConflictAttempts, why)
		r.settleConflictAttempt(p, retry)
		r.closeTab(ctx, round, "failed")
		r.o.log(ctx, r.ws).Info(op, "the conflict resolution did not resolve the commit; the session tries again", dlog.Context{
			dlog.KeyWorkspaceID: string(r.ws), "commit": commit.SHA, "attempt": r.conflictAttempts, "of": MaxConflictAttempts, "why": why})
		files := remaining
		if len(files) == 0 {
			files, err = r.git.ConflictedFiles(ctx, r.subject.dir)
			if err != nil {
				return nil, fmt.Errorf("merge: reading what still conflicts in %s: %w", r.subject.dir, err)
			}
		}
		return r.conflict(ctx, p, files, targetBranch)
	}
	if why != "" {
		summary := fmt.Sprintf("conflict resolution gave up: %s; the rebase is left in progress in %s", why, r.subject.dir)
		r.settleAgentic()
		i, now := p.commitAt(), r.o.nowMS()
		r.settleConflict(i, now, summary)
		r.rebasing.Commits[i].Span.settle(now, summary)
		r.rebasing.Span.settle(now, summary)
		r.publishRebasing(false)
		r.publishCommit(i, false)
		r.closeTab(ctx, round, "failed")
		r.o.log(ctx, r.ws).Info(op, "the conflict resolution gave up; the merge fails and the rebase is left in progress", dlog.Context{
			dlog.KeyWorkspaceID: string(r.ws), "why": why, "worktree": r.subject.dir})
		out := failedIn(footer.FailedConflicts, summary)
		return &out, nil
	}
	r.settleAgentic()
	i := p.commitAt()
	r.settleConflict(i, r.o.nowMS(), "")
	c := &r.rebasing.Commits[i]
	c.Lines = append(c.Lines, "the conflict is resolved; the rebase continues")
	r.publishRebasing(false)
	r.publishCommit(i, false)
	r.closeTab(ctx, round, "succeeded")
	// A RESOLUTION THAT RESOLVED ENDS THE RUN OF FAILURES: the next conflict
	// starts its count afresh.
	r.conflictCommit, r.conflictAttempts = "", 0
	// THE REBASE CONTINUES IN A NEW LEDGER ROUND, drawn in the same rebasing
	// tab and the same commit's subtab.
	p.round = r.openTab(ctx, TabRebasing)
	r.setStep(ctx, footer.StepRebasing, func(f *footer.MergeFacts) {
		f.Replayed, f.Total = p.done, len(p.commits)
		f.Line = rebaseCommandLine("git rebase --continue")
	})
	if err := r.checkpoint(ctx, TabRebasing, func(d *progressDoc) {
		d.Replayed, d.ConflictFiles, d.Turn = p.done, nil, ""
	}); err != nil {
		return nil, err
	}
	return nil, nil
}

// resumeConflict goes on with a conflict resolution a restart interrupted: the
// requester's session still runs (or ran) the resolution turn, so the merge
// reattaches to that turn, reads its end, and continues the rebase.
func (r *run) resumeConflict(ctx context.Context, p *replay, tip, targetBranch string, res *progressDoc) (*outcome, error) {
	dir := r.subject.dir
	standing, err := r.git.RebaseInProgress(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("merge: reading whether a rebase stands in %s: %w", dir, err)
	}
	if !standing {
		return r.contradiction(ctx, fmt.Sprintf("the record says a conflict of the rebase in %s was being resolved, but no rebase stands there", dir)), nil
	}
	if len(p.commits) == 0 {
		return r.contradiction(ctx, "the record of the conflict resolution names no commit the rebase replays"), nil
	}
	i := p.commitAt()
	commit := p.commits[i]
	round := r.activeRound()
	r.resumeReplay(p)
	if r.rebasing.Commits[i].Conflict == nil {
		r.rebasing.Commits[i].Conflict = &conflictView{Span: span{StartedMS: round.started.UnixMilli()}, Files: append([]string(nil), res.ConflictFiles...)}
	}
	r.publishReplay()
	r.drawConflict(ctx, round, i, len(res.ConflictFiles))
	text, err := r.conflictBrief(commit, res.ConflictFiles, targetBranch)
	if err != nil {
		return nil, err
	}
	close, err := r.reattachRepair(ctx, res, text, AsideForConflicts)
	if err != nil {
		return nil, err
	}
	if gaveUp, err := r.conflictSettled(ctx, p, round, close, commit, targetBranch, true); err != nil || gaveUp != nil {
		return gaveUp, err
	}
	step, err := r.git.ContinueRebase(ctx, dir)
	return r.replayLoop(ctx, p, step, err, tip, targetBranch)
}

// testAndFix gates the rebased branch, fixing and gating again up to
// MaxFixAttempts times, starting at fixing attempt fromAttempt. It answers the
// gated head, or the failed outcome. resumeTests runs the first gate in the
// tests round a restart left live.
func (r *run) testAndFix(ctx context.Context, tip, targetBranch string, fromAttempt int, resumeTests bool) (string, *outcome, error) {
	from := r.testedFrom(tip)
	for attempt := fromAttempt; ; attempt++ {
		head, err := r.git.ResolveRef(ctx, r.subject.dir, r.subject.branch)
		if err != nil {
			return "", nil, fmt.Errorf("merge: resolving %s: %w", r.subject.branch, err)
		}
		if out, err := r.branchConfigUnreadable(ctx, head); err != nil || out != nil {
			return "", out, err
		}
		// AN UNTESTED LOCAL MERGE HAS NO GATE (repoconfig.v1.DeployTestsUntested):
		// the rebased head lands as it stands, with no tests round, no fixing
		// attempt and no handover check.
		if r.target.untested() {
			r.o.log(ctx, r.ws).Info("daemon.merge.tests", "the repository's local merge runs no tests; the rebased branch lands untested", dlog.Context{
				dlog.KeyWorkspaceID: string(r.ws), "head": head, "tip": tip, "target": targetBranch})
			return head, nil, nil
		}
		// A FIXING ATTEMPT THAT COMMITTED NOTHING RUNS NO SUITE (owner ruling,
		// 2026-11-17): the gate would run again on the very head that failed,
		// spending a whole run to fail as before. An agent that cannot fix
		// the failures gives its merge up (GiveUp); a turn that ends with no
		// commit fails the merge here.
		if r.failedHead != "" && head == r.failedHead {
			// UNLESS EVERY TEST THE GATE FAILED IS A RACE THE DAEMON FOUND
			// (owner ruling, 2026-11-25): the repair's reruns passed each on
			// the inputs it failed on, so the merge queue lead owns their fix,
			// and the suites run again on the same head.
			races, err := r.racesOnly(ctx)
			if err != nil {
				return "", nil, err
			}
			if !races {
				out := r.fixesCommittedNothing(ctx, head)
				return "", &out, nil
			}
			r.o.log(ctx, r.ws).Info("daemon.merge.fixes", "the fixing attempt committed nothing, but every test the gate failed passed on its inputs and is a race finding the merge queue lead owns; the suites run again", dlog.Context{
				dlog.KeyWorkspaceID: string(r.ws), "head": head, "archive": r.failedArchive})
			r.failedHead, r.failedArchive = "", ""
		}
		if attempt == fromAttempt && !resumeTests {
			reused, err := r.reuseTested(ctx, from, head)
			if err != nil {
				return "", nil, err
			}
			if reused {
				r.fixesUsed = 0
				out, err := r.checkHandoverAlone(ctx, from, head)
				if err != nil || out != nil {
					return "", out, err
				}
				return head, nil, nil
			}
			// ONLY BEFORE ITS FIRST TESTS does a batch give way to a fixed one.
			if attempt == 0 {
				if err := r.giveWayBeforeTests(ctx); err != nil {
					return "", nil, err
				}
			}
		}
		var round tabRound
		if resumeTests && attempt == fromAttempt {
			round = r.activeRound()
		} else {
			round = r.openTestsRound(ctx)
			if err := r.beginGateLog(round); err != nil {
				return "", nil, err
			}
		}
		// EVERY STEP'S RECORD NAMES ITS ATTEMPT'S TIP AND TARGET: a branch
		// already on the tip took no rebasing step to record them. Each of the
		// gate's phases is recorded the same way.
		checkpoint := func(phase int) error {
			return r.checkpoint(ctx, TabTests, func(d *progressDoc) {
				d.TargetBranch, d.Tip, d.GatePhase = targetBranch, tip, phase
				d.FixAttempt, d.Turn = attempt, ""
				d.setFailingRun(failingRun{})
			})
		}
		// A RESUMED GATE KEEPS THE PHASE ITS RECORD NAMES, and every other
		// gate starts at its first.
		phase := 0
		if resumeTests && attempt == fromAttempt {
			r.mu.Lock()
			phase = r.prog.GatePhase
			r.mu.Unlock()
		}
		if err := checkpoint(phase); err != nil {
			return "", nil, err
		}
		verdict, incompatible, err := r.gateBesideHandover(ctx, round, from, head, checkpoint)
		if err != nil {
			return "", nil, err
		}
		switch {
		case verdict.broken != "":
			out := failedIn(footer.FailedOther, verdict.broken)
			return "", &out, nil
		case verdict.result.Passed:
			if incompatible != nil {
				return "", incompatible, nil
			}
			return head, nil, nil
		case attempt == MaxFixAttempts:
			out := r.fixesExhausted(ctx, verdict.result.ArchivePath, nil)
			return "", &out, nil
		}
		r.failedHead, r.failedArchive = head, verdict.result.ArchivePath
		// THE WHOLE SUITE RAN AND FAILED: a head with a merge in line behind it
		// steps aside to fix out of line, for the fixing-tests slot, so that
		// merge takes the head (remediate.go); otherwise it fixes in place.
		if gaveUp, err := r.fixThen(ctx, attempt+1, verdict, targetBranch, true); err != nil || gaveUp != nil {
			return "", gaveUp, err
		}
		r.fixesUsed = attempt + 1
		// A MERGE TAKEN OUT OF THE BATCH during its repair leaves nothing to test
		// here: the batch is brought together without it first.
		if r.batch != nil {
			if now, err := r.landsOn(ctx); err != nil {
				return "", nil, err
			} else if now != tip || !r.batch.last {
				return "", nil, errNotItsTurn
			}
		}
	}
}

// keepPass records that the gate passed HEAD, rebased onto TIP.
func (r *run) keepPass(ctx context.Context, tip, head string) error {
	// A PASSING GATE ENDS THE RUN OF FAILURES: a later failure (a start-over
	// on a moved target) starts its count afresh.
	r.fixesUsed = 0
	r.failedHead, r.failedArchive = "", ""
	// THE PASS IS KEPT FOR A START-OVER (owner ruling, 2026-10-12): a merge
	// whose target moves before it commits rebases again, and when that rebase
	// gives the very tree that passed, the tests are not run again
	// (reuseTested).
	tree, err := r.git.TreeOf(ctx, r.subject.dir, head)
	if err != nil {
		return fmt.Errorf("merge: reading the tree of %s: %w", short(head), err)
	}
	r.tested = &testedDoc{Base: tip, Head: head, Tree: tree, Own: true}
	return nil
}

// branchConfigUnreadable fails a merge whose rebased branch carries a
// lifecycle config the daemon running its queue cannot read, before it is
// tested or lands.
//
// THE CONFIG A LANDING COMMITS IS READ BY THIS BUILD UNTIL THE NEXT ONE
// SERVES: a field added to repoconfig.v1.LifecycleConfig and named by the
// repository's config in the same landing would leave this daemon refusing
// the whole config (deploy_config_invalid) for every merge it admits after
// it. So the field's support lands first, and a later change names it; this
// check makes the order the gate's, not the author's memory.
func (r *run) branchConfigUnreadable(ctx context.Context, head string) (*outcome, error) {
	const op = "daemon.merge.branch_config"
	_, err := r.o.deps.DeployConfig.Load(r.subject.dir)
	if err == nil {
		return nil, nil
	}
	var missing *lifecycleconfig.MissingError
	var invalid *lifecycleconfig.InvalidError
	var why string
	switch {
	case errors.As(err, &missing):
		// A BRANCH THAT CARRIES NO CONFIG names no field this daemon could
		// lack: the repository's config is its main checkout's, read as it
		// always is (deployTargetFor).
		r.o.log(ctx, r.ws).Debug(op, "the rebased branch carries no lifecycle config; nothing on it to check", dlog.Context{
			dlog.KeyWorkspaceID: string(r.ws), "dir": r.subject.dir, "path": missing.Path})
		return nil, nil
	case errors.As(err, &invalid):
		why = fmt.Sprintf("the branch's lifecycle config %s is one the daemon running this queue cannot read (%s); land the support for a new field first, and name the field in a later change", invalid.Path, invalid.Detail)
	default:
		return nil, fmt.Errorf("merge: reading the lifecycle config of %s at %s: %w", r.subject.dir, short(head), err)
	}
	r.o.log(ctx, r.ws).Warn(op, "the rebased branch's lifecycle config cannot be read by this daemon; the merge fails before its gate", dlog.Context{
		dlog.KeyWorkspaceID: string(r.ws), "dir": r.subject.dir, "head": head, "error": err.Error()})
	out := failedIn(footer.FailedOther, why)
	return &out, nil
}

// fixesCommittedNothing fails a merge whose fixing attempt ended with the
// branch still at HEAD, the head its suite failed on: the record at INFO, and
// the tests tab settled failed, with the one summary.
func (r *run) fixesCommittedNothing(ctx context.Context, head string) outcome {
	summary := fmt.Sprintf("the fixing attempt committed nothing to %s, so the suite is not run again on %s, the head it failed on", r.subject.branch, short(head))
	r.o.log(ctx, r.ws).Info("daemon.merge.fixes", "the fixing attempt committed nothing; the merge fails without running the suite again", dlog.Context{
		dlog.KeyWorkspaceID: string(r.ws), "head": head, "branch": r.subject.branch})
	r.settleTesting(summary)
	return failedIn(footer.FailedTests, summary)
}

// fixesExhausted fails a merge whose last fixing attempt left suites failing:
// the outcome, the record at INFO (with EXTRA's fields), and the tests tab
// settled failed, all with the one summary.
func (r *run) fixesExhausted(ctx context.Context, archive string, extra dlog.Context) outcome {
	summary := fmt.Sprintf("the tests still fail after %d fixing attempts; the whole run is archived at %s", MaxFixAttempts, archive)
	fields := dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "attempts": MaxFixAttempts, "archive": archive}
	for k, v := range extra {
		fields[k] = v
	}
	r.o.log(ctx, r.ws).Info("daemon.merge.fixes", "the last fixing attempt left suites failing; the merge fails", fields)
	r.settleTesting(summary)
	return failedIn(footer.FailedTests, summary)
}

// fixThen hands one failing run to the requester's session, which repairs the
// branch in its worktree: fixing attempt x of MaxFixAttempts. It answers the
// failed outcome when the agent escalated, and steps the merge aside for the
// fixing-tests slot when MAYSTEPASIDE and it has a merge in line behind it
// (handOff).
func (r *run) fixThen(ctx context.Context, attempt int, failing gateVerdict, targetBranch string, mayStepAside bool) (*outcome, error) {
	// THE AGENT RUNS EXACTLY THE FAILING TESTS (owner ruling, 2026-10-12): they
	// are read off the failing run's archive into the worktree and the brief.
	//
	// THEY ARE READ HERE ONLY, by the roster the failing gate selected with, and
	// recorded with the attempt: a resume or a repeated prompt finds the tree as
	// the fixing turn left it, which may not compile, under a daemon newer than
	// it, which may ask what it cannot answer (2026-12-25: a merge whose fix was
	// finished failed that way at its resume).
	result := failing.result
	tests, err := r.writeFailingTests(ctx, result.ArchivePath, failing.roster)
	if err != nil {
		return nil, err
	}
	return r.promptFixThen(ctx, attempt, failingRun{
		suites: failedSuites(result.Suites), archive: result.ArchivePath, tail: result.Tail, tests: tests,
	}, targetBranch, mayStepAside)
}

// failingRun is the failing gate run a fixing attempt repairs, as its brief
// states it: the suites it failed, its archive and that archive's tail, and
// its failing tests as FailingTestsFile lists them.
type failingRun struct {
	suites               []string
	archive, tail, tests string
}

// failingRun is the failing run the record's fixing attempt repairs.
func (d *progressDoc) failingRun() failingRun {
	return failingRun{suites: d.FailingSuites, archive: d.FailingArchive, tail: d.FailingTail, tests: d.FailingTests}
}

// setFailingRun records the failing run a fixing attempt repairs; the zero
// value clears it.
func (d *progressDoc) setFailingRun(f failingRun) {
	d.FailingSuites, d.FailingArchive, d.FailingTail, d.FailingTests = f.suites, f.archive, f.tail, f.tests
}

// promptFix submits fixing attempt x's brief in a new fixes round, drawn as
// the sub-subtab of the run it follows, and reads its end, in place.
func (r *run) promptFix(ctx context.Context, attempt int, failing failingRun, targetBranch string) (*outcome, error) {
	return r.promptFixThen(ctx, attempt, failing, targetBranch, false)
}

// promptFixThen is promptFix, stepping the merge aside for the fixing-tests
// slot when MAYSTEPASIDE and it has a merge in line behind it (handOff).
func (r *run) promptFixThen(ctx context.Context, attempt int, failing failingRun, targetBranch string, mayStepAside bool) (*outcome, error) {
	n := r.testsRound()
	round := r.openTab(ctx, TabFixes)
	r.drawFixing(ctx, round, n, attempt, failing.suites)
	text, err := r.fixBrief(attempt, failing, targetBranch)
	if err != nil {
		return nil, err
	}
	turn := wsm.NewTurnID()
	record := func(d *progressDoc) {
		d.FixAttempt, d.Turn, d.FixFromHead = attempt, string(turn), r.failedHead
		d.setFailingRun(failing)
	}
	var close wsm.TurnClose
	if mayStepAside {
		close, err = r.handOff(ctx, AsideForTests, turn, text, record)
	} else {
		close, err = r.handOffInPlace(ctx, AsideForTests, turn, text, record)
	}
	if err != nil {
		return nil, err
	}
	out, err := r.fixSettled(ctx, round, n, attempt, failing, targetBranch, close, false)
	return r.settledOnTheQueuesModel(ctx, out, err)
}

// fixBrief composes one fixing attempt's brief.
func (r *run) fixBrief(attempt int, failing failingRun, targetBranch string) (string, error) {
	text, err := r.o.deps.Briefs(BriefTestFailureResolve, map[string]string{
		"source_branch":      r.subject.branch,
		"worktree_dir":       r.subject.dir,
		"target_branch":      r.briefTarget(targetBranch),
		"failing_suites":     strings.Join(failing.suites, ", "),
		"archive_path":       failing.archive,
		"failure_tail":       failing.tail,
		"attempt":            fmt.Sprintf("%d", attempt),
		"max_attempts":       fmt.Sprintf("%d", MaxFixAttempts),
		"failing_tests_file": filepath.Join(r.subject.dir, FailingTestsFile),
		"failing_tests":      failing.tests,
		"after_give_up":      r.afterGiveUp(),
	})
	if err != nil {
		return "", fmt.Errorf("merge: composing the test-failure brief: %w", err)
	}
	return text, nil
}

// fixSettled reads a fixing attempt's end: the failed outcome when the agent
// escalated, nil when the gate runs again. An attempt a restart cut short is prompted again as the same attempt, in the
// same run's fixing sub-subtab: it never counts (owner ruling, 2026-10-12).
func (r *run) fixSettled(ctx context.Context, round tabRound, n, attempt int, failing failingRun, targetBranch string, close wsm.TurnClose, resumed bool) (*outcome, error) {
	const op = "daemon.merge.fixes"
	if err := stillWanted(ctx); err != nil {
		return nil, err
	}
	if cut := r.cutShort(close, resumed); cut != "" {
		r.settleAgentic()
		r.publishFixing(n, round.settled(r.o.nowMS(), cut+" cut this fixing attempt short; it is prompted again"), attempt)
		r.closeTab(ctx, round, "restarted")
		r.o.log(ctx, r.ws).Info(op, "{cut} cut the fixing attempt short; it is prompted again and spends no attempt", dlog.Context{
			"cut": cut, dlog.KeyWorkspaceID: string(r.ws), "attempt": attempt, "of": MaxFixAttempts, "close": close.String()})
		// THE REPEATED PROMPT HANDS OVER WHAT THE FIRST DID, in the file too,
		// which the cut turn may have changed.
		if err := r.putFailingTests(ctx, failing.tests); err != nil {
			return nil, err
		}
		return r.promptFix(ctx, attempt, failing, targetBranch)
	}
	// A FIXING TURN NEVER HANDS THE MERGE BACK WITH UNCOMMITTED WORK: the
	// rebase that follows refuses a dirty worktree, which once failed a whole
	// merge whose fix was committed 32 s later (2026-10-31). The merge keeps
	// its place and prompts the workspace to commit instead.
	if gaveUp, err := r.requireCommitted(ctx, round, n, attempt, targetBranch); err != nil || gaveUp != nil {
		return gaveUp, err
	}
	r.settleAgentic()
	r.settleFixing(round, n, attempt, "")
	r.publishTesting(false)
	r.closeTab(ctx, round, "succeeded")
	return nil, nil
}

// requireCommitted holds a fixing attempt whose turn ended until its worktree
// is clean: each time it is not, the workspace's session is prompted to commit
// (BriefFixCommit) while the merge keeps its place, up to MaxCommitPrompts
// times. It answers nil once the worktree is clean, and the failed outcome
// when it is still dirty after the last prompt.
func (r *run) requireCommitted(ctx context.Context, round tabRound, n, attempt int, targetBranch string) (*outcome, error) {
	clean, err := r.promptUntilCommitted(ctx, commitAsk{
		op:        "daemon.merge.fixes",
		brief:     BriefFixCommit,
		reading:   "after the fixing turn",
		origin:    fixOrigin,
		tab:       TabFixes,
		fields:    dlog.Context{"attempt": attempt},
		vars:      r.commitBriefVars(targetBranch),
		prompted:  logsite.Msg("the fixing turn ended with uncommitted changes; the workspace is prompted to commit them and the merge keeps its place"),
		committed: logsite.Msg("the fixing attempt's changes are committed; the merge goes on"),
	}, new(int))
	if err != nil || clean {
		return nil, err
	}
	why := fmt.Sprintf("the fixing attempt left uncommitted changes in %s after %d prompts to commit them", r.subject.dir, MaxCommitPrompts)
	return r.fixGaveUp(ctx, round, n, attempt, why), nil
}

// commitBriefVars are the values every commit brief takes beyond its prompt
// count: the branch, its worktree and the target.
func (r *run) commitBriefVars(targetBranch string) map[string]string {
	return map[string]string{
		"source_branch": r.subject.branch,
		"worktree_dir":  r.subject.dir,
		"target_branch": r.briefTarget(targetBranch),
	}
}

// commitAsk is one step's prompt to commit what its worktree holds: the
// record operation, the brief and its values beyond the prompt count, the
// turn's origin, the progress tab the turn is recorded in ("" records none),
// the record's own fields, when its clean check reads (for its error), and
// the messages it is prompted and committed with.
type commitAsk struct {
	op, brief, reading  string
	vars                map[string]string
	origin              conversationv1.PromptOrigin
	tab                 string
	fields              dlog.Context
	prompted, committed logsite.Message
}

// promptUntilCommitted is THE ONE commit prompt of a merge that met
// uncommitted changes in the worktree it works in: while the worktree is not
// clean, the workspace's session is prompted to commit (ASK's brief) while
// the merge keeps its place, until USED reaches MaxCommitPrompts. It answers
// true once the worktree is clean, false when it is still dirty after the
// last prompt.
func (r *run) promptUntilCommitted(ctx context.Context, ask commitAsk, used *int) (bool, error) {
	dir := r.subject.dir
	prompted := false
	for {
		clean, err := r.git.IsClean(ctx, dir)
		if err != nil {
			return false, fmt.Errorf("merge: reading whether %s is clean %s: %w", dir, ask.reading, err)
		}
		fields := dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "lease": string(r.lease.ID), "worktree": dir}
		for k, v := range ask.fields {
			fields[k] = v
		}
		if clean {
			if prompted {
				fields["prompts"] = *used
				r.o.log(ctx, r.ws).Log(dlog.LevelInfo, ask.op, ask.committed, fields)
			}
			return true, nil
		}
		if *used >= MaxCommitPrompts {
			return false, nil
		}
		*used++
		prompted = true
		fields["prompt"], fields["of"] = *used, MaxCommitPrompts
		r.o.log(ctx, r.ws).Log(dlog.LevelInfo, ask.op, ask.prompted, fields)
		vars := map[string]string{"prompt": fmt.Sprintf("%d", *used), "max_prompts": fmt.Sprintf("%d", MaxCommitPrompts)}
		for k, v := range ask.vars {
			vars[k] = v
		}
		text, err := r.o.deps.Briefs(ask.brief, vars)
		if err != nil {
			return false, fmt.Errorf("merge: composing the commit brief: %w", err)
		}
		fixer, err := r.fixer(ctx)
		if err != nil {
			return false, err
		}
		if text, err = r.forBatch(ctx, fixer, text); err != nil {
			return false, err
		}
		turn := wsm.NewTurnID()
		if ask.tab != "" {
			if err := r.checkpoint(ctx, ask.tab, func(d *progressDoc) { d.Turn, d.Fixer = string(turn), string(fixer) }); err != nil {
				return false, err
			}
		}
		if _, err := r.o.submitThen(ctx, fixer, turn, text, ask.origin, nil); err != nil {
			return false, err
		}
		if err := stillWanted(ctx); err != nil {
			return false, err
		}
	}
}

// fixGaveUp settles a fixing attempt that ended the merge, for WHY: its
// fixing sub-subtab and the tests tab settle failed, the round closes failed,
// and the merge fails in its tests.
func (r *run) fixGaveUp(ctx context.Context, round tabRound, n, attempt int, why string) *outcome {
	r.settleAgentic()
	r.settleFixing(round, n, attempt, why)
	r.settleTesting(why)
	r.closeTab(ctx, round, "failed")
	r.o.log(ctx, r.ws).Info("daemon.merge.fixes", "the fixing attempt gave up; the merge fails", dlog.Context{
		dlog.KeyWorkspaceID: string(r.ws), "attempt": attempt, "why": why})
	out := failedIn(footer.FailedTests, why)
	return &out
}

// resumeFix goes on with a fixing attempt a restart interrupted: the merge
// reattaches to the fixing turn and reads its end.
func (r *run) resumeFix(ctx context.Context, res *progressDoc, targetBranch string) (*outcome, error) {
	round := r.activeRound()
	n := r.testsRound()
	// THE RECORD HOLDS THE WHOLE BRIEF, its failing tests included, so a
	// resume asks the worktree's tree nothing (fixThen).
	failing := res.failingRun()
	r.drawFixing(ctx, round, n, res.FixAttempt, failing.suites)
	if failing.tests == "" {
		var err error
		if failing.tests, err = r.unrecordedFailingTests(); err != nil {
			return nil, err
		}
	}
	if err := r.putFailingTests(ctx, failing.tests); err != nil {
		return nil, err
	}
	text, err := r.fixBrief(res.FixAttempt, failing, targetBranch)
	if err != nil {
		return nil, err
	}
	close, err := r.reattachRepair(ctx, res, text, AsideForTests)
	if err != nil {
		return nil, err
	}
	r.failedHead, r.failedArchive = res.FixFromHead, failing.archive
	out, err := r.fixSettled(ctx, round, n, res.FixAttempt, failing, targetBranch, close, true)
	return r.settledOnTheQueuesModel(ctx, out, err)
}

// settledOnTheQueuesModel passes a fixing attempt's settled answer on after
// switching the workspace back from the repair's model to the queue's, when
// the attempt ended in an answer. An error answer (a cut, a stop) leaves the
// session where it is: the merge repairs again, or resumes, on the repair's
// model.
func (r *run) settledOnTheQueuesModel(ctx context.Context, out *outcome, err error) (*outcome, error) {
	// WHO REPAIRS A BATCH keeps its own model.
	r.mu.Lock()
	own := r.prog.fixerFor(r.ws) == r.ws
	r.mu.Unlock()
	if err == nil && own {
		r.o.backToEnqueueModel(ctx, r.ws)
	}
	return out, err
}

// failedSuites names the suites a run failed, in the gate's order.
func failedSuites(suites []*frontendv1.FeedMergeTestSuite) []string {
	var out []string
	for _, suite := range suites {
		if suite.GetFailed() != nil {
			out = append(out, suite.GetName())
		}
	}
	return out
}

// commit makes the merge commit of the gated head onto tip and fast-forwards
// the target to it -- unless the target moved since this attempt's rebase
// began, which starts the process over on its new tip.
func (r *run) commit(ctx context.Context, tip, head, targetBranch string) (outcome, bool, error) {
	const op = "daemon.merge.commit"
	now, err := r.landsOn(ctx)
	if err != nil {
		return outcome{}, false, err
	}
	if now != tip || (r.batch != nil && !r.batch.last) {
		r.o.log(ctx, r.ws).Info(op, "the target moved since the rebase began; the merge starts over on its new tip", dlog.Context{
			dlog.KeyWorkspaceID: string(r.ws), "target": targetBranch, "rebased_on": tip, "tip": now})
		return outcome{}, true, nil
	}
	round := r.openTab(ctx, TabCommitting)
	if err := r.checkpoint(ctx, TabCommitting, func(d *progressDoc) {
		d.TargetBranch, d.Tip, d.Head, d.MergeCommit, d.Turn = targetBranch, tip, head, "", ""
	}); err != nil {
		return outcome{}, false, err
	}
	return r.commitIn(ctx, round, tip, head, targetBranch)
}

// commitIn is the committing step in its round: the merge commit made of the
// gated head's own tree, RECORDED, and the target fast-forwarded to it.
func (r *run) commitIn(ctx context.Context, round tabRound, tip, head, targetBranch string) (outcome, bool, error) {
	const op = "daemon.merge.commit"
	target := r.subject.targetDir
	message := mergeMessage(targetBranch, r.subject.branch)
	settle := r.drawCommitting(ctx, round, message)
	commit, failure, err := r.mergeOnto(ctx, tip, head, message)
	if err != nil {
		settle(failure)
		return outcome{}, false, err
	}
	// NOTHING LANDS UNDER ANOTHER IDENTITY (identity.go): every commit the
	// fast-forward would bring in, the merge commit included, is the global
	// identity's.
	refused, err := r.checkIdentities(ctx, tip, commit, targetBranch)
	if err != nil {
		settle("the identities of the commits to land could not be read")
		return outcome{}, false, err
	}
	if refused != "" {
		settle(refused)
		return failedIn(footer.FailedOther, refused), false, nil
	}
	// AN ABANDONED MERGE NEVER MOVES THE TARGET, whatever its steps managed to
	// finish before the abandon reached them.
	if err := stillWanted(ctx); err != nil {
		settle("the merge was abandoned before the target moved")
		return outcome{}, false, err
	}
	// THE MERGE COMMIT IS RECORDED BEFORE THE TARGET MOVES TO IT: a resume
	// then knows whether the fast-forward it finds already happened.
	if err := r.checkpoint(ctx, TabCommitting, func(d *progressDoc) { d.MergeCommit = commit }); err != nil {
		settle("the merge's progress could not be recorded before the target moved")
		return outcome{}, false, err
	}
	if err := r.git.FastForward(ctx, target, commit); err != nil {
		settle("the target could not be fast-forwarded to the merge commit")
		return outcome{}, false, fmt.Errorf("merge: fast-forwarding %s to %s: %w", targetBranch, commit, err)
	}
	settle("")
	r.o.log(ctx, r.ws).Info(op, "the target was fast-forwarded to the merge commit of the gated branch", dlog.Context{
		dlog.KeyWorkspaceID: string(r.ws), "target": targetBranch, "commit": commit, "gated": head})
	out, err := r.landed(ctx, commit, tip, targetBranch)
	return out, false, err
}

// mergeMessage is the message of the merge commit bringing BRANCH into
// TARGETBRANCH.
func mergeMessage(targetBranch, branch string) string {
	return fmt.Sprintf("merge(%s): %s", targetBranch, branch)
}

// drawCommitting draws ROUND as making the merge commit MESSAGE, and answers what
// settles it: by the failure it is told, or as done for none.
func (r *run) drawCommitting(ctx context.Context, round tabRound, message string) (settle func(failure string)) {
	r.setStep(ctx, footer.StepCommitting, func(f *footer.MergeFacts) { f.Line = committingLine(message) })
	r.upsert(round, committingTab(round.live(), message))
	return func(failure string) {
		r.upsert(round, committingTab(round.settled(r.o.nowMS(), failure), message))
		outcome := "succeeded"
		if failure != "" {
			outcome = "failed"
		}
		r.closeTab(ctx, round, outcome)
	}
}

// mergeOnto makes the merge commit of the rebased HEAD onto TIP of HEAD's own
// tree, and moves no branch. A FAILURE is said in the words its round settles on,
// beside the error.
func (r *run) mergeOnto(ctx context.Context, tip, head, message string) (commit, failure string, err error) {
	commit, err = r.git.CommitMerge(ctx, gitclient.MergeCommit{Dir: r.subject.dir, Base: tip, Head: head, Message: message})
	if err != nil {
		return "", "the merge commit could not be made", fmt.Errorf("merge: making the merge commit of %s onto %s: %w", short(head), short(tip), err)
	}
	return commit, "", nil
}

// landed reads what a merge commit targetBranch now carries brought in, and
// tags it with the merge's version, counted from base: the tip it landed on, or
// the target's tip when a resume finds the merge already landed.
//
// It answers an error only for the daemon's exit while tagging, which stops
// the step before its landing is recorded (tagVersion).
func (r *run) landed(ctx context.Context, commit, base, targetBranch string) (outcome, error) {
	// THE MERGES BEFORE IT IN ITS BATCH LANDED WITH IT, and take their versions
	// first (batchLanded).
	brought, err := r.batchLanded(ctx, commit, base)
	if err != nil {
		return outcome{}, err
	}
	version, err := r.tagVersion(ctx, r.source.Version, commit, base)
	if err != nil {
		return outcome{}, err
	}
	commits, err := r.git.LandedRange(ctx, r.subject.targetDir, commit)
	if err != nil && (r.stopping(err) || r.cut(err)) {
		return outcome{landed: commit, target: targetBranch, version: version}, nil
	}
	if err != nil {
		// THE LANDING HAS HAPPENED. A range that will not read is a fault in
		// the account of it, not a failed merge: it is recorded, and the run
		// concludes as merged with no range (so no deploy is told of it).
		r.o.log(ctx, r.ws).Error("daemon.merge.commit", "the landed merge's range could not be read; no deploy is told of it", dlog.Context{
			dlog.KeyWorkspaceID: string(r.ws), "commit": commit, "error": err.Error()})
		commits = nil
	}
	return outcome{landed: commit, target: targetBranch, commits: append(brought, commits...), version: version}, nil
}

// resumeCommit goes on with a committing step a restart interrupted. What the
// step can leave is: the target carrying the recorded merge commit (the
// fast-forward happened, whatever landed on top of it since), or the target
// still at the tip (it did not, and the commit is made again). A target that
// moved without the recorded commit moved under the merge, and the process
// starts over on it exactly as it would have before the restart.
//
// CARRIED, NOT EQUAL: a direct landing made while the daemon was away stands
// on the merge commit, so the target's tip is no longer that commit. Read as
// "moved elsewhere", the landed merge concluded as already on its target, with
// no version tag, no landing record and no deploy.
func (r *run) resumeCommit(ctx context.Context, res *progressDoc) (outcome, bool, error) {
	const op = "daemon.merge.resume"
	target, branch := r.subject.targetDir, r.subject.branch
	round := r.activeRound()
	now, err := r.git.ResolveRef(ctx, target, "HEAD")
	if err != nil {
		return outcome{}, false, fmt.Errorf("merge: resolving %s's tip: %w", target, err)
	}
	message := mergeMessage(res.TargetBranch, branch)
	carried, err := r.targetCarries(ctx, now, res)
	if err != nil {
		return outcome{}, false, err
	}
	if carried {
		r.o.log(ctx, r.ws).Info(op, "the target was fast-forwarded to the merge commit before the restart; the merge has landed", dlog.Context{
			dlog.KeyWorkspaceID: string(r.ws), "target": res.TargetBranch, "commit": res.MergeCommit, "tip": now})
		r.upsert(round, committingTab(round.settled(r.o.nowMS(), ""), message))
		r.closeTab(ctx, round, "succeeded")
		// THE VERSION COUNTS FROM WHAT THE TARGET HOLDS NOW, never from the tip
		// the merge was made on: a landing on top of an untagged merge commit
		// took the number that tip answers.
		out, err := r.landed(ctx, res.MergeCommit, now, res.TargetBranch)
		return out, false, err
	}
	head, err := r.git.ResolveRef(ctx, r.subject.dir, branch)
	if err != nil {
		return outcome{}, false, fmt.Errorf("merge: resolving %s: %w", branch, err)
	}
	if head != res.Head {
		return *r.contradiction(ctx, fmt.Sprintf("%s is at %s, not at the gated head %s the record commits", branch, short(head), short(res.Head))), false, nil
	}
	if now, err = r.landsOn(ctx); err != nil {
		return outcome{}, false, err
	}
	if now != res.Tip || (r.batch != nil && !r.batch.last) {
		r.o.log(ctx, r.ws).Info(op, "the target moved since the rebase began; the merge starts over on its new tip", dlog.Context{
			dlog.KeyWorkspaceID: string(r.ws), "target": res.TargetBranch, "rebased_on": res.Tip, "tip": now})
		r.upsert(round, committingTab(round.settled(r.o.nowMS(), "the target moved; the merge starts over on its new tip"), message))
		r.closeTab(ctx, round, "restarted")
		return outcome{}, true, nil
	}
	r.o.log(ctx, r.ws).Info(op, "the merge commit is made again: the target had not moved to it before the restart", dlog.Context{
		dlog.KeyWorkspaceID: string(r.ws), "target": res.TargetBranch, "tip": res.Tip, "gated": head})
	if err := r.checkpoint(ctx, TabCommitting, func(d *progressDoc) { d.MergeCommit = "" }); err != nil {
		return outcome{}, false, err
	}
	return r.commitIn(ctx, round, res.Tip, head, res.TargetBranch)
}

// targetCarries reports whether the target, at NOW, holds the merge commit RES
// recorded before its fast-forward: at its tip, or beneath what landed since.
// A recorded commit git no longer has fails the merge: nothing says then
// whether it landed.
func (r *run) targetCarries(ctx context.Context, now string, res *progressDoc) (bool, error) {
	if res.MergeCommit == "" {
		return false, nil
	}
	if now == res.MergeCommit {
		return true, nil
	}
	carried, err := r.git.IsAncestor(ctx, r.subject.targetDir, res.MergeCommit, now)
	if err != nil {
		return false, fmt.Errorf("merge: asking whether %s carries the recorded merge commit %s: %w", res.TargetBranch, short(res.MergeCommit), err)
	}
	return carried, nil
}

// stillWanted answers the reason a run must stop -- an abandon, the daemon's
// exit -- and nil while it may go on. Git and the shim stop on a cancelled
// context by themselves; this is the check at the steps that must not be
// taken at all once the run is no longer wanted.
func stillWanted(ctx context.Context) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return nil
}

// mergeTreesDir is where the queue's scratch trees lie, under the state root.
// No merge makes one any more: until 2026-12-24 the daemon made each merge
// commit in one, and a merge such a daemon left behind may still hold one,
// which the recovery and a requeue remove (sweepTrees).
const mergeTreesDir = "merge-trees"

// replayCommand is the command that works a rebase out in the object database,
// as the footer draws it (gitclient.ReplayCommits).
const replayCommand = "git merge-tree --write-tree --stdin"

// moveCommand is the command that moves the branch and its worktree to REPLAY,
// as the footer draws it (gitclient.MoveToReplay).
func moveCommand(replay gitclient.Replay) string {
	return "git rebase --onto " + short(replay.Replayed) + " " + short(replay.Head)
}

// pickLine is the rebase command replaying one commit, as the footer draws it.
func pickLine(c gitclient.Commit) string {
	return "pick " + commitLine(c.SHA, c.Subject)
}

// failureLine is an error's first line, git's own words when git failed. A
// branch that moved under its rebase is said so: git's words are then only how
// it stopped.
func failureLine(err error) string {
	if errors.Is(err, gitclient.ErrBranchMoved) {
		return strings.TrimPrefix(firstLine(err.Error()), "gitclient: ")
	}
	var failure *gitclient.Error
	if errors.As(err, &failure) {
		if line := firstLine(failure.Stderr); line != "no reason was given" {
			return line
		}
	}
	return firstLine(err.Error())
}

// firstLine keeps a composed line to one line, whatever the agent wrote.
func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if line == "" {
		return "no reason was given"
	}
	return line
}

// short renders a sha the way the narration names commits.
func short(sha string) string { return shorthash.Of(sha, 12) }

// stopping reports whether a step's error is the daemon's exit taking the run
// away, which is no fault of the step's and is recorded by the suspension
// alone.
func (r *run) stopping(err error) bool {
	return errors.Is(err, errMergeStopping) || r.exiting()
}

// cut reports whether a step's error is the run's own context ending under
// it: an abandon or the daemon's exit took the run away mid-command, so the
// error says nothing about the step, and the run's end records why.
func (r *run) cut(err error) bool {
	return cutUnder(r.ctx, err)
}

// cutUnder reports whether a step's error is ctx ending under it, so the
// error says nothing about the step: the run's own context (run.cut), or a
// narrower one a step ran under, such as a gate's.
func cutUnder(ctx context.Context, err error) bool {
	return ctxend.Is(err) && ctx.Err() != nil
}
