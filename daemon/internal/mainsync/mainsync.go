// Package mainsync keeps each registered repository's main checkout at its
// upstream: when a sweep of the repositories (internal/repodivergence) finds
// a primary branch behind its upstream and not ahead, the daemon
// fast-forwards it, programmatically, with no workspace involved. Only a
// fast-forward that fails in the index or the worktree (the branch diverged,
// local changes in the way, git itself failing) is told to the repository's
// main workspace, as a deferred prompt asking it to repair the checkout
// (zettel/v1/main_sync.proto). A fetch that failed for want of a network
// is the sweep's to log, and is told to no workspace.
//
// NOTHING ELSE WRITES THE CHECKOUT WHILE IT IS FAST-FORWARDED, BY
// CONSTRUCTION, but for the two gaps named below:
//
//   - the repository's merge queue, the one writer of its main branch, holds
//     its target for the sync (merge.Orchestrator.HoldTargetForSync), which
//     it grants only while no merge is in line or running, and admits none
//     until the sync releases it. The hold is of the main checkout's own lock
//     too, which a merge queue lead's landing holds, whoever started it;
//   - the main workspace's turn sequence is held for the sync
//     (promptqueue.Queue.Exclusively), so no turn starts during it, and a turn
//     already running, or that may be (Deps.TurnMayRun), defers the sync to the
//     next sweep: HEAD never moves under an agent's turn. Live detached work
//     defers nothing, since a workspace may have some for hours.
//
// OUTSIDE A LANDING, A DAEMON NEVER CHANGES THE FILES OF A WORKSPACE IT DOES
// NOT SERVE (daemon/AGENTS.md, "A workspace's files are its serving
// daemon's"). While several daemons run, an older one may still serve the main
// workspace, and a turn running there is one this daemon cannot see. Its sync
// is put off until this daemon serves it: the next sweep asks again, so a
// put-off sync loses nothing. Who serves it is asked INSIDE THE HELD TURN
// SEQUENCE, and a move to another daemon waits for that hold as every bounce
// waits for a standing call (promptqueue.Queue.RequestBounce), so the
// workspace cannot leave between the answer and the fast-forward. A closed
// main workspace has no turn sequence and no daemon moves it, so it is asked
// right before the fast-forward, with nothing held.
//
// WHAT THE HOLD DOES NOT COVER, each open only for the length of one
// fast-forward or at the very start of a handover:
//
//   - a turn the vendor opens by itself, which passes no turn sequence, may
//     begin after TurnMayRun was asked;
//   - an open main workspace no daemon has claimed has no session to hand over,
//     so a successor may open it, once a handover began, without waiting for
//     this hold. Deps.Serves, asked under the hold, refuses every sync begun
//     after the handover did.
//
// ONE FAILURE IS TOLD ONCE: the failure last told is recorded per repository
// (wsm MainSyncTold), and the same upstream commit and cause found again, by
// the next sweep or after a restart, is logged and not told again.
package mainsync

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/workspacestate"
	conversationv1 "zettel/proto/conversation/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/briefprompt"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/gitclient"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/intakegate"
	"zettel/daemon/internal/prompthandler"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/promptroute"
	"zettel/daemon/internal/repodivergence"
	"zettel/daemon/internal/workspace"
	"zettel/logging/clock"
	"zettel/logging/logsite"
)

// The operations this package records under.
const (
	opSync = "daemon.mainsync.sync"
	opGate = "daemon.mainsync.gate"
)

// BriefRepair is the brief the repair prompt is composed from.
const BriefRepair = "main-sync-repair"

// Origin is the repair prompt's origin.
const Origin = conversationv1.PromptOrigin_PROMPT_ORIGIN_MAIN_SYNC_REPAIR

// Store is the part of the state client the sync reads and writes.
type Store interface {
	ListRepositories(ctx context.Context) ([]workspacestate.Repository, error)
	WorkspaceByDir(ctx context.Context, dir string) (workspacestate.Workspace, error)
	MainSyncTold(ctx context.Context, repo ids.RepoID) (mergestate.MainSyncTold, bool, error)
	RecordMainSyncTold(ctx context.Context, repo ids.RepoID, told mergestate.MainSyncTold) error
}

