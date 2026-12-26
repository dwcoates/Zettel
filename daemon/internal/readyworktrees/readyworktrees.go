// Package readyworktrees makes every workspace's worktree, and keeps a few made
// ahead of time so that making one is a rename. `git worktree add` writes the
// whole tree file by file (0.9 to 6s over 76 creates, 2026-12-21 to
// 2026-12-23); a READY worktree is that work already done, and a workspace
// TAKES one with `git worktree move` and a branch switch.
//
// WHERE THEY ARE. A repository's ready worktrees lie in the hidden directory
// worktreedir.ReadyDir, inside its worktrees directory, so a take never leaves
// the volume. Each is detached at the primary branch's tip, locked in git
// (gitclient's readyworktree.go says why) and named by a random id, which git's
// admin directory for it keeps after the move.
//
// ONE FILE PER TREE SAYS WHAT IT IS, and its name is its state:
//
//	<id>.filling        being made, refreshed or removed
//	<id>.ready          whole; anybody may take it
//	<id>.<dir>.taken    claimed by a take that has not finished, for the
//	                    workspace directory whose hash <dir> is
//
// THE KERNEL ARBITRATES. Whoever works on a tree holds the record lock on its
// state file for as long as it does, and changes the state by renaming the
// file. Two takes, in one daemon or in the two of a handover, both name
// `<id>.ready`: one rename finds it and the other does not. A half-made tree
// has no `<id>.ready` to be claimed by. A holder that dies leaves its state
// file unlocked, which is what tells a dead work's leavings from live work.
//
// A TAKE CHECKS WHAT IT IS GIVEN. The tree must hold what git checked out and
// nothing else, ignored files included, and it must be what `worktree add`
// would make now: a repository with a post-checkout hook, submodules, a sparse
// checkout, per-worktree config or worktrees linked by relative paths is not
// eligible, and a tree checked out under other line-ending or filter settings is
// dropped. With no ready tree, or an ineligible repository, the worktree is made
// the ordinary way, which is a normal outcome and is recorded as one.
//
// FILLING is the state root's last daemon's alone (Deps.Begin, as
// internal/owedworktrees), one tree at a time, on an edge and never by polling:
// this daemon beginning, a worktree made or taken, a branch landing, and a
// repository's last use passing out of RecentFor, whose trees are then removed.
// It never runs in a repository while a workspace's worktree is being made
// there; one that starts stops the filling, and its end begins it again. Its
// git yields the processor to every other process, so a merge's gate or a
// deploy running beside it is not slowed by it. See filler.go.
package readyworktrees

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/gitclient"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/worktreedir"
	"zettel/logging/clock"
	"zettel/logging/logsite"
)

// The records this package writes.
const (
	opMake = "daemon.ready_worktrees.make"
	opTake = "daemon.ready_worktrees.take"
	opFill = "daemon.ready_worktrees.fill"
)

const (
	// DefaultCount is how many ready worktrees a repository keeps: two, so a
	// second workspace made right after the first finds one too.
	DefaultCount = 2
	// RecentFor is how long after its last workspace was made or restored a
	// repository keeps ready worktrees. Past it, they are removed.
	RecentFor = 24 * time.Hour
	// lookAgainAfter is how long after a look that failed the next one is taken,
	// when nothing wakes the filler sooner. It decides only how long a tree that
	// is no longer kept may outlive its day, so it is a small part of that day.
	lookAgainAfter = RecentFor / 24
)

// Origin is how a workspace got its worktree.
type Origin string

const (
	// Taken: a ready worktree was moved into place.
	Taken Origin = "taken"
	// Made: git checked a whole tree out.
	Made Origin = "made"
)

// Why is why a worktree was made rather than taken.
type Why string

const (
	// WhyOff: the pool is turned off (a count of zero).
	WhyOff Why = "off"
	// WhyNoneReady: the repository had no ready worktree fit to take.
	WhyNoneReady Why = "none_ready"
	// WhyElsewhere: the workspace's directory is not in the repository's
	// worktrees directory, so a ready tree might not even be on its volume.
	WhyElsewhere Why = "outside_the_worktrees_directory"
	// WhyDestinationStands: something is already at the workspace's directory;
	// git decides whether a worktree may be made there.
	WhyDestinationStands Why = "destination_stands"
	// WhySharedParent: the repository's own git directory is elsewhere, so its
	// worktrees directory may be another repository's too.
	WhySharedParent Why = "separate_git_directory"
	// The repository's own reasons, read from git (gitclient.CheckoutFacts).
	WhyPostCheckoutHook Why = "post_checkout_hook"
	WhySubmodules       Why = "submodules"
	WhyWorktreeConfig   Why = "worktree_config"
	WhySparseCheckout   Why = "sparse_checkout"
	WhyRelativeLinks    Why = "relative_worktree_links"
)

