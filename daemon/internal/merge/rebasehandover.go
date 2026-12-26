package merge

import (
	"context"
	"fmt"
	"strings"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/gitclient"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/sessionstate"
)

// This file is a rebase's CONFLICT RESOLUTION.
//
// THE FIRST CONFLICT HANDS OVER THE WHOLE REBASE (owner ruling, 2026-12-25:
// one batch prompted its lead for every conflicted commit of every branch,
// each a round trip through the queue). One turn resolves the commit the
// rebase stopped on, continues it, and does the same at every later stop,
// until git says it is done. The queue only reads how far it is meanwhile.
//
// GIT SAYS WHETHER IT IS DONE, never the turn: the rebase finished on the tip
// it was started onto, the worktree has nothing uncommitted, and no commit is
// missing that its session did not declare dropped (rebaseShortfall). Until
// then the session is prompted again with exactly what is left, up to
// MaxConflictAttempts in all.

const opConflicts = "daemon.merge.conflicts"

// MaxConflictAttempts is how many turns a session gets to finish ONE rebase it
// was handed before the merge fails in conflicts. A turn a restart or a hard
// stop cut is prompted again and never counts. The bound is owner-ruled
// (2026-12-25): AGENTS.md, "The merge queue's test gate and remediation
// contract".
const MaxConflictAttempts = 3

// shortfall is what a rebase handed to a session still lacks.
type shortfall struct {
	// what says it, in whole sentences: the session's next brief opens on it,
	// and the record and the bubble carry it.
	what string
	// files are the paths conflicted, nil when none is.
	files []string
	// standing is whether the rebase still stands in the worktree.
	standing bool
}

// conflict hands the rebase standing in the worktree, stopped on a commit whose
// replay conflicted in FILES, to the repairing session, and answers once that
// session finished it. It answers the failed outcome when it never did.
func (r *run) conflict(ctx context.Context, p *replay, files []string, targetBranch string) (*outcome, error) {
	dir := r.subject.dir
	// THE LEDGER'S REBASING ROUND ENDS AT THE CONFLICT, and the rebase ends in
	// a new one once the session finished it. The bubble's rebasing tab stays
	// live across the resolution.
	r.closeTab(ctx, p.round, sessionstate.TabOutcomeFailed)
	if err := r.handOver(ctx, p); err != nil {
		return nil, err
	}
	i := p.commitAt()
	r.rebasing.Commits[i].Lines = append(r.rebasing.Commits[i].Lines, fmt.Sprintf("conflicted in %d file(s)", len(files)))
	r.o.log(ctx, r.ws).Info(opConflicts, "a replayed commit conflicted; the repairing session finishes the whole rebase", dlog.Context{
		dlog.KeyWorkspaceID: string(r.ws), "commit": p.commits[i].SHA, "files": strings.Join(files, ", "), "worktree": dir,
		"replayed": p.done, "total": len(p.commits)})
	return r.resolve(ctx, p, shortfall{what: p.stoppedOn(files), files: files, standing: true}, targetBranch)
}

// handOver makes the rebase standing in the worktree one a session can run to
// its end, and stands P on the commit it stopped on.
func (r *run) handOver(ctx context.Context, p *replay) error {
	dir := r.subject.dir
	if err := r.git.HandOverRebase(ctx, dir); err != nil {
		return fmt.Errorf("merge: handing the rebase in %s to its repairing session: %w", dir, err)
	}
	pending, standing, err := r.git.RebasePending(ctx, dir)
	if err != nil {
		return fmt.Errorf("merge: reading what the rebase in %s has left: %w", dir, err)
	}
	if !standing {
		return fmt.Errorf("merge: a commit conflicted in %s, but no rebase stands there", dir)
	}
	r.advance(p, p.standsAt(pending))
	if !r.handedOver {
		// WHAT THE QUEUE ITSELF REPLAYED IS NOT THE SESSION'S TO ANSWER FOR:
		// git drops a commit the target already carries.
		r.handedOver, r.handedFrom = true, p.commitAt()
	}
	return nil
}

