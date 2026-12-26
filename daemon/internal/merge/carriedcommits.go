package merge

import (
	"context"
	"fmt"
	"slices"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/gitclient"
	"zettel/daemon/internal/state/mergestate"
)

// A COMMIT AN EARLIER MERGE BRINGS IS NOT REPLAYED AGAIN (owner's go, 2026-12-25). A
// branch cut from another holds that branch's commits as they were made. Once the
// other merge is rebased, git no longer knows them for the same commits, and each one
// that had conflicted would conflict again (2026-12-25: 12 of one batch's 54 stops).
// So the queue keeps the heads each merge it rebased stood at before
// (mergestate.QueueBatching.Rebased), and a later branch leaves out what it shares with one,
// when what it lands on carries that merge as rebased.
//
// WHAT WAS LEFT OUT COMES BACK when the branch next lands on something that does not
// carry the merge that brought it (mergestate.BatchBase.LeftOut): no work is lost with a
// merge that leaves its batch.
//
// A REBASE KEEPS THE PLAN IT BEGAN WITH (mergestate.RebasePlan), recorded before its first
// command: the merge that brings the left-out commits may be rebased again while this
// one's conflicts are resolved, and a list worked out anew would then call those
// commits lost.

// ownCommits are what a branch's rebase replays, oldest first, and the plan recorded of
// it, nil when it replays plainly everything the branch holds.
type ownCommits struct {
	commits []gitclient.Commit
	plan    *mergestate.RebasePlan
	// skipped and restored count the commits left out now, and the ones an earlier
	// rebase left out that are replayed after all.
	skipped, restored int
}

// commitsToReplay lists what R's branch, standing at HEAD, replays onto TIP. A branch
// whose every commit an earlier merge brings is replayed whole, so that its rebase
// ends as any other that keeps nothing (keptCommits).
func (r *run) commitsToReplay(ctx context.Context, tip, head string) (ownCommits, error) {
	all, err := r.listCommits(ctx, r.ownBase(tip), head)
	if err != nil {
		return ownCommits{}, err
	}
	mode, err := r.batchingMode(ctx)
	if err != nil {
		return ownCommits{}, err
	}
	leftOut, brought, err := r.broughtCommits(ctx, mode, tip, head, all)
	if err != nil {
		return ownCommits{}, err
	}
	kept := slices.DeleteFunc(slices.Clone(all), func(c gitclient.Commit) bool { return brought[c.SHA] })
	still, restored, err := r.restoredCommits(ctx, mode, tip, head, all, brought)
	if err != nil {
		return ownCommits{}, err
	}
	own := ownCommits{commits: append(restored, kept...), skipped: len(all) - len(kept), restored: len(restored)}
	if len(own.commits) == 0 {
		own, leftOut = ownCommits{commits: all}, nil
	}
	if leftOut = append(still, leftOut...); len(leftOut)+own.skipped+own.restored > 0 {
		own.plan = &mergestate.RebasePlan{Head: head, Commits: shasOf(own.commits), LeftOut: leftOut}
	}
	return own, nil
}

// broughtCommits answers which of ALL, the commits of R's branch at HEAD, TIP carries
// as another merge rebased them, and the record of leaving them out.
func (r *run) broughtCommits(ctx context.Context, mode mergestate.QueueBatching, tip, head string, all []gitclient.Commit) ([]mergestate.LeftOut, map[string]bool, error) {
	var leftOut []mergestate.LeftOut
	brought := map[string]bool{}
	for _, b := range mode.Rebased {
		if b.Workspace == r.ws || len(all) == 0 {
			continue
		}
		for _, was := range b.Heads {
			stands, err := r.git.RefExists(ctx, r.subject.dir, was)
			if err != nil {
				return nil, nil, fmt.Errorf("merge: asking whether %s, where a rebased merge stood, is still there: %w", short(was), err)
			}
			if !stands {
				continue
			}
			theirs, err := r.shasSince(ctx, tip, was)
			if err != nil {
				return nil, nil, err
			}
			if !slices.ContainsFunc(all, func(c gitclient.Commit) bool { return theirs[c.SHA] }) {
				continue
			}
			carried, err := r.carriesRebased(ctx, b, tip)
			if err != nil {
				return nil, nil, err
			}
			if !carried {
				break
			}
			for sha := range theirs {
				brought[sha] = true
			}
			leftOut = append(leftOut, mergestate.LeftOut{Of: was, From: head})
		}
	}
	return leftOut, brought, nil
}