// Git is the part of the git leaf the sync uses.
type Git interface {
	ResolveRef(ctx context.Context, repoDir, ref string) (string, error)
	FastForward(ctx context.Context, dir, commit string) error
}

// Target holds a repository's merge target for the sync.
type Target interface {
	HoldTargetForSync(ctx context.Context, dir string) (release func(), held bool, err error)
}

// Turns holds a workspace's turn sequence for the sync.
type Turns interface {
	Exclusively(ctx context.Context, ws ids.WorkspaceID, what string, perform func(context.Context) error) error
}

// Deps are the sync's collaborators: everything but the prompt handler,
// which is handed to Run.
type Deps struct {
	Store  Store
	Git    Git
	Target Target
	Turns  Turns
	// TurnMayRun reports whether a turn runs in the workspace at DIR, or may
	// (workspace.Fleet.TurnMayRun).
	TurnMayRun func(ws ids.WorkspaceID, dir string) (bool, error)
	// Open reopens a closed workspace, so the repair prompt reaches an agent.
	Open   func(ctx context.Context, ws ids.WorkspaceID) error
	Briefs mergeapi.BriefLoader
	// Notices measures every notice this service submits
	// (briefprompt.Composer.Meter). REQUIRED.
	Notices briefprompt.Meter
	MintKey func(prefix string) (string, error)
	// Serves reports whether this daemon serves: only the serving daemon
	// writes a checkout or tells a workspace.
	Serves func() bool
	// WhoServes reports whether this daemon serves one workspace now, and
	// names the daemon that does (rollout.Controller.WhoServes). Serves
	// answers for the whole daemon from its takeover on, while an older one
	// may still serve the main workspace.
	WhoServes func(ws ids.WorkspaceID) (daemon string, here bool)
	Clock     clock.Clock
	Log       dlog.Logger
}

// Syncer is the main sync.
type Syncer struct {
	deps Deps
	gate *intakegate.Gate
	mu   sync.Mutex
	// latest is each repository's newest measure not yet acted on; a newer
	// one replaces it, since only the latest state of a branch matters.
	latest map[ids.RepoID]repodivergence.Counted
	order  []ids.RepoID
	// putOffTo is, for each repository whose sync is put off because another
	// daemon serves its main workspace, the put-off last recorded, so the
	// sweeps of one leave one record.
	putOffTo map[ids.RepoID]putOffRecord
	wake     chan struct{}
}

// New builds the sync, refusing a missing collaborator.
func New(deps Deps) (*Syncer, error) {
	if deps.Store == nil || deps.Git == nil || deps.Target == nil || deps.Turns == nil || deps.TurnMayRun == nil || deps.Open == nil ||
		deps.Briefs == nil || deps.MintKey == nil || deps.Serves == nil || deps.WhoServes == nil || deps.Clock == nil || deps.Log == nil {
		return nil, errors.New("mainsync: every collaborator is required")
	}
	return &Syncer{deps: deps, gate: intakegate.NewFor(deps.Serves, deps.Log, opGate, "the main checkouts' syncs"),
		latest: map[ids.RepoID]repodivergence.Counted{}, putOffTo: map[ids.RepoID]putOffRecord{}, wake: make(chan struct{}, 1)}, nil
}

// Observe is the divergence sweep's sink: it takes a repository's measure
// and never blocks the sweep. Only a branch behind its upstream is work.
func (s *Syncer) Observe(repo ids.RepoID, measure repodivergence.Measure) {
	counted, ok := measure.(repodivergence.Counted)
	if !ok || counted.Behind == 0 {
		return
	}
	s.mu.Lock()
	if _, pending := s.latest[repo]; !pending {
		s.order = append(s.order, repo)
	}
	s.latest[repo] = counted
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run syncs every observed repository, in the order observed, until ctx
// ends.
func (s *Syncer) Run(ctx context.Context, prompts prompthandler.Submitter) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		}
		for _, repo := range s.take() {
			s.Sync(ctx, prompts, repo.id, repo.measure)
		}
	}
}