// checkContinued checks a rebase a session was handed that THIS run finished or
// found finished (continueResolved, a restart), as one the session finished
// under it is checked, and hands back what it lacks. Every other rebase lost
// nothing: git replayed each commit of it under the queue's own eyes.
func (r *run) checkContinued(ctx context.Context, p *replay, targetBranch string) (*outcome, error) {
	if !r.handedOver {
		return nil, nil
	}
	left, err := r.rebaseShortfall(ctx, p, targetBranch)
	if err != nil {
		return nil, err
	}
	if left == nil {
		r.conflictAttempts, r.handedOver, r.handedFrom = 0, false, 0
		return nil, nil
	}
	r.closeTab(ctx, p.round, sessionstate.TabOutcomeFailed)
	return r.resolve(ctx, p, *left, targetBranch)
}

// resolve prompts the repairing session with what LEFT says the rebase lacks,
// and again while it lacks anything, until it is finished or the attempts are
// spent.
func (r *run) resolve(ctx context.Context, p *replay, left shortfall, targetBranch string) (*outcome, error) {
	for {
		r.conflictAttempts++
		round, close, err := r.promptRebase(ctx, p, left, targetBranch)
		if err != nil {
			return nil, err
		}
		next, ended, err := r.resolutionEnded(ctx, p, round, close, targetBranch, false)
		if err != nil || ended != nil || next == nil {
			return ended, err
		}
		left = *next
	}
}

// promptRebase hands the rebase to the repairing session in a new conflicts
// round, following it as it moves, and answers how the turn closed.
func (r *run) promptRebase(ctx context.Context, p *replay, left shortfall, targetBranch string) (tabRound, promptstate.TurnClose, error) {
	p.resolving = p.commitAt()
	p.conflicts++
	round := r.openTab(ctx, TabConflicts)
	r.rebasing.Commits[p.resolving].Conflict = &conflictView{Span: span{StartedMS: round.started.UnixMilli()}, Files: append([]string(nil), left.files...)}
	r.drawConflict(ctx, round, p.resolving, len(left.files))
	text, err := r.conflictBrief(p, left, targetBranch)
	if err != nil {
		return round, promptstate.CloseFailed, err
	}
	turn := ids.NewTurnID()
	// THE REBASE THE TURN RESOLVES IS THE MERGE'S OWN STATE before the turn
	// exists (wsm.RecordResolvedRebase): whatever cuts this run, the next
	// one continues the rebase rather than aborting it as a cut run's
	// leftover (settleStandingRebase).
	if err := r.o.deps.DB.RecordResolvedRebase(ctx, r.repo, r.ws, mergestate.ResolvedRebase{Tip: p.tip, BranchHead: p.head, Turn: turn}); err != nil {
		return round, promptstate.CloseFailed, fmt.Errorf("merge: recording the rebase of %s onto %s that turn %s resolves: %w", r.subject.branch, short(p.tip), turn, err)
	}
	// THE HEAD RESOLVES IN PLACE, whoever waits behind it (stepsAside): the
	// next merge starts no rebase while this one's stands.
	done := p.done
	close, err := r.followingRebase(ctx, p, func() (promptstate.TurnClose, error) {
		return r.handOff(ctx, AsideForConflicts, turn, text, func(d *progressDoc) {
			d.Replayed, d.ConflictFiles, d.ConflictLeft, d.Turn = done, left.files, left.what, string(turn)
		})
	})
	return round, close, err
}