// Event is one thing that happened to the ready worktrees, as the metrics
// count it.
type Event string

const (
	// EventTaken: a workspace took one.
	EventTaken Event = "taken"
	// EventMissed: a workspace found none fit to take.
	EventMissed Event = "missed"
	// EventIneligible: a workspace's worktree could not come from a ready one,
	// whatever was ready.
	EventIneligible Event = "ineligible"
	// EventFilled: one was made.
	EventFilled Event = "filled"
	// EventRefreshed: one was moved to the primary branch's new tip.
	EventRefreshed Event = "refreshed"
	// EventDiscarded: one was removed untaken.
	EventDiscarded Event = "discarded"
)

// Events is every Event, the closed vocabulary the metrics serve.
var Events = []Event{EventTaken, EventMissed, EventIneligible, EventFilled, EventRefreshed, EventDiscarded}

// DB is what the filler reads: the repositories, and when each last had a
// workspace made in it.
type DB interface {
	ListRepositories(ctx context.Context) ([]workspacestate.Repository, error)
	ListWorkspaces(ctx context.Context) ([]workspacestate.Workspace, error)
}

// Metrics counts the pool's events (runtimemetrics.Surface).
type Metrics interface {
	CountReadyWorktree(event Event)
}

// Deps are the pool's collaborators.
type Deps struct {
	DB  DB
	Git gitclient.WorkspaceWorktrees
	// Begin answers the latch the filler waits on: closed once this daemon is
	// its state root's last (owedworktrees.Deps.Begin). It is read when Run
	// starts. A TAKE WAITS ON NOTHING: any daemon that serves may take.
	Begin func() <-chan struct{}
	// Count is how many ready worktrees a repository keeps. Zero turns the
	// pool off: every worktree is made the ordinary way, and what an earlier
	// daemon left ready is removed.
	Count int
	// Bound bounds the git steps of one take, of its undo, and of making or
	// refreshing one ready worktree: the create's measured worktree bound
	// (workspace.DefaultWorktreeBound), since each does no more than a create.
	Bound time.Duration
	// Clock is what those bounds and the uses' age are measured on.
	Clock   clock.Source
	Metrics Metrics
	Log     dlog.Surfaces
}

// Pool makes every workspace's worktree.
type Pool struct {
	deps Deps
	wake chan struct{}

	mu    sync.Mutex
	repos map[string]*activity
}

// activity is what this daemon is doing in one repository.
type activity struct {
	// making counts the workspaces' worktrees being made or taken now.
	making int
	// stop ends the filling under way in the repository; nil when none is.
	stop context.CancelCauseFunc
	// ended closes once that filling holds no tree any more.
	ended chan struct{}
}

// New builds the pool. A missing collaborator, a negative count or a
// non-positive bound is a defect, refused loudly.
func New(deps Deps) (*Pool, error) {
	if deps.DB == nil || deps.Git == nil || deps.Begin == nil || deps.Clock == nil || deps.Metrics == nil || deps.Log == nil || deps.Count < 0 || deps.Bound <= 0 {
		return nil, fmt.Errorf("readyworktrees: a store, git, a begin latch, a clock, metrics, a log, a count of zero or more and a positive bound are required (count %d, bound %s)", deps.Count, deps.Bound)
	}
	return &Pool{deps: deps, wake: make(chan struct{}, 1), repos: map[string]*activity{}}, nil
}

// request is one workspace's worktree to provide.
type request struct {
	repoDir string
	dir     string
	branch  string
	// baseRef is what a NEW branch is cut at; empty for an existing branch.
	baseRef string
}

// ref is the ref whose tree the worktree will hold.
func (r request) ref() string {
	if r.baseRef != "" {
		return r.baseRef
	}
	return "refs/heads/" + r.branch
}

