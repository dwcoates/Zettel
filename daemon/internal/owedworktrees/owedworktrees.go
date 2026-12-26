// Package owedworktrees makes the worktree every space's lead owes (stage 1
// of the spaces plan, docs/archive/PLAN-sidebar-spaces-and-leads.md). A lead is
// written in the same transaction as its space, at its planned directory,
// owing its worktree (wsm's worktreeowed.go); this service makes that
// worktree through the same git step a create takes, then settles the debt:
// made, or failed and recorded, never made again unasked.
//
// ONLY THE LAST DAEMON OF A STATE ROOT MAKES THEM (Deps.Begin): during a
// handover the outgoing daemon still serves, and two daemons cutting one
// lead's worktree would race in git. A fresh boot begins at once; a joining
// successor begins once no older daemon runs.
//
// IT RUNS ON A WAKE, NEVER A TIMER. It makes every owed worktree when it
// begins (the boot's, for leads written while no daemon ran, or by a
// migration), and again on every Wake, which the roster's publish sends after
// any write (a write that made a space made its lead).
//
// A SESSION START AWAITS ITS LEAD'S WORKTREE (Await): it registers its latch
// BEFORE it reads the row again, and the service closes a latch only AFTER
// its settle is written, so a settle can never fall between the read and the
// wait. The wait is bounded by the git step's own measured bound.
package owedworktrees

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/readyworktrees"
	"zettel/daemon/internal/standdown"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/logging/clock"
)

// op is the operation every record of this package carries.
const op = "daemon.owed_worktrees"

// DB is the store the service reads and settles through.
type DB interface {
	OwedWorktrees(ctx context.Context) ([]workspacestate.Workspace, error)
	SettleOwedWorktree(ctx context.Context, id ids.WorkspaceID, failure string) error
	Workspace(ctx context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error)
	ListRepositories(ctx context.Context) ([]workspacestate.Repository, error)
}

// Git tells whether a branch stands, and removes a worktree with its branch
// (the leftovers of a cut that was interrupted).
type Git interface {
	BranchExists(ctx context.Context, repoDir, branch string) (bool, error)
	Nuke(ctx context.Context, repoDir, worktreeDir, branch string) error
}

// Worktrees cuts a worktree of a new branch, from a ready one when there is
// one, and ends what a take that died left for a directory
// (readyworktrees.Pool).
type Worktrees interface {
	Create(ctx context.Context, repoDir, branch, baseRef, worktreeDir string) (readyworktrees.Origin, error)
	Settle(ctx context.Context, repoDir, worktreeDir string) error
}

// Deps are the service's collaborators.
type Deps struct {
	DB  DB
	Git Git
	// Worktrees makes the worktrees. REQUIRED.
	Worktrees Worktrees
	// Begin answers the latch the service waits on before it makes any
	// worktree: closed once this daemon is its state root's last daemon
	// (rollout's elders-gone signal for a joining successor, at once for a
	// fresh boot). It is read when Run starts. REQUIRED.
	Begin func() <-chan struct{}
	// Made brings up the views of a lead whose worktree was just made and
	// settled (workspace.Verbs.BringUpMadeLead), before its latch opens, so a
	// session start finds them. It records its own failures, and one never holds
	// the latch shut: the lead has its worktree. Its context outlives the
	// service's own, bounded by Bound (bringUp). REQUIRED.
	Made func(ctx context.Context, lead ids.WorkspaceID) error
	// Bound bounds one worktree's git step and one session start's wait for
	// its lead's worktree: the create's measured worktree bound
	// (workspace.DefaultWorktreeBound). REQUIRED.
	Bound time.Duration
	Log   dlog.Surfaces
}

// ErrFailed is a lead whose owed worktree could not be made; it carries no
// session until it has one.
var ErrFailed = errors.New("owedworktrees: the lead's worktree could not be made")

// ErrWaitOverran is a session start whose wait for its lead's worktree ran
// past its bound.
var ErrWaitOverran = errors.New("owedworktrees: the wait for the lead's worktree ran past its bound")

// Service makes the owed worktrees.
type Service struct {
	deps Deps
	// clock is what bounds the git step and a start's wait; a test drives it.
	clock   clock.Source
	wake    chan struct{}
	mu      sync.Mutex
	latches map[ids.WorkspaceID]chan struct{}
}

// New builds the service. A non-positive bound is a defect, refused loudly.
func New(deps Deps) (*Service, error) {
	if deps.DB == nil || deps.Git == nil || deps.Worktrees == nil || deps.Log == nil || deps.Begin == nil || deps.Made == nil || deps.Bound <= 0 {
		return nil, fmt.Errorf("owedworktrees: a store, git, a worktree maker, a log, a begin latch, a made hook and a positive bound are required (bound %s)", deps.Bound)
	}
	return &Service{deps: deps, clock: clock.System{}, wake: make(chan struct{}, 1), latches: map[ids.WorkspaceID]chan struct{}{}}, nil
}

