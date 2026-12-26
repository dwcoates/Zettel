package readyworktrees

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/worktreedir"
	"zettel/logging/logsite"
)

// usedFile, in a repository's ready directory, is dated each time a workspace's
// worktree is made or taken there. The registry knows when a workspace was
// created and not when one was reopened, and a repository that is only reopened
// in is as much in use.
const usedFile = "used"

// Wake asks the filler to look at every repository now. It never blocks: a wake
// standing already covers this one.
func (p *Pool) Wake() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// Run keeps the ready worktrees once this daemon is its state root's last
// (Deps.Begin): at once, again on every Wake, and again when a repository it
// keeps trees for has gone unused for RecentFor, until CTX ends, answering why it
// ended.
func (p *Pool) Run(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.deps.Begin():
	}
	for {
		if err := p.awaitNext(ctx, p.keepAll(ctx)); err != nil {
			return err
		}
	}
}

// awaitNext waits for the next Wake, or for NEXT, when the repositories are to be
// looked at again whether or not anything wakes the filler (keepAll); zero is
// never. It answers why CTX ended. A machine's time asleep does not count
// towards NEXT on macOS, so trees kept over a night go that much later, or at the
// next wake.
func (p *Pool) awaitNext(ctx context.Context, next time.Time) error {
	var due <-chan time.Time
	if !next.IsZero() {
		timer := p.deps.Clock.NewTimer(next.Sub(p.deps.Clock.Now()))
		defer timer.Stop()
		due = timer.C
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.wake:
	case <-due:
	}
	return nil
}

// keepAll looks at every repository the registry holds, one after another, and
// answers when to look again: when the first of those in use will have gone
// unused for RecentFor, or lookAgainAfter from now when a look failed, whichever
// is sooner. It is zero when none is in use and none failed.
func (p *Pool) keepAll(ctx context.Context) (next time.Time) {
	repos, err := p.deps.DB.ListRepositories(ctx)
	if err != nil {
		p.unreadable(ctx, logsite.Msg("could not read the repositories; no ready worktree is made until the next look"), nil, err)
		return p.lookAgain()
	}
	workspaces, err := p.deps.DB.ListWorkspaces(ctx)
	if err != nil {
		p.unreadable(ctx, logsite.Msg("could not read the workspaces; no ready worktree is made until the next look"), nil, err)
		return p.lookAgain()
	}
	newest := map[ids.RepoID]time.Time{}
	for _, ws := range workspaces {
		if ws.CreatedAt.After(newest[ws.Repo]) {
			newest[ws.Repo] = ws.CreatedAt
		}
	}
	for _, repo := range repos {
		if ctx.Err() != nil {
			return next
		}
		due := p.keep(ctx, repo, newest[repo.ID])
		if !due.IsZero() && (next.IsZero() || due.Before(next)) {
			next = due
		}
	}
	return next
}

// lookAgain is when to look at the repositories again after a look that failed:
// what a failure left standing has nothing else to remove it.
func (p *Pool) lookAgain() time.Time { return p.deps.Clock.Now().Add(lookAgainAfter) }