// Create makes a worktree of a new BRANCH cut at BASEREF, at WORKTREEDIR, from
// a ready one when there is one, and says which it was.
func (p *Pool) Create(ctx context.Context, repoDir, branch, baseRef, worktreeDir string) (Origin, error) {
	if baseRef == "" {
		panic(fmt.Sprintf("readyworktrees: a worktree of the new branch %q names no commit to cut it at", branch))
	}
	return p.provide(ctx, request{repoDir: repoDir, dir: worktreeDir, branch: branch, baseRef: baseRef}, func(ctx context.Context) error {
		return p.deps.Git.CreateWorktree(ctx, repoDir, branch, baseRef, worktreeDir)
	})
}

// Restore checks the EXISTING BRANCH out at WORKTREEDIR again, from a ready
// worktree when there is one, and says which it was.
func (p *Pool) Restore(ctx context.Context, repoDir, worktreeDir, branch string) (Origin, error) {
	return p.provide(ctx, request{repoDir: repoDir, dir: worktreeDir, branch: branch}, func(ctx context.Context) error {
		return p.deps.Git.RestoreWorktree(ctx, repoDir, worktreeDir, branch)
	})
}

// Settle ends what a take that DIED left for the workspace directory DIR: its
// tree, still in the ready directory and on the workspace's branch, which git
// would refuse to check out a second time. A branch the dead take made stays,
// as one a killed `worktree add -b` made does. No take headed anywhere else is
// waited for or touched.
//
// WHEN IT ANSWERS NIL, NO TREE OF A TAKE HEADED FOR DIR IS LEFT. Whoever is
// still at work on one, a filler clearing it (which this stops) or a live take
// of the same directory, is waited for, bounded by Deps.Bound.
func (p *Pool) Settle(ctx context.Context, repoDir, dir string) error {
	defer p.enter(repoDir)()
	ctx, cancel := p.deps.Clock.WithTimeout(ctx, p.deps.Bound)
	defer cancel()
	return p.settle(ctx, repoDir, dir)
}

// settle is Settle for a caller that has entered the repository and bounded CTX.
func (p *Pool) settle(ctx context.Context, repoDir, dir string) error {
	home, why, err := homeOf(repoDir)
	if err != nil || why != "" {
		return err
	}
	taken, err := takenIn(home)
	if err != nil {
		return err
	}
	for _, dead := range taken {
		if dead.state != takenFor(dir) {
			continue
		}
		t, err := await(ctx, home, dead.id, dead.state)
		if err != nil {
			return err
		}
		if t == nil {
			continue
		}
		if err := p.clear(ctx, repoDir, t); err != nil {
			return err
		}
	}
	return nil
}

// Vacate removes every ready worktree of the repository at REPODIR, which the
// registry is about to let go, and keeps this daemon from making another until
// RELEASE. The caller deletes the repository's record in between; a daemon that
// dies before the delete leaves the repository registered, for the next filling
// to keep.
//
// NO TREE OUTLIVES THE RECORD, whichever daemon made it, unless that daemon is
// killed over the delete itself. RELEASE removes what
// another daemon's filler, which this one cannot hold back, offered before the
// delete, and that filler removes what it offers after it (keep).
func (p *Pool) Vacate(ctx context.Context, repoDir string) (release func(), err error) {
	done := p.enter(repoDir)
	if err := p.vacate(ctx, repoDir); err != nil {
		done()
		return nil, err
	}
	return func() {
		defer done()
		if err := p.vacate(context.WithoutCancel(ctx), repoDir); err != nil {
			p.deps.Log.Global().Error(opFill, "could not remove the ready worktrees made while their repository was being forgotten", dlog.WithCause(dlog.Context{"repo_dir": repoDir}, err))
		}
	}, nil
}

// vacate removes the repository's ready worktrees, for a caller that has
// entered it.
func (p *Pool) vacate(ctx context.Context, repoDir string) error {
	ctx, cancel := p.deps.Clock.WithTimeout(ctx, p.deps.Bound)
	defer cancel()
	if err := p.awaitFilling(ctx, repoKey(repoDir)); err != nil {
		return err
	}
	main := worktreedir.Main(repoDir)
	gone, err := isGone(main)
	if err != nil {
		return err
	}
	if gone {
		// NO GIT IS LEFT TO ASK, and none of these trees works without it, so
		// their directory goes as it stands. Only a repository whose git
		// directory was its own kept any (homeOf).
		home := filepath.Join(main+worktreedir.Suffix, worktreedir.ReadyDirName)
		if err := os.RemoveAll(home); err != nil {
			return fmt.Errorf("readyworktrees: remove the ready worktrees of a repository that is gone: %w", err)
		}
		return nil
	}
	home, why, err := homeOf(repoDir)
	if err != nil || why != "" {
		return err
	}
	return p.clearAll(ctx, repoDir, home, "the repository is being forgotten")
}