// Wake asks the service to make every worktree owed now. It never blocks: a
// wake standing already covers this one.
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run makes every owed worktree once this daemon is its state root's last
// (Deps.Begin), and again on every Wake, until CTX ends, answering why it
// ended.
func (s *Service) Run(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.deps.Begin():
	}
	for {
		s.makeAll(ctx)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.wake:
		}
	}
}

// standDown records that the daemon's own end cut STEP short: the debt
// stands for the next daemon, and the cut is no failure.
func (s *Service) standDown(log dlog.Logger, step string, cause error) {
	log.Info(op, "the daemon stood down while a read for the worktrees the spaces' leads owe was under way; the next daemon makes them", dlog.Context{"step": step, "cause": cause.Error()})
}

// makeAll makes, one after another, every worktree owed when it reads them.
func (s *Service) makeAll(ctx context.Context) {
	log := s.deps.Log.Global()
	owed, err := s.deps.DB.OwedWorktrees(ctx)
	if standdown.CutShort(ctx, err) {
		s.standDown(log, "reading the worktrees the spaces' leads owe", err)
		return
	}
	if err != nil {
		log.Error(op, "could not read the worktrees the spaces' leads owe; none is made until the next wake", dlog.Context{"cause": err.Error()})
		return
	}
	if len(owed) == 0 {
		return
	}
	repos, err := s.deps.DB.ListRepositories(ctx)
	if standdown.CutShort(ctx, err) {
		s.standDown(log, "reading the repositories of the worktrees the spaces' leads owe", err)
		return
	}
	if err != nil {
		log.Error(op, "could not read the repositories to make the worktrees the spaces' leads owe; none is made until the next wake", dlog.Context{"cause": err.Error()})
		return
	}
	for _, lead := range owed {
		if ctx.Err() != nil {
			return
		}
		s.make(ctx, lead, repos)
	}
}

// make makes LEAD's owed worktree in its repository, among REPOS, settles the
// debt, and only then opens its latch.
func (s *Service) make(ctx context.Context, lead workspacestate.Workspace, repos []workspacestate.Repository) {
	log := s.deps.Log.Global()
	fields := dlog.Context{
		dlog.KeyWorkspaceID: string(lead.ID), "space": lead.Name, "kind": string(lead.Leads), "repo_id": string(lead.Repo),
		"dir": lead.Dir, "branch": lead.Branch, "base_ref": lead.ParentBranch,
	}
	repo, ok := workspacestate.RepositoryWithID(repos, lead.Repo)
	var cause error
	if !ok {
		cause = fmt.Errorf("repository %s is not registered", lead.Repo)
	} else {
		started := time.Now()
		gitCtx, cancel := s.clock.WithTimeout(ctx, s.deps.Bound)
		cause = s.cut(gitCtx, log, repo.Dir, lead, fields)
		overran := errors.Is(gitCtx.Err(), context.DeadlineExceeded)
		cancel()
		fields["duration_ms"] = time.Since(started).Milliseconds()
		if overran {
			fields["bound_ms"] = s.deps.Bound.Milliseconds()
			cause = fmt.Errorf("git ran past %s: %w", s.deps.Bound, cause)
		}
	}
	if standdown.CutShort(ctx, cause) {
		// THE DAEMON IS STANDING DOWN: the step was cut short, which says
		// nothing about the worktree, so the debt stands for the next daemon.
		log.Info(op, "the daemon stood down while a lead's worktree was being made; the next daemon makes it", dlog.WithCause(fields, cause))
		return
	}
	failure := ""
	if cause != nil {
		failure = cause.Error()
	}
	if err := s.deps.DB.SettleOwedWorktree(ctx, lead.ID, failure); standdown.CutShort(ctx, err) {
		log.Info(op, "the daemon stood down before a lead's worktree was settled; the next daemon settles it", dlog.WithCause(fields, err))
		return
	} else if errors.Is(err, state.ErrNotFound) {
		// THE LEAD WENT WITH ITS REPOSITORY while its worktree was being cut
		// (forgetting a repository deletes its spaces' leads): no debt is left
		// to settle, so this is no failure. The latch opens so a session start
		// awaiting it reads the row again and finds it gone.
		log.Info(op, "a lead was forgotten with its repository while its worktree was being made; nothing is owed", dlog.WithCause(fields, err))
		s.open(lead.ID)
		return
	} else if err != nil {
		log.Error(op, "could not record how making a lead's worktree ended; the debt stands", dlog.WithCause(fields, err))
		return
	}
	if cause != nil {
		log.Error(op, "could not make the worktree a space's lead owes; the lead is failed and is not tried again unasked", dlog.WithCause(fields, cause))
	} else {
		log.Info(op, "made the worktree a space's lead owed", fields)
		s.bringUp(ctx, log, lead.ID, fields)
	}
	s.open(lead.ID)
}