// resolutionEnded reads what a resolution's turn, closed CLOSE in ROUND, left
// of the rebase. It answers what the session is prompted with next, or the
// failed outcome once its attempts are spent, or neither for a finished rebase.
func (r *run) resolutionEnded(ctx context.Context, p *replay, round tabRound, close promptstate.TurnClose, targetBranch string, resumed bool) (*shortfall, *outcome, error) {
	if err := stillWanted(ctx); err != nil {
		return nil, nil, err
	}
	r.settleAgentic()
	left, err := r.rebaseShortfall(ctx, p, targetBranch)
	if err != nil {
		return nil, nil, err
	}
	fields := dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "worktree": r.subject.dir, "close": close.String(),
		"attempt": r.conflictAttempts, "of": MaxConflictAttempts, "replayed": p.done, "total": len(p.commits)}
	// A RESOLUTION A RESTART CUT SHORT IS PROMPTED AGAIN AND NEVER COUNTS
	// (owner ruling, 2026-10-12): it did not fail, it was interrupted. So is
	// one a hard stop of the queue interrupted.
	if cut := r.cutShort(close, resumed); cut != "" {
		if left == nil {
			return nil, nil, r.resolved(ctx, p, round, fields)
		}
		r.conflictAttempts--
		r.settleConflictAttempt(p, cut+" cut this resolution short; it is prompted again")
		r.closeTab(ctx, round, sessionstate.TabOutcomeRestarted)
		r.o.log(ctx, r.ws).Info(opConflicts, "{cut} cut the conflict resolution short; it is prompted again and spends no attempt", dlog.Context{
			"cut": cut, dlog.KeyWorkspaceID: string(r.ws), "worktree": r.subject.dir, "close": close.String(), "left": left.what,
			"attempt": r.conflictAttempts, "of": MaxConflictAttempts, "replayed": p.done, "total": len(p.commits)})
		return left, nil, nil
	}
	if left == nil && close.Failed() {
		left = &shortfall{what: fmt.Sprintf("Git shows the rebase finished, but your turn ended %s before it said so. Check that every resolution is right, amend the branch if one is not, and end your turn.", close)}
	}
	if left == nil {
		return nil, nil, r.resolved(ctx, p, round, fields)
	}
	fields["left"] = left.what
	if r.conflictAttempts < MaxConflictAttempts {
		r.settleConflictAttempt(p, fmt.Sprintf("attempt %d of %d did not finish the rebase; trying again. %s", r.conflictAttempts, MaxConflictAttempts, left.what))
		r.closeTab(ctx, round, sessionstate.TabOutcomeFailed)
		r.o.log(ctx, r.ws).Info(opConflicts, "the turn ended with the rebase unfinished; its session is told what is left", fields)
		return left, nil, nil
	}
	out, err := r.resolutionGaveUp(ctx, p, round, *left, fields)
	return nil, out, err
}

// resolved ends a resolution that finished the rebase: a new rebasing round
// stands for the finished rebase to be recorded in.
func (r *run) resolved(ctx context.Context, p *replay, round tabRound, fields dlog.Context) error {
	r.replayedTogether(p)
	r.settleConflict(p.resolving, r.o.nowMS(), "")
	c := &r.rebasing.Commits[p.resolving]
	c.Lines = append(c.Lines, "the rebase's conflicts are resolved")
	r.publishReplay()
	r.closeTab(ctx, round, sessionstate.TabOutcomeSucceeded)
	r.o.log(ctx, r.ws).Info(opConflicts, "the repairing session finished the rebase", fields)
	r.conflictAttempts, r.handedOver, r.handedFrom = 0, false, 0
	p.round = r.openTab(ctx, TabRebasing)
	r.setStep(ctx, mergefacts.StepRebasing, func(f *mergefacts.MergeFacts) { f.Replayed, f.Total = p.done, len(p.commits) })
	return r.checkpoint(ctx, TabRebasing, func(d *progressDoc) {
		d.Replayed, d.ConflictFiles, d.ConflictLeft, d.Turn = p.done, nil, "", ""
	})
}

// resolutionGaveUp fails the merge in its conflicts, LEFT being what the last
// attempt left of the rebase. A rebase still standing is left as it is; one
// that ended wrong is undone, the branch back where it stood before it, so
// nothing the session dropped is lost.
func (r *run) resolutionGaveUp(ctx context.Context, p *replay, round tabRound, left shortfall, fields dlog.Context) (*outcome, error) {
	after := fmt.Sprintf("the rebase is left in progress in %s", r.subject.dir)
	if !left.standing {
		var err error
		if after, err = r.undoRebase(ctx, p); err != nil {
			return nil, err
		}
	}
	summary := fmt.Sprintf("conflict resolution gave up after %d attempts; %s. %s", MaxConflictAttempts, after, left.what)
	i, now := p.commitAt(), r.o.nowMS()
	r.settleConflict(p.resolving, now, summary)
	for _, at := range []int{p.resolving, i} {
		if c := &r.rebasing.Commits[at]; !c.Span.settled() {
			c.Span.settle(now, summary)
		}
	}
	r.rebasing.Span.settle(now, summary)
	r.publishReplay()
	r.closeTab(ctx, round, sessionstate.TabOutcomeFailed)
	r.o.log(ctx, r.ws).Info(opConflicts, "the conflict resolution never finished the rebase; the merge fails", withField(fields, "after", after))
	out := failedIn(mergefacts.FailedConflicts, summary)
	return &out, nil
}