// isGone reports whether the repository whose main worktree is MAIN is no longer
// on the disk: its directory, or git's within it.
func isGone(main string) (bool, error) {
	switch _, err := os.Stat(filepath.Join(main, ".git")); {
	case err == nil:
		return false, nil
	case errors.Is(err, fs.ErrNotExist):
		return true, nil
	default:
		return false, fmt.Errorf("readyworktrees: read the repository at %s: %w", main, err)
	}
}

// provide answers REQ's worktree: a ready one taken, or one made by MAKE.
//
// A TAKE THAT FAILS IS THE STEP'S FAILURE, never a reason to try the ordinary
// way behind it: its cause is git's, and a create that hid it would hide it
// every time.
func (p *Pool) provide(ctx context.Context, req request, make func(ctx context.Context) error) (Origin, error) {
	done := p.enter(req.repoDir)
	defer done()
	log := p.deps.Log.Global()
	started := p.deps.Clock.Now()
	fields := dlog.Context{
		"repo_dir": req.repoDir, "worktree_dir": req.dir, dlog.KeyWorkspaceDir: req.dir,
		"branch": req.branch, "base_ref": req.baseRef, "new_branch": req.baseRef != "",
	}
	why, err := p.take(ctx, log, req, fields)
	fields["duration_ms"] = p.deps.Clock.Now().Sub(started).Milliseconds()
	if err != nil {
		log.Info(opMake, "a workspace's worktree could not be taken from a ready one", dlog.WithCause(fields, err))
		return Taken, err
	}
	if why == "" {
		p.used(log, req.repoDir)
		p.deps.Metrics.CountReadyWorktree(EventTaken)
		fields["origin"] = string(Taken)
		log.Info(opMake, "a workspace took a ready worktree", fields)
		return Taken, nil
	}
	fields["origin"], fields["why"] = string(Made), string(why)
	switch why {
	case WhyOff:
	case WhyNoneReady:
		p.deps.Metrics.CountReadyWorktree(EventMissed)
	default:
		p.deps.Metrics.CountReadyWorktree(EventIneligible)
	}
	if err := make(ctx); err != nil {
		return Made, err
	}
	p.used(log, req.repoDir)
	fields["duration_ms"] = p.deps.Clock.Now().Sub(started).Milliseconds()
	log.Info(opMake, "made a workspace's worktree the ordinary way", fields)
	return Made, nil
}

// take gives REQ a ready worktree, or answers why it cannot have one. An error
// is a take that began and failed; what it held is removed.
func (p *Pool) take(ctx context.Context, log dlog.Logger, req request, fields dlog.Context) (Why, error) {
	ctx, cancel := p.deps.Clock.WithTimeout(ctx, p.deps.Bound)
	defer cancel()
	// A DEAD TAKE IS SETTLED WHETHER OR NOT THE POOL IS ON: its tree may hold
	// the very branch the ordinary way would check out.
	if err := p.settle(ctx, req.repoDir, req.dir); err != nil {
		log.Error(opTake, "could not clear what a take that died left for a workspace's directory", dlog.WithCause(fields, err))
		return "", err
	}
	if p.deps.Count == 0 {
		return WhyOff, nil
	}
	readyDir, why, err := takeable(req)
	if err != nil {
		log.Error(opTake, "could not tell whether a workspace may take a ready worktree", dlog.WithCause(fields, err))
		return "", err
	}
	if why != "" {
		return why, nil
	}
	var facts *gitclient.CheckoutFacts
	for {
		started := p.deps.Clock.Now()
		tree, err := claimAny(readyDir, takenFor(req.dir))
		if err != nil {
			log.Error(opTake, "could not claim a ready worktree", dlog.WithCause(fields, err))
			return "", err
		}
		claimed := p.deps.Clock.Now()
		// THE REPOSITORY AND THE TREE ARE READ TOGETHER, being independent and
		// most of what a take costs. The repository is read with no tree in
		// hand too, so one that can have none is recorded as that and not as
		// one that ran out.
		fitness := p.judgeFitness(ctx, tree)
		if facts == nil {
			read, why, err := p.judgeRequest(ctx, req)
			if err != nil || why != "" {
				<-fitness
				// The tree given up is dead, and the next filling removes it.
				return why, errors.Join(err, tree.release())
			}
			facts = &read
		}
		fit := <-fitness
		if tree == nil {
			return WhyNoneReady, nil
		}
		if fit.err != nil {
			return "", errors.Join(fit.err, p.remove(context.WithoutCancel(ctx), req.repoDir, tree))
		}
		if fit.unfit == "" && tree.Settings != facts.Settings {
			fit.unfit = "it was checked out under other settings"
		}
		if fit.unfit != "" {
			if err := p.discard(ctx, log, req.repoDir, tree, fit.unfit); err != nil {
				return "", err
			}
			continue
		}
		judged := p.deps.Clock.Now()
		fields["ready_worktree"], fields["ready_commit"], fields["commit"] = tree.id, tree.Commit, facts.Commit
		fields["claim_ms"], fields["check_ms"] = claimed.Sub(started).Milliseconds(), judged.Sub(claimed).Milliseconds()
		return "", p.install(ctx, req, tree, fields)
	}
}