type observed struct {
	id      ids.RepoID
	measure repodivergence.Counted
}

func (s *Syncer) take() []observed {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]observed, 0, len(s.order))
	for _, id := range s.order {
		out = append(out, observed{id, s.latest[id]})
	}
	s.latest, s.order = map[ids.RepoID]repodivergence.Counted{}, nil
	return out
}

// Sync acts on one repository's measure: fast-forwards a branch that is
// behind and not ahead, and tells the main workspace a fast-forward that
// cannot be made.
func (s *Syncer) Sync(ctx context.Context, prompts prompthandler.Submitter, repoID ids.RepoID, m repodivergence.Counted) {
	fields := dlog.Context{"repo_id": string(repoID), "branch": m.Branch, "upstream": m.Upstream, "fetched": m.Fetched, "ahead": m.Ahead, "behind": m.Behind}
	if !s.gate.Admits() {
		return
	}
	repo, err := s.repository(ctx, repoID)
	if err != nil {
		s.deps.Log.Error(opSync, "could not read the repository; its main checkout is not synced this sweep", dlog.WithCause(fields, err))
		return
	}
	fields["dir"] = repo.Dir
	// The git leaf records its own failures; these record what they cost.
	local, err := s.deps.Git.ResolveRef(ctx, repo.Dir, m.Branch)
	if err != nil {
		s.deps.Log.Info(opSync, "the primary branch could not be resolved; the next sweep tries again", dlog.WithCause(fields, err))
		return
	}
	// THE UPSTREAM IS READ FROM THE REF THE COUNT WAS MADE AGAINST: the
	// daemon's private ref (repodivergence.Counted.Fetched), which its own
	// fetch wrote, never refs/remotes/*, which the daemon does not fetch.
	upstream, err := s.deps.Git.ResolveRef(ctx, repo.Dir, m.Fetched)
	if err != nil {
		s.deps.Log.Info(opSync, "the upstream could not be resolved; the next sweep tries again", dlog.WithCause(fields, err))
		return
	}
	failure := &zettelv1.MainSyncFailure{Repository: &workspacev1.RepositoryRef{Id: string(repo.ID), Dir: repo.Dir},
		Branch: m.Branch, Upstream: m.Upstream, LocalSha: local, UpstreamSha: upstream}
	fields["local_sha"], fields["upstream_sha"] = local, upstream
	main, err := s.deps.Store.WorkspaceByDir(ctx, repo.Dir)
	if err != nil {
		s.deps.Log.Error(opSync, "the repository's main checkout has no workspace; it is not synced, since a failure would have no agent to tell", dlog.WithCause(fields, err))
		return
	}
	fields[dlog.KeyWorkspaceID] = string(main.ID)
	// A DIVERGED BRANCH IS TOLD WHOEVER SERVES THE MAIN WORKSPACE: the prompt
	// changes no file, and its route delivers it through the serving daemon.
	if m.Ahead > 0 {
		failure.Cause = &zettelv1.MainSyncFailureCause{Cause: &zettelv1.MainSyncFailureCause_Diverged{Diverged: &zettelv1.MainSyncFailureDiverged{
			Ahead: uint32(m.Ahead), Behind: uint32(m.Behind)}}}
		s.tell(ctx, prompts, main, failure, fields)
		return
	}
	// ASKED BEFORE ANYTHING IS HELD, so a put-off sync takes no hold;
	// fastForward asks again under it.
	if s.putOff(repo.ID, main.ID, fields) {
		return
	}
	release, held, err := s.deps.Target.HoldTargetForSync(ctx, repo.Dir)
	switch {
	case err != nil:
		s.deps.Log.Error(opSync, "could not hold the repository's merge target; its main checkout is not synced this sweep", dlog.WithCause(fields, err))
		return
	case !held:
		s.deps.Log.Debug(opSync, "a merge of the repository is in line or running; the sync waits for the next sweep", fields)
		return
	}
	defer release()
	// READ AGAIN UNDER THE TARGET'S HOLD: the wait for it may have outlived the
	// first read, and a workspace reopened meanwhile has a turn sequence to
	// hold.
	main, err = s.deps.Store.WorkspaceByDir(ctx, repo.Dir)
	if err != nil {
		s.deps.Log.Error(opSync, "could not read the main workspace again under the merge target's hold; its checkout is not synced this sweep", dlog.WithCause(fields, err))
		return
	}
	ffErr := s.fastForward(ctx, main, repo.Dir, m.Fetched)
	elsewhere, putOff := servedElsewhere(ffErr)
	var refused *fastForwardError
	switch {
	case putOff:
		s.recordPutOff(repo.ID, putOffRecord{daemon: elsewhere}, fields)
	case errors.Is(ffErr, errHandingOver):
		s.deps.Log.Debug(opSync, "this daemon began handing its workspaces over; the sync is its successor's", fields)
	case errors.Is(ffErr, errTurnMayRun):
		s.deps.Log.Debug(opSync, "a turn runs in the main workspace, or may; the sync waits for the next sweep", fields)
	case ffErr == nil:
		s.deps.Log.Info(opSync, "fast-forwarded the main checkout to its upstream", fields)
	case ctx.Err() != nil:
		// ASKED BEFORE GIT'S FAILURE IS READ: git runs under this context, so
		// the stop ends it as a failure of its own.
		s.deps.Log.Debug(opSync, "the daemon stopped before the main checkout was fast-forwarded; its next start sweeps again", dlog.WithCause(fields, ffErr))
	case errors.As(ffErr, &refused):
		failure.Cause = causeOf(refused.err, m.Fetched)
		s.tell(ctx, prompts, main, failure, fields)
	default:
		// THE CHECKOUT WAS NEVER TOUCHED, so there is nothing in it for an
		// agent to repair.
		s.deps.Log.Error(opSync, "could not hold the main workspace's turns, or read whether one runs; its checkout is not synced this sweep", dlog.WithCause(fields, ffErr))
	}
}