// undoRebase puts the branch back at P's head, where it stood before a rebase
// that ended wrong, and says where that leaves it. A worktree with another
// branch checked out is not touched: the reset would move that one.
func (r *run) undoRebase(ctx context.Context, p *replay) (string, error) {
	dir, branch := r.subject.dir, r.subject.branch
	checkedOut, err := r.git.CurrentBranch(ctx, dir)
	if err != nil {
		return "", fmt.Errorf("merge: reading the branch checked out in %s to undo its rebase: %w", dir, err)
	}
	if checkedOut != branch {
		return fmt.Sprintf("%s is left as it stands, with %q checked out in %s", branch, checkedOut, dir), nil
	}
	if err := r.git.RestoreBranchHead(ctx, dir, p.head); err != nil {
		return "", fmt.Errorf("merge: putting %s back at %s after its rebase was never finished: %w", branch, short(p.head), err)
	}
	return fmt.Sprintf("%s is put back at %s, where it stood before the rebase", branch, short(p.head)), nil
}

// rebaseShortfall reads from git what the rebase P, handed to a session, still
// lacks, and nil when it lacks nothing. It moves P to where the rebase stands.
func (r *run) rebaseShortfall(ctx context.Context, p *replay, targetBranch string) (*shortfall, error) {
	dir, branch := r.subject.dir, r.subject.branch
	pending, standing, err := r.git.RebasePending(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("merge: reading what the rebase in %s has left: %w", dir, err)
	}
	if standing {
		r.advance(p, p.standsAt(pending))
		files, err := r.git.ConflictedFiles(ctx, dir)
		if err != nil {
			return nil, fmt.Errorf("merge: reading what still conflicts in %s: %w", dir, err)
		}
		if len(files) > 0 {
			return &shortfall{what: p.stoppedOn(files), files: files, standing: true}, nil
		}
		return &shortfall{standing: true, what: fmt.Sprintf("The rebase still stands on %s, with nothing conflicted: it was not continued.", p.commitOf(p.commitAt()))}, nil
	}
	checkedOut, err := r.git.CurrentBranch(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("merge: reading the branch checked out in %s: %w", dir, err)
	}
	if checkedOut != branch {
		return &shortfall{what: fmt.Sprintf("No rebase stands in %s, and it has %q checked out, not %s. Check %s out again; when it is not rebased, %s.", dir, checkedOut, branch, branch, r.restart(p))}, nil
	}
	onTip, err := r.git.IsAncestor(ctx, dir, p.tip, branch)
	if err != nil {
		return nil, fmt.Errorf("merge: asking whether %s is on %s's tip: %w", branch, targetBranch, err)
	}
	if !onTip {
		return &shortfall{what: fmt.Sprintf("The rebase was abandoned: none stands, and %s is not on %s, %s's tip. To begin it again, %s.", branch, short(p.tip), r.briefTarget(targetBranch), r.restart(p))}, nil
	}
	clean, err := r.git.IsClean(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("merge: reading whether %s is clean: %w", dir, err)
	}
	if !clean {
		return &shortfall{what: fmt.Sprintf("The rebase finished, but %s has uncommitted changes. Commit the ones the branch needs and remove the rest.", dir)}, nil
	}
	lost, err := r.lostCommits(ctx, p)
	if err != nil || len(lost) == 0 {
		return nil, err
	}
	lines := make([]string, len(lost))
	for i, at := range lost {
		lines[i] = "- " + p.commitOf(at)
	}
	return &shortfall{what: fmt.Sprintf("The rebase finished, but %d commit(s) of %s are gone from it, and nothing says why:\n\n%s\n\nPut back each one that should be there (`git cherry-pick <commit>`), and declare each one that should not.",
		len(lost), branch, strings.Join(lines, "\n"))}, nil
}