// judgeRequest answers what a checkout of REQ's ref depends on, or why REQ can
// have no ready worktree whichever one it is.
func (p *Pool) judgeRequest(ctx context.Context, req request) (gitclient.CheckoutFacts, Why, error) {
	type registration struct {
		stands bool
		err    error
	}
	registered := make(chan registration, 1)
	inflight.Go(func() {
		stands, err := p.deps.Git.WorktreeRegistered(ctx, req.repoDir, req.dir)
		registered <- registration{stands, err}
	})
	facts, err := p.deps.Git.CheckoutFacts(ctx, req.repoDir, req.ref())
	registeredAt := <-registered
	if err := errors.Join(err, registeredAt.err); err != nil {
		return gitclient.CheckoutFacts{}, "", err
	}
	if registeredAt.stands {
		// GIT MOVES A TREE OVER A REGISTRATION WHOSE DIRECTORY IS GONE and
		// deletes that registration, index and all. `worktree add` refuses
		// one, so its answer is the one given.
		return gitclient.CheckoutFacts{}, WhyDestinationStands, nil
	}
	return facts, ineligible(facts), nil
}

// install puts the claimed TREE on REQ's branch and moves it to REQ's
// directory, undoing the whole take when a step fails.
//
// THE MOVE COMES LAST, so a tree seen at a workspace's directory is always
// whole and on its branch, whenever a daemon dies. A take that dies before its
// move leaves its tree where only the pool looks, and it is removed; one that
// dies after it leaves the workspace's tree, and only its hand-over is finished
// (clear). So nothing outside the ready directory is ever cleared away.
func (p *Pool) install(ctx context.Context, req request, tree *tree, fields dlog.Context) error {
	step := func(name string, run func() error) error {
		started := p.deps.Clock.Now()
		err := run()
		fields[name+"_ms"] = p.deps.Clock.Now().Sub(started).Milliseconds()
		return err
	}
	tree.To = req.dir
	if err := tree.write(); err != nil {
		return p.undo(ctx, req, tree, err)
	}
	if err := step("switch", func() error {
		if req.baseRef == "" {
			return p.deps.Git.SwitchToBranch(ctx, tree.dir(), req.branch)
		}
		return p.deps.Git.SwitchToNewBranch(ctx, req.repoDir, tree.dir(), req.branch, req.baseRef)
	}); err != nil {
		return p.undo(ctx, req, tree, err)
	}
	if err := step("move", func() error { return p.deps.Git.MoveReadyWorktree(ctx, req.repoDir, tree.dir(), req.dir) }); err != nil {
		return p.undo(ctx, req, tree, err)
	}
	if err := p.deps.Git.HandOverReadyWorktree(req.dir); err != nil {
		return p.undo(ctx, req, tree, err)
	}
	// THE WORKSPACE HAS ITS WORKTREE. A state file that will not go is only the
	// take's leaving, which the next filling clears, so it is recorded and
	// fails no create.
	if err := tree.forget(); err != nil {
		p.deps.Log.Global().Error(opTake, "a taken worktree's state file could not be removed; the next filling removes it", dlog.WithCause(fields, err))
	}
	return nil
}