// keep brings one repository to what it should have: the leavings of dead work
// removed, the ready worktrees at the primary branch's tip, and Count of them
// while the repository is in use, none once it is not. CREATED is when its
// newest workspace was made. It answers when to look again: when a repository in use
// will have gone unused for RecentFor, lookAgain when what it holds could not be
// read or removed, and zero for one that keeps none.
func (p *Pool) keep(ctx context.Context, repo workspacestate.Repository, created time.Time) (next time.Time) {
	fields := dlog.Context{"repo": string(repo.ID), "repo_dir": repo.Dir}
	if gone, err := isGone(worktreedir.Main(repo.Dir)); err != nil {
		p.unreadable(ctx, logsite.Msg("could not tell whether a repository stands"), fields, err)
		return p.lookAgain()
	} else if gone {
		// Git went with it. Its trees go when it is let go (Vacate).
		return time.Time{}
	}
	home, why, err := homeOf(repo.Dir)
	if err != nil {
		p.unreadable(ctx, logsite.Msg("could not tell where a repository keeps its ready worktrees"), fields, err)
		return p.lookAgain()
	}
	if why != "" {
		return time.Time{}
	}
	ctx, end, ok := p.beginFilling(ctx, repoKey(repo.Dir))
	if !ok {
		// A workspace's worktree is being made here; its end wakes the filler.
		return time.Time{}
	}
	defer end()
	// REPO WAS READ WHEN THE PASS BEGAN, and another repository's filling may
	// have taken minutes since.
	if held, err := p.registered(ctx, repo.ID); err != nil {
		p.unreadable(ctx, logsite.Msg("could not tell whether a repository is still registered; no ready worktree is made in it"), fields, err)
		return p.lookAgain()
	} else if !held {
		return time.Time{}
	}
	defer p.keepNoneOfTheForgotten(ctx, repo, home, fields)
	// giveUp removes the ready worktrees of a repository that keeps none, and
	// answers NEXT, or lookAgain when one still stands.
	giveUp := func(why string, next time.Time) time.Time {
		if err := p.drain(ctx, repo.Dir, home, why); err != nil {
			p.unreadable(ctx, logsite.Msg("could not remove a ready worktree the repository no longer keeps"), fields, err)
			return p.lookAgain()
		}
		return next
	}
	if err := p.clearDead(ctx, repo.Dir, home); err != nil {
		p.unreadable(ctx, logsite.Msg("could not remove what an unfinished ready worktree left"), fields, err)
		return p.lookAgain()
	}
	last, err := p.lastUse(home, created)
	if err != nil {
		p.unreadable(ctx, logsite.Msg("could not tell when a repository was last used"), fields, err)
		return p.lookAgain()
	}
	unused := last.Add(RecentFor)
	if p.deps.Count == 0 || !p.deps.Clock.Now().Before(unused) {
		return giveUp("the repository keeps no ready worktrees now", time.Time{})
	}
	if repo.DefaultBranch == "" {
		return giveUp("the repository's primary branch is not known", unused)
	}
	facts, err := p.deps.Git.CheckoutFacts(ctx, repo.Dir, "refs/heads/"+repo.DefaultBranch)
	if err != nil {
		p.unreadable(ctx, logsite.Msg("could not read what a repository's checkout depends on; no ready worktree is made in it"), fields, err)
		return unused
	}
	if why := ineligible(facts); why != "" {
		fields["why"] = string(why)
		p.deps.Log.Global().Info(opFill, "the repository cannot keep ready worktrees", fields)
		return giveUp("the repository cannot keep ready worktrees", unused)
	}
	standing, err := idsIn(home, stateReady)
	if err != nil {
		p.unreadable(ctx, logsite.Msg("could not list a repository's ready worktrees"), fields, err)
		return unused
	}
	kept := 0
	for _, id := range standing {
		if ctx.Err() != nil {
			return unused
		}
		ok, err := p.refresh(ctx, repo.Dir, home, id, facts.Commit, facts.Settings, kept < p.deps.Count)
		if err != nil {
			p.unreadable(ctx, logsite.Msg("could not bring a ready worktree to the primary branch's tip"), fields, err)
			return unused
		}
		if ok {
			kept++
		}
	}
	for ; kept < p.deps.Count; kept++ {
		if err := p.fill(ctx, repo.Dir, home, facts.Commit, facts.Settings); err != nil {
			p.unreadable(ctx, logsite.Msg("could not make a ready worktree"), fields, err)
			return unused
		}
	}
	return unused
}

// lastUse answers when the repository keeping its trees in HOME last had a
// workspace's worktree made: CREATED, or the use stamp when that is later.
func (p *Pool) lastUse(home string, created time.Time) (time.Time, error) {
	info, err := os.Stat(filepath.Join(home, usedFile))
	switch {
	case err == nil:
		if info.ModTime().After(created) {
			return info.ModTime(), nil
		}
	case !errors.Is(err, fs.ErrNotExist):
		return time.Time{}, fmt.Errorf("readyworktrees: read when %s was last used: %w", home, err)
	}
	return created, nil
}

// used dates the repository's last use to now. The worktree it is about is
// already the workspace's, so a date that cannot be written is recorded and
// fails nothing: the repository is only filled for on its creates.
func (p *Pool) used(log dlog.Logger, repoDir string) {
	home, why, err := homeOf(repoDir)
	if why != "" || p.deps.Count == 0 {
		return
	}
	if err == nil {
		err = os.MkdirAll(home, 0o755)
	}
	path := filepath.Join(home, usedFile)
	if err == nil {
		err = os.WriteFile(path, nil, 0o644)
	}
	if err == nil {
		now := p.deps.Clock.Now()
		err = os.Chtimes(path, now, now)
	}
	if err != nil {
		log.Error(opMake, "could not date a repository's last use; its ready worktrees may be given up early", dlog.WithCause(dlog.Context{"repo_dir": repoDir}, err))
	}
}