// fastForwardError is a fast-forward git failed: the one failure of a sync that
// is the checkout's, and so the main workspace's to repair.
type fastForwardError struct{ err error }

func (e *fastForwardError) Error() string {
	return fmt.Sprintf("mainsync: fast-forward the main checkout: %v", e.err)
}

func (e *fastForwardError) Unwrap() error { return e.err }

// errTurnMayRun defers a sync whose main workspace is in a turn, or may be.
var errTurnMayRun = errors.New("mainsync: a turn runs in the main workspace, or may")

// errHandingOver leaves a sync to the successor this daemon began handing its
// workspaces to.
var errHandingOver = errors.New("mainsync: this daemon is handing its workspaces over")

// servedElsewhereError puts off a sync whose main workspace another daemon
// serves.
type servedElsewhereError struct {
	// daemon names the daemon serving it (Deps.WhoServes).
	daemon string
}

func (e *servedElsewhereError) Error() string {
	return fmt.Sprintf("mainsync: the daemon %s serves the main workspace", e.daemon)
}

// movingAway stands for the daemon a workspace is moving to, for a refusal
// that does not name it.
const movingAway = "the daemon it is moving to"

// servedElsewhere reports whether ERR puts a sync off because this daemon does
// not serve its main workspace, and names the daemon that does: this sync's own
// check, or the refusal of a workspace on its way to another daemon by its turn
// sequence, by the prompt's route, or by its reopening.
func servedElsewhere(err error) (daemon string, putOff bool) {
	var own *servedElsewhereError
	if errors.As(err, &own) {
		return own.daemon, true
	}
	_, refused := workspace.StandingRefusal(err)
	return movingAway, refused || errors.Is(err, bounce.ErrMovedAway) || errors.Is(err, promptroute.ErrServedElsewhere)
}