// undo removes what the take of TREE for REQ made, whatever step CAUSE ended it
// in, and answers CAUSE with whatever the undo itself could not do. It outlives
// CTX, whose end may be CAUSE.
//
// ONLY THE TAKE'S OWN TREE AND ITS OWN BRANCH ARE REMOVED. The tree is known by
// its id wherever the move left it: in the ready directory, at REQ's directory,
// or inside a directory that appeared there meanwhile. A NEW branch is the
// take's exactly when that tree is on it, since git makes none that exists; one
// a failed switch made and never moved the tree to is gone already
// (gitclient's SwitchToNewBranch).
func (p *Pool) undo(ctx context.Context, req request, tree *tree, cause error) error {
	ctx, cancel := p.deps.Clock.WithTimeout(context.WithoutCancel(ctx), p.deps.Bound)
	defer cancel()
	err, branched := cause, false
	for _, dir := range []string{tree.dir(), req.dir, filepath.Join(req.dir, tree.id)} {
		ours, readErr := p.deps.Git.ReadyWorktreeAt(dir, tree.id)
		if readErr != nil || !ours {
			err = errors.Join(err, readErr)
			continue
		}
		if req.baseRef != "" {
			on, readErr := p.deps.Git.OnBranch(ctx, dir, req.branch)
			err = errors.Join(err, readErr)
			branched = branched || on
		}
		if dir != tree.dir() {
			err = errors.Join(err, p.deps.Git.RemoveReadyWorktree(ctx, req.repoDir, dir))
		}
	}
	err = errors.Join(err, p.remove(ctx, req.repoDir, tree))
	if branched {
		err = errors.Join(err, p.deps.Git.DeleteBranch(ctx, req.repoDir, req.branch))
	}
	return err
}

// fitness is whether a claimed tree may be given to a workspace: UNFIT says
// why not, and ERR that it could not be told.
type fitness struct {
	unfit string
	err   error
}

// remove removes the claimed TREE and its state. A CTX that ends stops it, and
// the next filling removes what is left.
func (p *Pool) remove(ctx context.Context, repoDir string, tree *tree) error {
	ctx, cancel := p.deps.Clock.WithTimeout(ctx, p.deps.Bound)
	defer cancel()
	if err := p.deps.Git.RemoveReadyWorktree(ctx, repoDir, tree.dir()); err != nil {
		// THE STATE FILE STAYS, unlocked, so the next filling finds the tree
		// and removes it.
		return errors.Join(err, tree.release())
	}
	return tree.forget()
}

// discard removes the claimed TREE because it is UNFIT to be anybody's.
func (p *Pool) discard(ctx context.Context, log dlog.Logger, repoDir string, tree *tree, unfit string) error {
	fields := dlog.Context{"repo_dir": repoDir, "ready_worktree": tree.id, "ready_commit": tree.Commit, "unfit": unfit}
	if err := p.remove(context.WithoutCancel(ctx), repoDir, tree); err != nil {
		log.Error(opTake, "a ready worktree nobody should take could not be removed", dlog.WithCause(fields, err))
		return err
	}
	p.deps.Metrics.CountReadyWorktree(EventDiscarded)
	log.Info(opTake, "removed a ready worktree nobody should take", fields)
	return nil
}

// takeable answers the directory REQ's repository keeps its ready worktrees in,
// or why REQ cannot take one wherever they are.
func takeable(req request) (string, Why, error) {
	readyDir, why, err := homeOf(req.repoDir)
	if err != nil || why != "" {
		return "", why, err
	}
	in, err := sameDir(filepath.Dir(req.dir), filepath.Dir(readyDir))
	if err != nil {
		return "", "", err
	}
	if !in {
		return "", WhyElsewhere, nil
	}
	switch _, err := os.Lstat(req.dir); {
	case err == nil:
		return "", WhyDestinationStands, nil
	case !errors.Is(err, os.ErrNotExist):
		return "", "", fmt.Errorf("readyworktrees: read %s: %w", req.dir, err)
	}
	return readyDir, "", nil
}

// homeOf answers where the repository at REPODIR keeps its ready worktrees. A
// repository whose `.git` is a file keeps its worktrees beside itself
// (worktreedir.Parent), in a directory other repositories may share, so it
// keeps none: one repository's tree must never be another's to take.
func homeOf(repoDir string) (string, Why, error) {
	main := worktreedir.Main(repoDir)
	info, err := os.Stat(filepath.Join(main, ".git"))
	if err != nil {
		return "", "", fmt.Errorf("readyworktrees: read the repository at %s: %w", main, err)
	}
	if !info.IsDir() {
		return "", WhySharedParent, nil
	}
	dir, err := worktreedir.ReadyDir(main)
	return dir, "", err
}