// lostCommits answers which commits of P the finished rebase lacks and nobody
// declared dropped, as indexes of P's commits. A rebase keeps a commit's
// author, the instant it was authored and its subject, which is how one is
// found again. A branch declared already on the target whole is keptCommits'
// to judge.
func (r *run) lostCommits(ctx context.Context, p *replay) ([]int, error) {
	branch := r.subject.branch
	entry, err := r.o.entryOf(ctx, r.repo, r.ws)
	if err != nil {
		return nil, fmt.Errorf("merge: reading which commits of %s its conflict resolution declared dropped: %w", branch, err)
	}
	var declared mergestate.DroppedCommits
	if entry.Resolved != nil {
		if entry.Resolved.AlreadyLanded != "" {
			return nil, nil
		}
		declared = entry.Resolved.Dropped
	}
	now, err := r.git.CommitsBetween(ctx, r.subject.dir, p.tip, branch)
	if err != nil {
		return nil, fmt.Errorf("merge: listing what the rebase left %s beyond %s: %w", branch, short(p.tip), err)
	}
	type authored struct {
		author, subject string
		at              time.Time
	}
	key := func(c gitclient.Commit) authored { return authored{c.Author, c.Subject, c.At.UTC()} }
	have := make(map[authored]int, len(now))
	for _, c := range now {
		have[key(c)]++
	}
	var lost []int
	for i, c := range p.commits {
		if have[key(c)] > 0 {
			have[key(c)]--
			continue
		}
		if i < r.handedFrom {
			continue
		}
		if why, dropped := declared.Why(c.SHA); dropped {
			r.o.log(ctx, r.ws).Info(opConflicts, "the rebase dropped a commit its session declared", dlog.Context{
				dlog.KeyWorkspaceID: string(r.ws), "commit": c.SHA, "reason": why})
			continue
		}
		lost = append(lost, i)
	}
	return lost, nil
}

// restart says how a session begins P's rebase again from the branch's head
// before it.
func (r *run) restart(p *replay) string {
	return fmt.Sprintf("make sure the branch stands at `%s` (`git reset --keep %s`), then run `%s`", short(p.head), short(p.head), gitclient.RestartCommand(p.tip, shasOf(p.commits)))
}

// standsAt is the index of the commit a rebase of P with PENDING commits yet
// to reach stands on.
func (p *replay) standsAt(pending int) int {
	return max(0, len(p.commits)-1-pending)
}

// commitOf names commit I of P, with its place.
func (p *replay) commitOf(i int) string {
	c := p.commits[i]
	return fmt.Sprintf("%s (commit %d of %d)", commitLine(c.SHA, c.Subject), i+1, len(p.commits))
}

// stoppedOn says which commit P stands on, conflicted in FILES.
func (p *replay) stoppedOn(files []string) string {
	return fmt.Sprintf("The rebase is stopped on %s, which CONFLICTED in: %s.", p.commitOf(p.commitAt()), strings.Join(files, ", "))
}

// conflictBrief composes the brief of the resolution of what LEFT says the
// rebase lacks.
func (r *run) conflictBrief(p *replay, left shortfall, targetBranch string) (string, error) {
	state := left.what
	if r.conflictAttempts > 1 {
		state = fmt.Sprintf("THE REBASE YOU WERE HANDED IS NOT FINISHED. This is attempt %d of %d; the merge fails after the last. What is left:\n\n%s", r.conflictAttempts, MaxConflictAttempts, left.what)
	}
	coming := "No commit comes after it."
	if left.standing && p.commitAt() < len(p.commits)-1 {
		lines := []string{"Still to come after it, any of which may conflict too:", ""}
		for i := p.commitAt() + 1; i < len(p.commits); i++ {
			lines = append(lines, "- "+p.commitOf(i))
		}
		coming = strings.Join(lines, "\n")
	} else if !left.standing {
		coming = fmt.Sprintf("The branch held %d commit(s) before the rebase, at `%s`.", len(p.commits), short(p.head))
	}
	text, err := r.o.deps.Briefs(BriefConflictResolve, map[string]string{
		"source_branch":    r.subject.branch,
		"worktree_dir":     r.subject.dir,
		"target_branch":    r.briefTarget(targetBranch),
		"state":            state,
		"commits_to_come":  coming,
		"continue_command": gitclient.ContinueCommand,
		"after_give_up":    r.afterGiveUp(),
	})
	if err != nil {
		return "", fmt.Errorf("merge: composing the conflict brief: %w", err)
	}
	return text, nil
}