// fastForward moves DIR to UPSTREAM while nothing else may: under the main
// workspace's held turn sequence when it is open. A sync that must wait is
// answered as errTurnMayRun, errHandingOver or an error servedElsewhere
// reads, and a fast-forward that failed as a fastForwardError; any other error
// is a hold or a read that failed before the checkout was touched.
func (s *Syncer) fastForward(ctx context.Context, main workspacestate.Workspace, dir, upstream string) error {
	if main.Finished {
		if err := s.servedHere(main.ID); err != nil {
			return err
		}
		return s.moveTo(ctx, dir, upstream)
	}
	return s.deps.Turns.Exclusively(ctx, main.ID, "main sync", func(ctx context.Context) error {
		if err := s.servedHere(main.ID); err != nil {
			return err
		}
		mayRun, err := s.deps.TurnMayRun(main.ID, main.Dir)
		if err != nil {
			return err
		}
		if mayRun {
			return errTurnMayRun
		}
		return s.moveTo(ctx, dir, upstream)
	})
}

// moveTo fast-forwards DIR to UPSTREAM, answering git's failure as a
// fastForwardError.
func (s *Syncer) moveTo(ctx context.Context, dir, upstream string) error {
	if err := s.deps.Git.FastForward(ctx, dir, upstream); err != nil {
		return &fastForwardError{err: err}
	}
	return nil
}

// servedHere refuses a sync of MAIN unless this daemon still serves, and
// serves MAIN. A handover moves only the workspaces with a session, so one no
// daemon claimed yet is guarded by the daemon's own standing.
func (s *Syncer) servedHere(main ids.WorkspaceID) error {
	if !s.deps.Serves() {
		return errHandingOver
	}
	if daemon, here := s.deps.WhoServes(main); !here {
		return &servedElsewhereError{daemon: daemon}
	}
	return nil
}

// putOff reports whether REPO's sync waits because another daemon serves its
// main workspace MAIN, recording it. One served here is forgotten, so putting
// it off again is recorded again.
func (s *Syncer) putOff(repo ids.RepoID, main ids.WorkspaceID, fields dlog.Context) bool {
	daemon, here := s.deps.WhoServes(main)
	if here {
		s.forgetPutOff(repo)
		return false
	}
	s.recordPutOff(repo, putOffRecord{daemon: daemon}, fields)
	return true
}

// forgetPutOff forgets REPO's put-off, so the next one is recorded.
func (s *Syncer) forgetPutOff(repo ids.RepoID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.putOffTo, repo)
}

// putOffRecord is what a put-off's record says.
type putOffRecord struct {
	// daemon names the daemon serving the main workspace.
	daemon string
	// repair reports that what waits is the repair prompt, not the
	// fast-forward.
	repair bool
}

// recordPutOff records that REPO's sync waits because another daemon serves its
// main workspace, once per change of PUT: the sweep comes every minute, and an
// older daemon may serve a workspace for hours. A fast-forward waits until this
// daemon serves the workspace. A repair prompt is routed to the daemon that
// does, so only the instant it moves refuses it; the reopening of a finished
// workspace is this daemon's own act, and waits until this daemon serves it.
func (s *Syncer) recordPutOff(repo ids.RepoID, put putOffRecord, fields dlog.Context) {
	s.mu.Lock()
	before, recorded := s.putOffTo[repo]
	s.putOffTo[repo] = put
	s.mu.Unlock()
	if recorded && before == put {
		return
	}
	fields = dlog.Merge(fields, dlog.Context{"serving_daemon": put.daemon})
	if put.repair {
		s.deps.Log.Info(opSync, "the main workspace is served by another daemon, or moving to one, and could not be told; a later sweep tells it", fields)
		return
	}
	s.deps.Log.Info(opSync, "the main workspace is served by another daemon, or moving to one; its checkout waits for the first sweep after this daemon serves it", fields)
}