// sameDir reports whether A and B name one directory. One that does not exist
// is no directory's equal but its own spelling's.
func sameDir(a, b string) (bool, error) {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true, nil
	}
	left, err := os.Stat(a)
	if err == nil {
		var right os.FileInfo
		if right, err = os.Stat(b); err == nil {
			return os.SameFile(left, right), nil
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, fmt.Errorf("readyworktrees: compare %s with %s: %w", a, b, err)
}

// ineligible answers why no tree checked out earlier can stand for one checked
// out now, empty when one can.
func ineligible(facts gitclient.CheckoutFacts) Why {
	switch {
	case facts.PostCheckoutHook != "":
		return WhyPostCheckoutHook
	case facts.Submodules:
		return WhySubmodules
	case facts.WorktreeConfig:
		return WhyWorktreeConfig
	case facts.SparseCheckout:
		return WhySparseCheckout
	case facts.RelativeLinks:
		return WhyRelativeLinks
	}
	return ""
}

// repoKey is how this daemon's own state names the repository at REPODIR.
func repoKey(repoDir string) string { return filepath.Clean(worktreedir.Main(repoDir)) }

// errWorktreeWanted is why a filling under way stops: a workspace's own
// worktree is being made in the repository.
var errWorktreeWanted = errors.New("readyworktrees: a workspace's worktree is being made in the repository")

// enter marks a workspace's worktree being made in the repository at REPODIR,
// stopping the filling under way there, and answers what ends the mark. The
// last to end wakes the filler.
func (p *Pool) enter(repoDir string) (done func()) {
	key := repoKey(repoDir)
	p.mu.Lock()
	defer p.mu.Unlock()
	act := p.activityOf(key)
	act.making++
	if act.stop != nil {
		act.stop(errWorktreeWanted)
	}
	return func() {
		p.mu.Lock()
		act.making--
		last := act.making == 0
		p.mu.Unlock()
		if last {
			p.Wake()
		}
	}
}

// beginFilling marks the repository at KEY as being filled, under a context a
// workspace's worktree ends, or answers false while one is being made there.
func (p *Pool) beginFilling(ctx context.Context, key string) (context.Context, func(), bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	act := p.activityOf(key)
	if act.making > 0 {
		return nil, nil, false
	}
	ctx, stop := context.WithCancelCause(ctx)
	ended := make(chan struct{})
	act.stop, act.ended = stop, ended
	return ctx, func() {
		p.mu.Lock()
		act.stop, act.ended = nil, nil
		p.mu.Unlock()
		stop(nil)
		close(ended)
	}, true
}

// awaitFilling waits until no filling is under way in the repository at KEY,
// which its caller has entered, so none begins either.
func (p *Pool) awaitFilling(ctx context.Context, key string) error {
	p.mu.Lock()
	ended := p.activityOf(key).ended
	p.mu.Unlock()
	if ended == nil {
		return nil
	}
	select {
	case <-ended:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("readyworktrees: the filling under way in %s did not end: %w", key, ctx.Err())
	}
}

// activityOf answers KEY's activity, made on first ask. p.mu is held.
func (p *Pool) activityOf(key string) *activity {
	act, ok := p.repos[key]
	if !ok {
		act = &activity{}
		p.repos[key] = act
	}
	return act
}

// unreadable records what could not be read or done while filling: at INFO when
// CTX, the filling's own, ended, by the daemon's end or by a workspace's own
// worktree, at ERROR otherwise. A step that overran Deps.Bound is a failure like
// any other, though the git it stopped was cancelled too.
func (p *Pool) unreadable(ctx context.Context, message logsite.Message, fields dlog.Context, err error) {
	log := p.deps.Log.Global()
	if ctx.Err() != nil {
		log.Info(opFill, "keeping the ready worktrees was cut short", dlog.WithCause(fields, errors.Join(context.Cause(ctx), err)))
		return
	}
	bounded := dlog.Context{"bound_ms": p.deps.Bound.Milliseconds()}
	maps.Copy(bounded, fields)
	log.Log(dlog.LevelError, opFill, message, dlog.WithCause(bounded, err))
}