// bringUp brings up the views of LEAD, whose worktree was just made
// (Deps.Made), bounded.
//
// THE DAEMON'S END DOES NOT CUT IT: it is a few reads of the state database and
// one of git, and the exit joins this service's loop before it closes either.
// Cut halfway, each read that failed was recorded as an ERROR at an orderly exit
// (2026-12-26).
func (s *Service) bringUp(ctx context.Context, log dlog.Logger, lead ids.WorkspaceID, fields dlog.Context) {
	ctx, cancel := s.clock.WithTimeout(context.WithoutCancel(ctx), s.deps.Bound)
	defer cancel()
	if err := s.deps.Made(ctx, lead); err != nil {
		log.Debug(op, "the made lead's views were not brought up, as their own record says", dlog.WithCause(fields, err))
	}
}

// cut makes LEAD's worktree in the repository at REPODIR, resuming a cut an
// earlier daemon left unfinished.
//
// `git worktree add -b` makes the branch first and the tree after it, and a
// daemon standing down (or dying) in between leaves the branch standing with
// the tree absent or half written; the next daemon's `-b` then fails on the
// branch it finds. A LEAD'S BRANCH STANDING WHILE ITS WORKTREE IS STILL OWED
// IS ALWAYS SUCH A LEFTOVER: the branch is named with the lead's own minted
// id (wsm's plannedLeadWorktree), and no session starts on a lead before its
// debt is settled (Await), so nothing has ever been committed on it. The
// leftovers go (Nuke: the tree, registered or not, and the branch) and the
// cut is made whole again from BASEREF, so a cut can be interrupted any number
// of times and still end made or honestly failed, never failed for its own
// earlier attempt.
//
// AN INTERRUPTED TAKE'S TREE GOES FIRST (Worktrees.Settle): it still holds the
// branch checked out in the ready directory, and git deletes no branch a
// worktree holds.
func (s *Service) cut(ctx context.Context, log dlog.Logger, repoDir string, lead workspacestate.Workspace, fields dlog.Context) error {
	if err := s.deps.Worktrees.Settle(ctx, repoDir, lead.Dir); err != nil {
		return fmt.Errorf("end an interrupted take of the lead's worktree: %w", err)
	}
	exists, err := s.deps.Git.BranchExists(ctx, repoDir, lead.Branch)
	if err != nil {
		return fmt.Errorf("tell whether the lead's branch stands: %w", err)
	}
	if exists {
		log.Info(op, "a lead's branch stands while its worktree is still owed: an earlier daemon's cut was interrupted, so its leftovers go and the worktree is made again", fields)
		if err := s.deps.Git.Nuke(ctx, repoDir, lead.Dir, lead.Branch); err != nil {
			return fmt.Errorf("remove the leftovers of the interrupted cut: %w", err)
		}
	}
	origin, err := s.deps.Worktrees.Create(ctx, repoDir, lead.Branch, lead.ParentBranch, lead.Dir)
	fields["origin"] = string(origin)
	return err
}

// latch answers WS's latch, made on first ask.
func (s *Service) latch(ws ids.WorkspaceID) chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.latches[ws]
	if !ok {
		l = make(chan struct{})
		s.latches[ws] = l
	}
	return l
}

// open closes WS's latch, once its settle is written.
func (s *Service) open(ws ids.WorkspaceID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l, ok := s.latches[ws]; ok {
		close(l)
		delete(s.latches, ws)
	}
}

// Await waits until WS owes no worktree: at once when it owes none, until the
// service has made it otherwise, bounded. A failed one answers ErrFailed, an
// overrun ErrWaitOverran (recorded at ERROR with the bound), and both are
// final: the start fails and nothing waits again for it.
func (s *Service) Await(ctx context.Context, ws ids.WorkspaceID) error {
	latch := s.latch(ws)
	record, err := s.deps.DB.Workspace(ctx, ws)
	if err != nil {
		return fmt.Errorf("owedworktrees: read %s: %w", ws, err)
	}
	if !record.WorktreeOwed() {
		return nil
	}
	if record.WorktreeOwedFailure == "" {
		s.Wake()
		timer := s.clock.NewTimer(s.deps.Bound)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			s.deps.Log.Global().Error(op, "a session start's wait for its lead's worktree ran past its bound", dlog.Context{
				dlog.KeyWorkspaceID: string(ws), "bound_ms": s.deps.Bound.Milliseconds(),
			})
			return fmt.Errorf("owedworktrees: %s after %s: %w", ws, s.deps.Bound, ErrWaitOverran)
		case <-latch:
		}
		if record, err = s.deps.DB.Workspace(ctx, ws); err != nil {
			return fmt.Errorf("owedworktrees: read %s: %w", ws, err)
		}
	}
	if record.WorktreeOwedFailure != "" {
		return fmt.Errorf("owedworktrees: %s: %s: %w", ws, record.WorktreeOwedFailure, ErrFailed)
	}
	return nil
}