// causeOf is a failed fast-forward's cause: local changes git refused to
// overwrite, with the paths it named, or git failing otherwise.
func causeOf(err error, upstream string) *zettelv1.MainSyncFailureCause {
	var gitErr *gitclient.Error
	if !errors.As(err, &gitErr) {
		return &zettelv1.MainSyncFailureCause{Cause: &zettelv1.MainSyncFailureCause_GitFailed{GitFailed: &zettelv1.MainSyncFailureGitFailed{
			Command: "git merge --ff-only " + upstream, ExitStatus: -1, Stderr: err.Error()}}}
	}
	if paths := overwrittenPaths(gitErr.Stderr); len(paths) > 0 {
		return &zettelv1.MainSyncFailureCause{Cause: &zettelv1.MainSyncFailureCause_LocalChanges{LocalChanges: &zettelv1.MainSyncFailureLocalChanges{Paths: paths}}}
	}
	return &zettelv1.MainSyncFailureCause{Cause: &zettelv1.MainSyncFailureCause_GitFailed{GitFailed: &zettelv1.MainSyncFailureGitFailed{
		Command: "git " + strings.Join(gitErr.Args, " "), ExitStatus: int32(gitErr.ExitCode), Stderr: gitErr.Stderr}}}
}

// overwrittenPaths reads the paths git names when it refuses to overwrite
// local changes or untracked files: the tab-indented lines after its
// "would be overwritten" heading (gitclient.WouldOverwrite).
func overwrittenPaths(stderr string) []string {
	var paths []string
	listing := false
	for _, line := range strings.Split(stderr, "\n") {
		switch {
		case gitclient.WouldOverwrite(line):
			listing = true
		case listing && strings.HasPrefix(line, "\t"):
			paths = append(paths, strings.TrimSpace(line))
		default:
			listing = false
		}
	}
	return paths
}

// kindOf names a failure's cause for the told record.
func kindOf(f *zettelv1.MainSyncFailure) string {
	switch f.GetCause().GetCause().(type) {
	case *zettelv1.MainSyncFailureCause_Diverged:
		return "diverged"
	case *zettelv1.MainSyncFailureCause_LocalChanges:
		return "local_changes"
	case *zettelv1.MainSyncFailureCause_GitFailed:
		return "git_failed"
	}
	panic(fmt.Sprintf("mainsync: cause %T has no kind", f.GetCause().GetCause()))
}

// tell asks MAIN to repair its checkout, once per upstream commit and cause,
// reopening it first when it is closed.
func (s *Syncer) tell(ctx context.Context, prompts prompthandler.Submitter, main workspacestate.Workspace, f *zettelv1.MainSyncFailure, fields dlog.Context) {
	kind := kindOf(f)
	fields["cause"] = kind
	repo := ids.RepoID(f.GetRepository().GetId())
	told, found, err := s.deps.Store.MainSyncTold(ctx, repo)
	if err != nil {
		s.deps.Log.Error(opSync, "could not read the failure last told; the main workspace is not told this sweep", dlog.WithCause(fields, err))
		return
	}
	if found && told.UpstreamSHA == f.GetUpstreamSha() && told.Cause == kind {
		s.forgetPutOff(repo)
		s.deps.Log.Info(opSync, "the main checkout still cannot be fast-forwarded, as its workspace was already told", fields)
		return
	}
	if main.Finished {
		if err := s.deps.Open(ctx, main.ID); err != nil {
			if daemon, putOff := servedElsewhere(err); putOff {
				s.recordPutOff(repo, putOffRecord{daemon: daemon, repair: true}, fields)
				return
			}
			s.deps.Log.Error(opSync, "could not reopen the main workspace to tell it the failed sync; it is told on a later sweep", dlog.WithCause(fields, err))
			return
		}
	}
	turn, err := briefprompt.Composer{Briefs: s.deps.Briefs, MintKey: s.deps.MintKey, Meter: s.deps.Notices}.
		Submit(ctx, prompts, main.ID, BriefRepair, briefValues(f), "main-sync-repair", Origin)
	switch briefprompt.StepOf(err) {
	case briefprompt.StepCompose:
		s.deps.Log.Error(opSync, "could not compose the repair prompt; the main workspace is told on a later sweep", dlog.WithCause(fields, err))
		return
	case briefprompt.StepMint:
		s.deps.Log.Error(opSync, "could not mint the repair prompt's idempotency key; the main workspace is told on a later sweep", dlog.WithCause(fields, err))
		return
	case briefprompt.StepSubmit:
		if errors.Is(err, promptqueue.ErrColdGate) {
			// The cold gate is the user's to answer and the daemon never
			// passes it, so a refusal at it is no fault: nothing is recorded
			// as told, and the first sweep after the user answers tells it.
			s.forgetPutOff(repo)
			fields["gate"] = coldGateDetail(err)
			s.deps.Log.Info(opSync, "the main workspace is parked at its cold gate; the repair waits for the user to answer the gate", fields)
			return
		}
		if daemon, putOff := servedElsewhere(err); putOff {
			s.recordPutOff(repo, putOffRecord{daemon: daemon, repair: true}, fields)
			return
		}
		s.deps.Log.Log(prompthandler.FailureLevel(err), opSync, logsite.Msg("could not submit the repair prompt to the main workspace; it is told on a later sweep"), dlog.WithCause(fields, err))
		return
	}
	s.forgetPutOff(repo)
	fields["turn"] = string(turn)
	if err := s.deps.Store.RecordMainSyncTold(ctx, repo, mergestate.MainSyncTold{UpstreamSHA: f.GetUpstreamSha(), Cause: kind, At: s.deps.Clock.Now()}); err != nil {
		s.deps.Log.Error(opSync, "told the main workspace but could not record it; the next sweep may tell it again", dlog.WithCause(fields, err))
		return
	}
	s.deps.Log.Info(opSync, "the main checkout could not be fast-forwarded; asked its workspace to repair it", fields)
}