// keepNoneOfTheForgotten ends a filling: when the registry let REPO go during it,
// another daemon's Vacate may have looked before this one's last tree was
// offered, or while this one still wrote it, and nothing would lead anybody to
// that tree again. It outlives CTX, whose end leaves a tree half written
// (abandon), and a failure here is one whether or not CTX ended.
func (p *Pool) keepNoneOfTheForgotten(ctx context.Context, repo workspacestate.Repository, home string, fields dlog.Context) {
	lasting := context.WithoutCancel(ctx)
	bounded, cancel := p.deps.Clock.WithTimeout(lasting, p.deps.Bound)
	defer cancel()
	held, err := p.registered(bounded, repo.ID)
	if err == nil && !held {
		err = p.clearAll(bounded, repo.Dir, home, "the repository was forgotten")
	}
	if err != nil {
		p.unreadable(lasting, logsite.Msg("could not make sure that a forgotten repository keeps no ready worktree"), fields, err)
	}
}

// registered reports whether the registry holds the repository ID now.
func (p *Pool) registered(ctx context.Context, id ids.RepoID) (bool, error) {
	repos, err := p.deps.DB.ListRepositories(ctx)
	if err != nil {
		return false, err
	}
	_, held := workspacestate.RepositoryWithID(repos, id)
	return held, nil
}

// clearDead clears every tree of HOME whose worker died: a filling or a take
// whose state file nobody holds, and a tree no state file names.
func (p *Pool) clearDead(ctx context.Context, repoDir, home string) error {
	filling, err := idsIn(home, stateFilling)
	if err != nil {
		return err
	}
	unfinished, err := takenIn(home)
	if err != nil {
		return err
	}
	for _, id := range filling {
		unfinished = append(unfinished, named{id: id, state: stateFilling})
	}
	for _, one := range unfinished {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		t, err := hold(home, one.id, one.state)
		if err != nil {
			return err
		}
		if t == nil {
			// Somebody is at work on it.
			continue
		}
		if err := p.clear(ctx, repoDir, t); err != nil {
			return err
		}
	}
	orphans, err := orphansIn(home)
	if err != nil {
		return err
	}
	for _, id := range orphans {
		if err := p.deps.Git.RemoveReadyWorktree(ctx, repoDir, filepath.Join(home, id)); err != nil {
			return err
		}
		p.discarded(repoDir, id, "no state file names it")
	}
	return nil
}

// clear ends the dead work on T, which this process holds, and lets it go. A take that died AFTER its move gave the
// workspace its whole tree (install), so its hand-over is finished; any other
// dead work leaves a tree that is nobody's, and it is removed.
func (p *Pool) clear(ctx context.Context, repoDir string, t *tree) error {
	if err := t.read(); err != nil {
		return errors.Join(err, t.release())
	}
	if t.To != "" {
		moved, err := p.deps.Git.ReadyWorktreeAt(t.To, t.id)
		if err == nil && moved {
			err = p.deps.Git.FinishReadyWorktreeMove(t.To)
		}
		if err != nil {
			return errors.Join(err, t.release())
		}
		if moved {
			p.deps.Log.Global().Info(opFill, "finished handing over a worktree whose take died after its move", dlog.Context{
				"repo_dir": repoDir, "ready_worktree": t.id, dlog.KeyWorkspaceDir: t.To})
			return t.forget()
		}
	}
	if err := p.remove(ctx, repoDir, t); err != nil {
		return err
	}
	p.discarded(repoDir, t.id, "the work on it never finished")
	return nil
}

// clearAll removes every tree of HOME nobody is at work on: the ready ones,
// recording WHY, and what dead work left.
func (p *Pool) clearAll(ctx context.Context, repoDir, home, why string) error {
	if err := p.clearDead(ctx, repoDir, home); err != nil {
		return err
	}
	return p.drain(ctx, repoDir, home, why)
}

// drain removes every ready tree of HOME, recording WHY.
func (p *Pool) drain(ctx context.Context, repoDir, home, why string) error {
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		t, err := claimAny(home, stateFilling)
		if t == nil || err != nil {
			return err
		}
		if err := p.remove(ctx, repoDir, t); err != nil {
			return err
		}
		p.discarded(repoDir, t.id, why)
	}
}

// discarded counts and records a ready worktree removed untaken.
func (p *Pool) discarded(repoDir, id, why string) {
	p.deps.Metrics.CountReadyWorktree(EventDiscarded)
	p.deps.Log.Global().Info(opFill, "removed a ready worktree", dlog.Context{"repo_dir": repoDir, "ready_worktree": id, "why": why})
}