// restoredCommits answers which of what earlier rebases of R's branch left out TIP
// still carries, and the commits it does not, to be replayed: none that are among ALL,
// which the branch holds, or BROUGHT.
func (r *run) restoredCommits(ctx context.Context, mode mergestate.QueueBatching, tip, head string, all []gitclient.Commit, brought map[string]bool) ([]mergestate.LeftOut, []gitclient.Commit, error) {
	base := mode.Bases[r.ws]
	left := base.LeftOut
	if base.Plan != nil && base.Plan.Head != head {
		// A REBASE CUT AFTER IT MOVED THE BRANCH left what its plan says.
		moved, err := r.git.IsAncestor(ctx, r.subject.dir, base.Next, head)
		if err != nil {
			return nil, nil, fmt.Errorf("merge: asking whether %s was rebased onto %s: %w", r.subject.branch, short(base.Next), err)
		}
		if moved {
			left = base.Plan.LeftOut
		}
	}
	held := map[string]bool{}
	for _, c := range all {
		held[c.SHA] = true
	}
	var still []mergestate.LeftOut
	var restored []gitclient.Commit
	for _, l := range left {
		at := slices.IndexFunc(mode.Rebased, func(b mergestate.RebasedMerge) bool { return slices.Contains(b.Heads, l.Of) })
		if at >= 0 {
			carried, err := r.carriesRebased(ctx, mode.Rebased[at], tip)
			if err != nil {
				return nil, nil, err
			}
			if carried {
				still = append(still, l)
				continue
			}
		}
		theirs, err := r.shasSince(ctx, tip, l.Of)
		if err != nil {
			return nil, nil, err
		}
		was, err := r.listCommits(ctx, tip, l.From)
		if err != nil {
			return nil, nil, err
		}
		for _, c := range was {
			if theirs[c.SHA] && !held[c.SHA] && !brought[c.SHA] {
				held[c.SHA] = true
				restored = append(restored, c)
			}
		}
	}
	return still, restored, nil
}

// commitsReplayed lists what the rebase of R's branch from HEAD onto TIP, begun by an
// earlier run, replays: what its plan says, or everything the branch held.
func (r *run) commitsReplayed(ctx context.Context, tip, head string) (ownCommits, error) {
	all, err := r.listCommits(ctx, r.ownBase(tip), head)
	if err != nil {
		return ownCommits{}, err
	}
	mode, err := r.batchingMode(ctx)
	if err != nil {
		return ownCommits{}, err
	}
	base := mode.Bases[r.ws]
	if base.Plan == nil || base.Plan.Head != head || base.Next != tip {
		return ownCommits{commits: all}, nil
	}
	known := map[string]gitclient.Commit{}
	for _, c := range all {
		known[c.SHA] = c
	}
	for _, l := range base.LeftOut {
		was, err := r.listCommits(ctx, tip, l.From)
		if err != nil {
			return ownCommits{}, err
		}
		for _, c := range was {
			known[c.SHA] = c
		}
	}
	own := ownCommits{plan: base.Plan}
	for _, sha := range base.Plan.Commits {
		c, ok := known[sha]
		if !ok {
			return ownCommits{}, fmt.Errorf("merge: the rebase of %s onto %s replays %s, which neither the branch nor what was left out of it holds", r.subject.branch, short(tip), short(sha))
		}
		own.commits = append(own.commits, c)
	}
	return own, nil
}