// resumeConflict goes on with a conflict resolution a restart interrupted: the
// repairing session still runs, or ran, the turn, so the merge reattaches to
// it and reads what it left. The rebase may have finished meanwhile.
func (r *run) resumeConflict(ctx context.Context, p *replay, tip, targetBranch string, res *progressDoc) (*outcome, error) {
	if len(p.commits) == 0 {
		return r.contradiction(ctx, "the record of the conflict resolution names no commit the rebase replays"), nil
	}
	if !r.handedOver {
		// AN EARLIER BUILD'S RECORD: its session answers for what is left.
		r.handedOver, r.handedFrom = true, p.commitAt()
	}
	p.resolving = p.commitAt()
	round := r.activeRound()
	r.resumeReplay(p)
	if r.rebasing.Commits[p.resolving].Conflict == nil {
		r.rebasing.Commits[p.resolving].Conflict = &conflictView{Span: span{StartedMS: round.started.UnixMilli()}, Files: append([]string(nil), res.ConflictFiles...)}
	}
	r.publishReplay()
	r.drawConflict(ctx, round, p.resolving, len(res.ConflictFiles))
	left := shortfall{what: res.ConflictLeft, files: res.ConflictFiles, standing: len(res.ConflictFiles) > 0}
	if left.what == "" {
		// AN EARLIER BUILD'S RECORD, whose attempts counted per commit.
		left.what, r.conflictAttempts = p.stoppedOn(res.ConflictFiles), 1
	}
	text, err := r.conflictBrief(p, left, targetBranch)
	if err != nil {
		return nil, err
	}
	close, err := r.followingRebase(ctx, p, func() (promptstate.TurnClose, error) { return r.reattachRepair(ctx, res, text, AsideForConflicts) })
	if err != nil {
		return nil, err
	}
	next, ended, err := r.resolutionEnded(ctx, p, round, close, targetBranch, true)
	if err != nil || ended != nil {
		return ended, err
	}
	if next != nil {
		if next.standing {
			// AN EARLIER BUILD HANDED OVER ONE COMMIT, with a break after it.
			if err := r.handOver(ctx, p); err != nil {
				return nil, err
			}
		}
		if ended, err := r.resolve(ctx, p, *next, targetBranch); err != nil || ended != nil {
			return ended, err
		}
	}
	return r.replayLoop(ctx, p, gitclient.RebaseStep{Done: true}, nil, tip, targetBranch)
}

// advance stands P on commit AT, drawing every commit it passed as replayed.
// A rebase is never drawn going back.
func (r *run) advance(p *replay, at int) {
	if at <= p.done {
		return
	}
	now := r.o.nowMS()
	r.mu.Lock()
	for i := p.done; i < at; i++ {
		r.rebasing.commitReplayed(i, i+1, now)
	}
	r.rebasing.reachCommit(at, now)
	from := p.done
	p.done = at
	r.mu.Unlock()
	r.updateFacts(func(f *mergefacts.MergeFacts) { f.Replayed = at })
	r.publishRebasing(false)
	for i := from; i <= at; i++ {
		r.publishCommit(i, false)
	}
}

// followingRebase draws the rebase P as the session working in it moves it,
// while WAIT waits for that session's turn. Nothing reads P or draws the
// rebase but the follow until it is over, and it is over once this returns.
//
// THE FOLLOW IS A DRAWING, never what the merge goes by: one that fails is
// recorded at ERROR and leaves the count where it was until the turn ends.
func (r *run) followingRebase(ctx context.Context, p *replay, wait func() (promptstate.TurnClose, error)) (promptstate.TurnClose, error) {
	// THE CLIENT ITSELF, not the run's gate, which tells one command in flight
	// from none: a follow starts no git.
	git, dir := r.o.deps.Git, r.subject.dir
	fields := dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "worktree": dir}
	following, cancel := context.WithCancel(ctx)
	changes, stop, err := git.FollowRebase(following, dir)
	if err != nil {
		cancel()
		r.o.log(ctx, r.ws).Error(opConflicts, "could not follow the rebase its session works in; its progress is not drawn", withField(fields, "error", err.Error()))
		return wait()
	}
	over := make(chan struct{})
	// inflight: joined: the function that starts it waits for it.
	go func() {
		defer close(over)
		for {
			select {
			case <-following.Done():
				return
			case err := <-changes:
				pending, standing := 0, false
				if err == nil {
					pending, standing, err = git.RebasePending(following, dir)
				}
				if following.Err() != nil {
					return
				}
				if err != nil {
					r.o.log(ctx, r.ws).Error(opConflicts, "could not read how far its session took the rebase; its progress is drawn no further until the turn ends", withField(fields, "error", err.Error()))
					return
				}
				if standing {
					r.agenticMu.Lock()
					r.advance(p, p.standsAt(pending))
					r.agenticMu.Unlock()
				}
			}
		}
	}()
	defer func() {
		cancel()
		<-over
		stop()
	}()
	return wait()
}