// coldGateDetail is the gate's own sentence a cold-gate refusal carries, or
// the refusal's text when it carries none.
func coldGateDetail(err error) string {
	var refusal *promptqueue.ColdGateRefusal
	if errors.As(err, &refusal) && refusal.Detail != "" {
		return refusal.Detail
	}
	return err.Error()
}

// briefValues are the repair brief's placeholders.
func briefValues(f *zettelv1.MainSyncFailure) map[string]string {
	var cause string
	switch c := f.GetCause().GetCause().(type) {
	case *zettelv1.MainSyncFailureCause_Diverged:
		cause = fmt.Sprintf("`%s` has diverged from `%s`: it holds %d commit(s) the upstream lacks, and lacks %d of the upstream's.",
			f.GetBranch(), f.GetUpstream(), c.Diverged.GetAhead(), c.Diverged.GetBehind())
	case *zettelv1.MainSyncFailureCause_LocalChanges:
		cause = "Local changes in the checkout touch files the fast-forward would change, so git refused and changed nothing:\n- `" +
			strings.Join(c.LocalChanges.GetPaths(), "`\n- `") + "`"
	case *zettelv1.MainSyncFailureCause_GitFailed:
		cause = fmt.Sprintf("`%s` exited %d:\n~~~text\n%s\n~~~", c.GitFailed.GetCommand(), c.GitFailed.GetExitStatus(), strings.TrimSpace(c.GitFailed.GetStderr()))
	}
	return map[string]string{
		"repository":   f.GetRepository().GetDir(),
		"branch":       f.GetBranch(),
		"upstream":     f.GetUpstream(),
		"local_sha":    f.GetLocalSha(),
		"upstream_sha": f.GetUpstreamSha(),
		"cause":        cause,
	}
}

// repository finds REPO in the registry.
func (s *Syncer) repository(ctx context.Context, id ids.RepoID) (workspacestate.Repository, error) {
	repos, err := s.deps.Store.ListRepositories(ctx)
	if err != nil {
		return workspacestate.Repository{}, err
	}
	if repo, ok := workspacestate.RepositoryWithID(repos, id); ok {
		return repo, nil
	}
	return workspacestate.Repository{}, fmt.Errorf("mainsync: repository %s is not registered", id)
}