// batchingMode reads what the queue keeps of its batches and the merges it rebased.
func (r *run) batchingMode(ctx context.Context) (mergestate.QueueBatching, error) {
	mode, err := r.o.deps.DB.QueueBatchingOf(ctx, r.repo)
	if err != nil {
		return mergestate.QueueBatching{}, fmt.Errorf("merge: reading what the queue keeps of the rebases %s follows: %w", r.subject.branch, err)
	}
	return mode, nil
}

// listCommits lists the commits HEAD holds and BASE does not, oldest first.
func (r *run) listCommits(ctx context.Context, base, head string) ([]gitclient.Commit, error) {
	commits, err := r.git.CommitsBetween(ctx, r.subject.dir, base, head)
	if err != nil {
		return nil, fmt.Errorf("merge: listing what %s holds beyond %s for the rebase of %s: %w", short(head), short(base), r.subject.branch, err)
	}
	return commits, nil
}

// shasSince are the ids of the commits HEAD holds and BASE does not.
func (r *run) shasSince(ctx context.Context, base, head string) (map[string]bool, error) {
	commits, err := r.listCommits(ctx, base, head)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(commits))
	for _, c := range commits {
		out[c.SHA] = true
	}
	return out, nil
}

// carriesRebased reports whether TIP carries B's merge as the queue rebased it. One
// whose rebased commits are gone from the repository is carried by nothing.
func (r *run) carriesRebased(ctx context.Context, b mergestate.RebasedMerge, tip string) (bool, error) {
	stands, err := r.git.RefExists(ctx, r.subject.dir, b.Now)
	if err != nil {
		return false, fmt.Errorf("merge: asking whether the rebased merge at %s is still there: %w", short(b.Now), err)
	}
	if !stands {
		return false, nil
	}
	carried, err := r.git.IsAncestor(ctx, r.subject.dir, b.Now, tip)
	if err != nil {
		return false, fmt.Errorf("merge: asking whether %s carries the rebased merge at %s: %w", short(tip), short(b.Now), err)
	}
	return carried, nil
}

// keepRebased records that P's rebase finished: where R's branch stood before it and
// stands now, and what the branch is without. Only a merge whose base the queue keeps
// is recorded (keepBase).
func (r *run) keepRebased(ctx context.Context, p *replay) error {
	mode, err := r.batchingMode(ctx)
	if err != nil {
		return err
	}
	if _, kept := mode.Bases[r.ws]; !kept {
		return nil
	}
	now, err := r.git.ResolveRef(ctx, r.subject.dir, r.subject.branch)
	if err != nil {
		return fmt.Errorf("merge: resolving %s once it was rebased: %w", r.subject.branch, err)
	}
	_, err = r.o.updateBatching(ctx, r.repo, func(m *mergestate.QueueBatching) error {
		if base, kept := m.Bases[r.ws]; kept {
			m.Bases[r.ws] = base.Settled()
		}
		m.NoteRebased(r.ws, p.head, now)
		return nil
	})
	return err
}

// leftOutLine says, in the rebase's record and its tab, what OWN leaves out of the
// replay onto TIP and what it restores, "" when neither.
func (r *run) leftOutLine(ctx context.Context, own ownCommits, tip string) string {
	if own.skipped+own.restored == 0 {
		return ""
	}
	r.o.log(ctx, r.ws).Info("daemon.merge.rebase", "the rebase leaves out the commits an earlier merge brings already, and replays the ones left out before that nothing brings now", dlog.Context{
		dlog.KeyWorkspaceID: string(r.ws), "branch": r.subject.branch, "onto": tip, "commits": len(own.commits), "left_out": own.skipped, "restored": own.restored})
	line := ""
	if own.skipped > 0 {
		line = fmt.Sprintf("%d commit(s) left out: an earlier merge brings them already. ", own.skipped)
	}
	if own.restored > 0 {
		line += fmt.Sprintf("%d commit(s) left out before are replayed: no merge ahead brings them now.", own.restored)
	}
	return line
}