// refresh brings the ready tree ID to COMMIT and answers whether it still
// stands ready. A tree not WANTED (more stand than are kept), or checked out
// under other SETTINGS, is removed. While it is refreshed it is nobody's to
// take, as while it was made.
func (p *Pool) refresh(ctx context.Context, repoDir, home, id, commit, settings string, wanted bool) (bool, error) {
	t, err := claim(home, id, stateFilling)
	if err != nil || t == nil {
		return false, err
	}
	why := ""
	switch {
	case !wanted:
		why = "the repository keeps fewer"
	case t.Commit == "":
		why = "its state file does not read"
	case t.Settings != settings:
		why = "it was checked out under other settings"
	}
	if why != "" {
		if err := p.remove(ctx, repoDir, t); err != nil {
			return false, err
		}
		p.discarded(repoDir, id, why)
		return false, nil
	}
	if t.Commit == commit {
		return true, t.offer()
	}
	from, started := t.Commit, p.deps.Clock.Now()
	bounded, cancel := p.deps.Clock.WithTimeout(ctx, p.deps.Bound)
	defer cancel()
	if err := p.deps.Git.RefreshReadyWorktree(bounded, t.dir(), commit); err != nil {
		return false, errors.Join(err, p.abandon(ctx, repoDir, t))
	}
	t.Commit = commit
	if err := t.write(); err != nil {
		return false, errors.Join(err, p.remove(ctx, repoDir, t))
	}
	if err := t.offer(); err != nil {
		return false, err
	}
	p.deps.Metrics.CountReadyWorktree(EventRefreshed)
	p.deps.Log.Global().Info(opFill, "brought a ready worktree to the primary branch's tip", dlog.Context{
		"repo_dir": repoDir, "ready_worktree": id, "from": from, "commit": commit, "duration_ms": p.deps.Clock.Now().Sub(started).Milliseconds()})
	return true, nil
}

// abandon gives up the tree T whose making or refreshing failed: removed, unless
// CTX ended, by the daemon's end or by a workspace's own worktree. A tree cut
// short is left to the next filling (clearDead), so nothing is deleted beside
// the worktree the filling stopped for.
func (p *Pool) abandon(ctx context.Context, repoDir string, t *tree) error {
	if ctx.Err() != nil {
		return t.release()
	}
	return p.remove(ctx, repoDir, t)
}

// fill makes one ready tree of COMMIT in HOME.
func (p *Pool) fill(ctx context.Context, repoDir, home, commit, settings string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	started := p.deps.Clock.Now()
	t, err := newTree(home)
	if err != nil {
		return err
	}
	t.Commit, t.Settings = commit, settings
	bounded, cancel := p.deps.Clock.WithTimeout(ctx, p.deps.Bound)
	defer cancel()
	if err := p.deps.Git.AddReadyWorktree(bounded, repoDir, t.dir(), commit); err != nil {
		return errors.Join(err, p.abandon(ctx, repoDir, t))
	}
	if err := t.write(); err != nil {
		return errors.Join(err, p.remove(ctx, repoDir, t))
	}
	if err := t.offer(); err != nil {
		return err
	}
	p.deps.Metrics.CountReadyWorktree(EventFilled)
	p.deps.Log.Global().Info(opFill, "made a ready worktree", dlog.Context{
		"repo_dir": repoDir, "ready_worktree": t.id, "commit": commit, "duration_ms": p.deps.Clock.Now().Sub(started).Milliseconds()})
	return nil
}

// Edges observes the workspaces' lifecycle for the pool (wsedges.Observer). A
// LANDING is the daemon's edge for a primary branch that moved, so it has the
// filler bring the ready worktrees to the new tip.
type Edges struct{ p *Pool }

// Edges answers the pool's observer.
func (p *Pool) Edges() Edges { return Edges{p: p} }

// Landed implements wsedges.Observer.
func (e Edges) Landed(ids.WorkspaceID) { e.p.Wake() }

// TurnStarted implements wsedges.Observer.
func (Edges) TurnStarted(ids.WorkspaceID) {}

// TurnEnded implements wsedges.Observer.
func (Edges) TurnEnded(ids.WorkspaceID) {}

// TurnEndedUnobserved implements wsedges.Observer.
func (Edges) TurnEndedUnobserved(ids.WorkspaceID) {}

// NeedsInput implements wsedges.Observer.
func (Edges) NeedsInput(ids.WorkspaceID) {}

// Finished implements wsedges.Observer.
func (Edges) Finished(workspacestate.Workspace, workspacestate.FinishOutcome) {}

// PullRequestOwned implements wsedges.Observer.
func (Edges) PullRequestOwned(ids.WorkspaceID, linkstate.PullRequestKey) {}

// Evicted implements wsedges.Observer.
func (Edges) Evicted(ids.WorkspaceID, string) {}

// ColdGated implements wsedges.Observer.
func (Edges) ColdGated(ids.WorkspaceID) {}

// Retargeted implements wsedges.Observer.
func (Edges) Retargeted(workspacestate.ParentChange) {}
