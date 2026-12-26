package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"zettel/daemon/internal/account"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/nameprefix"
	"zettel/daemon/internal/startsteps"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/viewapi"
	"zettel/daemon/internal/wssummary"
	"zettel/logging/logsite"
)

// Register records a workspace Emacs announced. It is IDEMPOTENT by normalized
// directory: announcing the same tree twice yields the same workspace, with the
// same id, and mints nothing the second time.
//
// The facts the announcement omits are DERIVED FROM GIT rather than guessed:
// the repository is the tree's canonicalized common dir, the branch is what is
// checked out, and the parent branch is the repository's default branch. A
// directory that is not a git worktree at all is REFUSED — registering it would
// put a row in the roster that no git verb could ever act on.
func (v *verbs) Register(ctx context.Context, dir string, facts workspacestate.RegisterFacts) (workspacestate.Workspace, error) {
	record, _, err := v.register(ctx, dir, facts)
	return record, namedRefusal(err, "RegisterWorkspace")
}

// RegisterAll records every workspace Emacs re-announced in one call, each
// exactly as Register records it, and answers one Registered per dir, in the
// order given. One dir's refusal or fault never costs another its answer.
//
// THE DIRS ARE REGISTERED ONE AFTER ANOTHER AND THE ROSTER IS REPUBLISHED
// ONCE. Emacs re-announces every workspace it holds at a link edge, and as one
// RegisterWorkspace each that was dozens of concurrent registrations, each
// republishing the roster: every republication re-reads the whole arrangement,
// on what was then the state database's one connection, so the registrations
// queued behind each other's republications until Emacs's budget ran out
// (2026-11-03, `daemon.wsm.conn_pressure` led by
// `daemon.wsm.read_arrangement`). Here no
// two registrations contend, and the roster is read once, after the last.
func (v *verbs) RegisterAll(ctx context.Context, dirs []string) []Registered {
	answers := make([]Registered, 0, len(dirs))
	registered := 0
	for _, dir := range dirs {
		record, _, err := v.registerAdmitted(ctx, dir, workspacestate.RegisterFacts{Held: true})
		if err == nil {
			registered++
		}
		answers = append(answers, Registered{Dir: dir, Record: record, Err: namedRefusal(err, "RegisterWorkspaces")})
	}
	global := v.deps.Log.Global().With(dlog.Context{"dirs": len(dirs), "registered": registered})
	v.republishRegistry(ctx, global, opRegister)
	global.Info(opRegister, "registered the re-announced workspaces one after another and republished the roster once", nil)
	return answers
}

// register is THE registration, and it is the only one. Both RegisterWorkspace
// and RegisterRepository run it -- the second for the repository's own main
// worktree (owner ruling, 2026-09-14) -- because one directory must not have
// two registration behaviors depending on which rpc announced it. A near-copy
// in the repository verb would have had to re-derive the naming, re-bind the
// resolvers, re-claim the serving ownership and re-decide the revival, and the
// two would have drifted the first time either changed.
//
// It answers `created` in addition to the record, which is what tells the
// repository verb whether it MINTED the workspace or adopted one the registry
// already held. Register itself has no field to put that in
// (RegisterWorkspaceSuccess carries the ref and nothing else) and drops it.
func (v *verbs) register(ctx context.Context, dir string, facts workspacestate.RegisterFacts) (workspacestate.Workspace, bool, error) {
	record, created, err := v.registerAdmitted(ctx, dir, facts)
	if err != nil {
		return workspacestate.Workspace{}, false, err
	}
	v.republishRegistry(ctx, v.deps.Log.Global().With(dlog.Context{"dir": dir}), opRegister)
	return record, created, nil
}

// registerAdmitted is the whole of a registration but the roster's
// republication, which is register's: the row (registerRow), then its admission
// (admit).
// ensureMainWorktree runs it for a linked worktree's main worktree INSIDE that
// worktree's own registration, whose republication then carries both rows: one
// gesture, one roster.
//
// EVERY FAILURE IS RECORDED BY THE HALF IT FAILED IN, once. A caller wraps it
// and records nothing more.
func (v *verbs) registerAdmitted(ctx context.Context, dir string, facts workspacestate.RegisterFacts) (workspacestate.Workspace, bool, error) {
	entered, err := v.registerRow(ctx, dir, facts)
	if err != nil {
		return workspacestate.Workspace{}, false, err
	}
	if err := v.admit(ctx, entered.log, entered.record, entered.created); err != nil {
		return workspacestate.Workspace{}, false, fmt.Errorf("register %q: %w", entered.record.Dir, err)
	}
	return entered.record, entered.created, nil
}

// registeredRow is a workspace whose row the registry holds and whose directory
// has its log sink, and which nothing serves yet: it is owed its admission
// (admit) and the roster's republication.
type registeredRow struct {
	record  workspacestate.Workspace
	created bool
	log     dlog.Logger
}

// registerRow is a registration up to its row: the directory's facts derived
// and checked, the row written or found, and settled (settleRegistered). It
// draws nothing. Create runs it apart from the admission, because the row is all a
// new workspace's shim needs (create.go).
//
// EVERY FAILURE IS RECORDED HERE, once: a fault at ERROR, a refusal at INFO
// through its typed refusal. A caller wraps it and records nothing more.
func (v *verbs) registerRow(ctx context.Context, dir string, facts workspacestate.RegisterFacts) (registeredRow, error) {
	noDefaultBranch := logsite.Msg("could not resolve the repository default branch")
	global := v.deps.Log.Global().With(dlog.Context{"dir": dir})

	normalized, err := normalizeDir(dir)
	if err != nil {
		global.Error(opRegister, "the announced directory cannot be normalized", dlog.Context{"cause": err.Error()})
		return registeredRow{}, fmt.Errorf("register %q: %w", dir, err)
	}
	// A DIRECTORY THE REGISTRY HOLDS AS ANOTHER KIND IS ANSWERED AS ITSELF.
	// Registration is idempotent by dir, and Emacs re-announces every
	// workspace it holds when its daemon changes (a handover, an outage),
	// chat threads included. A thread's directory is no git worktree and
	// never was: what it is was settled when it was made (CreateThread), so
	// its re-announcement re-opens and re-admits the row it already is, and
	// git is asked about nothing. Only a repository workspace's facts are
	// git's to say.
	held, err := v.deps.DB.WorkspaceByDir(ctx, normalized)
	// A WORKSPACE THIS DAEMON HANDED TO ITS SUCCESSOR REGISTERS THERE, and is
	// refused here before anything is written: no re-open, no serving claim,
	// no resolver binding. During the 13:55 handover on 2026-10-31 Emacs,
	// pointed at this daemon by the successor's not_yet_adopted, kept
	// re-registering workspaces the successor had already adopted; each
	// registration wrote this daemon back into the serving row and both
	// daemons served the same workspaces. Answering success without the claim
	// still left Emacs attached here, so the refusal names the successor
	// (transferring_away{address}) and Emacs walks on to it. Taking a
	// workspace back is the take-back's own arbitrated claim (rollout
	// reclaim), never a registration.
	if err == nil {
		if err := v.refuseHandedAway(ctx, global, held); err != nil {
			return registeredRow{}, err
		}
		// Refused before git is asked anything: a finish removes the worktree.
		if err := refuseFinishedHeld(global, held, facts); err != nil {
			return registeredRow{}, err
		}
	}
	switch {
	case err == nil && held.Kind != workspacestate.WorkspaceKindRepository:
		global.Debug(opRegister, "the announced directory is a workspace of a kind git does not describe", dlog.Context{
			dlog.KeyWorkspaceID: string(held.ID), "kind": string(held.Kind),
		})
		return v.settleRegistered(ctx, global, normalized, held, false, facts)
	case err != nil && !errors.Is(err, state.ErrNotFound):
		global.Error(opRegister, "could not look up the announced directory's workspace", dlog.Context{"cause": err.Error()})
		return registeredRow{}, fmt.Errorf("register %q: look up the held workspace: %w", normalized, err)
	}
	if !IsWorktree(normalized) {
		// THE RPC IS THE CALLER'S TO NAME. This body serves two of them, so
		// it raises the refusal unnamed and each verb stamps its own through
		// namedRefusal.
		return registeredRow{}, refuse(global, "", ArmNotAWorktree,
			fmt.Sprintf("%q is not a git worktree", normalized), false)
	}

	// THE WORKSPACE SINK IS RESOLVED ONLY ONCE THE ROW EXISTS. A record's
	// `workspace_id` is the daemon-minted id, and until RegisterWorkspace
	// mints it there is no id to attribute these derivations to: they belong
	// to the announcement, so they go to the run log with the directory on
	// them, and every record from the mint onwards goes to the workspace's
	// own sink.
	// THE REPOSITORY IS ITS MAIN WORKTREE, not its common dir.
	// workspace.v1's RepositoryRef.dir is "the repository's normalized
	// main-worktree directory", and the merge geometry a top-level workspace
	// targets is that same directory: keyed by the common dir, every merge ran
	// `git -C <repo>/.git` and the self-repo comparison the rollout trigger
	// keys on could never match.
	//
	// AND IT IS ALWAYS GIT'S TO SAY. The row's repository is the roster's
	// grouping, so a workspace listed under a repository is a worktree OF that
	// repository only if the repository is read off the directory itself. A
	// caller that already knows the repository it means (creation, the main
	// worktree's own registration) still names it, and the name is checked
	// against git: a disagreement is a daemon bug, never an answer, so it
	// fails the registration with nothing written.
	main, err := v.repositoryOfWorktree(ctx, global, normalized, facts.RepoDir)
	if err != nil {
		return registeredRow{}, err
	}
	facts.RepoDir = main
	if facts.Branch == "" {
		branch, err := v.deps.Git.CurrentBranch(ctx, normalized)
		if err != nil {
			global.Error(opRegister, "could not resolve the checked-out branch", dlog.Context{"cause": err.Error()})
			return registeredRow{}, fmt.Errorf("register %q: current branch: %w", normalized, err)
		}
		facts.Branch = branch
		global.Debug(opRegister, "derived the branch from git", dlog.Context{"branch": branch})
	}
	// THE DEFAULT BRANCH IS READ ONCE a registration: a caller that names one
	// has just read it from git, and a workspace whose parent branch nobody
	// named takes the same answer as its parent.
	if facts.DefaultBranch == "" {
		branch, err := v.deps.Git.DefaultBranch(ctx, facts.RepoDir)
		if err != nil {
			global.Log(dlog.LevelError, opRegister, noDefaultBranch, dlog.Context{"cause": err.Error()})
			return registeredRow{}, fmt.Errorf("register %q: default branch: %w", normalized, err)
		}
		facts.DefaultBranch = branch
		global.Debug(opRegister, "derived the repository default branch from git", dlog.Context{
			"default_branch": branch,
		})
	}
	if facts.ParentBranch == "" {
		facts.ParentBranch = facts.DefaultBranch
		global.Debug(opRegister, "took the repository default branch as the parent branch", dlog.Context{"parent_branch": facts.ParentBranch})
	}
	if facts.Name == "" {
		facts.Name = filepath.Base(normalized)
		if workspacestate.IsMainWorktree(normalized, facts.RepoDir) {
			facts.Name = workspacestate.MainWorkspaceName(filepath.Base(facts.RepoDir))
		}
		global.Debug(opRegister, "derived the display name from the directory", dlog.Context{"name": facts.Name})
	}
	// THE MAIN WORKTREE IS REGISTERED FIRST. A repository is known exactly as
	// long as its main worktree is a registered workspace, and the registry
	// mints a repository only from that registration (wsm.ensureRepo), so a
	// linked worktree's announcement registers the main worktree before
	// itself, as the repository's open lead.
	if !workspacestate.IsMainWorktree(normalized, facts.RepoDir) {
		if _, err := v.ensureMainWorktree(ctx, global, facts.RepoDir, facts.DefaultBranch); err != nil {
			return registeredRow{}, err
		}
	}

	record, created, err := v.deps.DB.RegisterWorkspace(ctx, normalized, facts)
	if refused := temporaryRefusal(global, "", err); refused != nil {
		// THE RPC IS THE CALLER'S TO NAME, as for not_a_worktree above.
		return registeredRow{}, refused
	}
	// A NEW CHILD OF A PARENT THAT IS NOT OPEN IS REFUSED (wsm/family.go).
	if refusedByFamily(global, opRegister, err) {
		return registeredRow{}, err
	}
	if err != nil {
		global.Error(opRegister, "could not record the workspace", dlog.Context{"cause": err.Error()})
		return registeredRow{}, fmt.Errorf("register %q: %w", normalized, err)
	}
	return v.settleRegistered(ctx, global, normalized, record, created, facts)
}

// settleRegistered is a registered row's settling, whichever path found it:
// recorded on the workspace's own sink, and re-opened if the announcement means
// to hold it. CREATED says the registration minted the row. Every failure is
// recorded here, once.
func (v *verbs) settleRegistered(ctx context.Context, global dlog.Logger, normalized string, record workspacestate.Workspace, created bool, facts workspacestate.RegisterFacts) (registeredRow, error) {
	log, err := v.deps.Log.Workspace(normalized)
	if err != nil {
		global.Error(opRegister, "could not resolve the workspace log sink", dlog.Context{
			dlog.KeyWorkspaceID: string(record.ID), "cause": err.Error(),
		})
		return registeredRow{}, fmt.Errorf("register %q: resolve log sink: %w", normalized, err)
	}
	if created {
		// A WORKSPACE IS OWNED BY THE DAEMON THAT CREATED IT, from this
		// moment: it is in no predecessor's manifest, so no rollout standing
		// may answer it not_yet_adopted here.
		v.deps.Ownership.Created(record.ID)
		log.Info(opRegister, "registered a new workspace", dlog.Context{
			dlog.KeyWorkspaceID: string(record.ID), "branch": record.Branch, "repo": string(record.Repo),
		})
	} else {
		log.Debug(opRegister, "the workspace was already registered", dlog.Context{
			dlog.KeyWorkspaceID: string(record.ID),
		})
	}
	// A REGISTERED WORKSPACE IS AN OPEN WORKSPACE. Registration is idempotent
	// by dir, and the row it answers with is the row that is already there --
	// including a row a previous CLOSE marked closed. Handing that row back
	// untouched is how announcing a directory produced a workspace with NO
	// TAB: `closed = true` is the roster's whole tab-membership rule
	// (lisp/roster.el's `zettel-workspace-roster-desired-tabs'), so the editor drew
	// nothing, the minted ref's landing waited on a tab that was never coming,
	// and the workspace could not even be resolved by name to close it again.
	//
	// So ADDING a directory (`SPC TAB C-n') RE-OPENS its workspace, and the
	// standing rule is that a workspace's panels default to open whenever it
	// comes into the editor's hands.
	//
	// A RE-ANNOUNCEMENT RE-OPENS NOTHING (facts.Held): the host follows the
	// workspaces it holds to the daemon it now stands on, and one that finished
	// meanwhile stays finished. During the 12:24 handover on 2026-12-26 a
	// re-announcement waited out a batch mediator's finish and re-opened it, and
	// nothing closed it again.
	//
	// It is the FLAG that is cleared here and nothing else: OpenWorkspace's
	// session bring-up stays OpenWorkspace's, because registration has never
	// spawned anything and the mount is what spawns.
	//
	// A BORN-CLOSED REGISTRATION RE-OPENS NOTHING (facts.Closure): it is the
	// daemon's own guarantee that the main worktree exists, never Emacs
	// meaning to hold it.
	if err := refuseFinishedHeld(log, record, facts); err != nil {
		return registeredRow{}, err
	}
	if !created && record.Finished && facts.Finish == nil {
		// A FINISH STILL REMOVING THE WORKTREE IS WAITED FOR (holdDirGate), so
		// the row is never re-opened over a tree on its way out; one the
		// removal took is restored from its branch when the roster publishes
		// (SettleMissingDirectory). The gate is held until the row is open, so no
		// purge or retire takes the tree in between.
		release, err := v.holdDirGate(ctx, log, opRegister, record.ID)
		if err != nil {
			return registeredRow{}, fmt.Errorf("register %q: %w", normalized, err)
		}
		err = v.deps.DB.Reopen(ctx, record.ID, v.deps.Instance)
		release()
		if err != nil {
			// A CLOSED CHILD OF A PARENT THAT IS NOT OPEN STAYS CLOSED
			// (wsm/family.go): the announcement is refused parent_not_open.
			if refusedByFamily(log, opRegister, err) {
				return registeredRow{}, err
			}
			log.Error(opRegister, "could not re-open the announced workspace", dlog.Context{
				dlog.KeyWorkspaceID: string(record.ID), "cause": err.Error(),
			})
			return registeredRow{}, fmt.Errorf("register %q: re-open the closed workspace: %w", normalized, err)
		}
		record.Finished = false
		log.Info(opRegister, "the announcement re-opened a closed workspace", dlog.Context{
			dlog.KeyWorkspaceID: string(record.ID), "dir": record.Dir,
		})
	}
	return registeredRow{record: record, created: created, log: log}, nil
}

// refuseFinishedHeld refuses the re-announcement (FACTS.Held) of RECORD, a
// workspace that has finished: it stays finished, and nothing is written.
func refuseFinishedHeld(log dlog.Logger, record workspacestate.Workspace, facts workspacestate.RegisterFacts) error {
	if !facts.Held || !record.Finished {
		return nil
	}
	return refuse(log.With(dlog.Context{dlog.KeyWorkspaceID: string(record.ID)}), "", ArmClosed,
		fmt.Sprintf("workspace %q has finished; only opening it brings it back", record.Name), false)
}

// admit makes a registered workspace one this daemon serves: its directory
// bound on every resolver, its awaited correspondence restored, its footer
// primed, its naming published, its serving claimed and its recorded
// conversation revived. EVERY WORKSPACE IS ADMITTED HERE, whatever registered
// its row (a worktree's announcement, a chat thread's creation), so no kind of
// workspace can be served with a step missing. CREATED says the row was
// minted by this registration.
//
// Every failure is recorded here, once; the caller wraps it.
func (v *verbs) admit(ctx context.Context, log dlog.Logger, record workspacestate.Workspace, created bool) error {
	// THE RESOLVERS ARE BOUND HERE. The footer, the topbar and the hold tray
	// each write their records to the workspace's own log sink and resolve
	// nothing themselves, so a frame for a workspace they were never told the
	// directory of is an invariant violation they report and cannot serve.
	// Registration is the one moment every workspace passes through.
	if err := v.bindResolvers(ctx, log, v.factsNow(nil), record); err != nil {
		return err
	}
	// THE FOOTER IS PRIMED HERE, as the topbar's naming is below. The footer
	// topic is PER-WORKSPACE and empty after a daemon restart rebuilds the
	// resolver, unlike the editor-global roster that a reconnecting subscriber
	// always replays; an idle session produces no fresh live edge to publish
	// a first view, so without this prime serveTopic and the adoption
	// Republish have nothing to hand a reconnecting client and the footer
	// stays blank. Registration is the reconnect edge every workspace passes
	// through (Emacs re-announces every workspace it holds), so priming here
	// keeps the topic current. Bind first: Prime writes to the workspace's own
	// log sink, which bindResolvers just resolved.
	if err := v.restoreAwaiting(ctx, log, record); err != nil {
		return err
	}
	v.deps.Footer.Prime(record.ID)
	standings, err := v.readProductionStandings(ctx)
	if err != nil {
		log.Error(opRegister, "could not read the repositories' production standings for the workspace's topbar", dlog.WithCause(dlog.Context{dlog.KeyWorkspaceID: string(record.ID)}, err))
		return err
	}
	if err := v.publishNaming(ctx, log, v.factsNow(standings), record); err != nil {
		return err
	}
	// THIS DAEMON SERVES IT from here. The claim is what a handover hands
	// over, and what tells a joining successor which workspaces are still the
	// incumbent's; a workspace nobody claimed is transferred by nobody. A
	// closed workspace is served by nobody (MarkFinished releases the claim), so
	// one born closed claims nothing. A workspace handed to the successor
	// never reaches here: registerRow refused it (refuseHandedAway).
	//
	// ONE AN OLDER DAEMON STILL SERVES IS NOT CLAIMED. Emacs announces every
	// workspace it holds to the daemon it links to, which is the successor
	// while the outgoing daemon still serves the ones busy there; an
	// unconditional claim took the serving row from under it, so calls for a
	// workspace it was driving were answered here. The older daemon moves the
	// workspace here once it is free, and this one claims it then.
	if !record.Finished {
		elder, err := v.deps.Sessions.ServedByElder(ctx, record.ID)
		if err != nil {
			log.Error(opRegister, "could not read whether an older daemon still serves the workspace; its serving is not claimed", dlog.WithCause(dlog.Context{
				dlog.KeyWorkspaceID: string(record.ID), "instance": string(v.deps.Instance),
			}, err))
			return fmt.Errorf("claim serving: elder standing: %w", err)
		}
		if elder != "" {
			log.Info(opRegister, "an older daemon still serves the workspace; its serving stays that daemon's until it moves here", dlog.Context{
				dlog.KeyWorkspaceID: string(record.ID), "elder": string(elder),
			})
			return nil
		}
		err = v.deps.DB.ClaimServing(ctx, record.ID, v.deps.Instance)
		if errors.Is(err, workspacestate.ErrFinished) {
			// IT FINISHED SINCE THE RECORD WAS READ, so it is registered as
			// one born closed is, and served by nobody.
			log.Info(opRegister, "the workspace finished while it was registered; its serving is not claimed", dlog.Context{
				dlog.KeyWorkspaceID: string(record.ID), "instance": string(v.deps.Instance), "cause": err.Error(),
			})
			return nil
		}
		if err != nil {
			log.Error(opRegister, "could not claim the workspace's serving ownership", dlog.Context{
				dlog.KeyWorkspaceID: string(record.ID), "instance": string(v.deps.Instance), "cause": err.Error(),
			})
			return fmt.Errorf("claim serving: %w", err)
		}
		// THE HOLD FOLLOWS THE ROW: one left by the daemon that served it before
		// would hold every prompt, and a registration starts no session that
		// would find it.
		v.deps.Ownership.ServingClaimed(ctx, record.ID)
	}

	return nil
}

// refuseHandedAway refuses the registration of HELD, the row the announced
// directory already is, when this daemon has handed it to its successor. A
// standing that cannot be read fails the registration, recorded at ERROR: a
// registration that went ahead on it could claim back a workspace the
// successor serves.
func (v *verbs) refuseHandedAway(ctx context.Context, log dlog.Logger, held workspacestate.Workspace) error {
	standing, err := v.deps.Ownership.Standing(ctx, held.ID)
	if err != nil {
		log.Error(opRegister, "could not read whether the workspace was handed to a successor; nothing is registered", dlog.Context{
			dlog.KeyWorkspaceID: string(held.ID), "cause": err.Error(),
		})
		return fmt.Errorf("register %q: serving standing: %w", held.Dir, err)
	}
	if standing != StandingTransferringAway {
		return nil
	}
	// THE RPC IS THE CALLER'S TO NAME, as for not_a_worktree.
	return refuse(log, "", ArmTransferringAway,
		fmt.Sprintf("workspace %q has been handed to a successor daemon, where it registers", held.ID), false)
}

// repositoryOfWorktree answers the main worktree of the repository the
// normalized worktree dir belongs to, read off git. CLAIMED is the repository
// the caller believes it is registering into, or "" when it does not say; a
// claim git disagrees with is an invariant violation, recorded at ERROR and
// answered as ErrRepositoryMismatch.
//
// Every failure is recorded here, once, as registerAdmitted's are.
func (v *verbs) repositoryOfWorktree(ctx context.Context, log dlog.Logger, normalized, claimed string) (string, error) {
	main, err := v.deps.Git.MainWorktree(ctx, normalized)
	if err != nil {
		log.Error(opRegister, "could not resolve the repository's main worktree", dlog.Context{"cause": err.Error()})
		return "", fmt.Errorf("register %q: repository main worktree: %w", normalized, err)
	}
	if main, err = normalizeDir(main); err != nil {
		log.Error(opRegister, "git's main worktree cannot be normalized", dlog.Context{"cause": err.Error()})
		return "", fmt.Errorf("register %q: repository main worktree: %w", normalized, err)
	}
	if claimed == "" {
		log.Debug(opRegister, "derived the repository from git", dlog.Context{"repo_dir": main})
		return main, nil
	}
	want, err := normalizeDir(claimed)
	if err != nil {
		log.Error(opRegister, "the repository directory cannot be normalized", dlog.Context{"repo_dir": claimed, "cause": err.Error()})
		return "", fmt.Errorf("register %q: repository %q: %w", normalized, claimed, err)
	}
	if want != main {
		log.Error(opRegister, "the worktree belongs to a different repository than the one it was registered into", dlog.Context{
			"claimed_repo_dir":    want,
			"git_repo_dir":        main,
			"invariant_violation": "a workspace's repository is the repository its worktree belongs to",
		})
		return "", fmt.Errorf("register %q into %q: git says it belongs to %q: %w", normalized, want, main, ErrRepositoryMismatch)
	}
	log.Debug(opRegister, "git confirmed the repository the worktree is registered into", dlog.Context{"repo_dir": main})
	return main, nil
}

// ErrRepositoryMismatch is a registration naming a repository its worktree
// does not belong to (repositoryOfWorktree).
var ErrRepositoryMismatch = errors.New("the worktree does not belong to the named repository")

// ensureMainWorktree registers the repository's main worktree at repoDir as
// its OPEN lead, never closed (owner ruling, 2026-12-05: a repository's lead
// is never backlogged or closed), unless the registry already holds a workspace there
// (open or closed, which is left exactly as it stands). It answers whether it
// registered one, and publishes no roster: its caller does.
//
// It is how a repository is never known without its main worktree's
// workspace: every registration of a linked worktree runs it first, and so
// does the boot for every repository it inherits (EnsureMainWorktrees). The
// lookup and the registration are two steps, and the race between them is
// harmless: registration is idempotent by directory, and a registration of a
// row that appeared meanwhile answers that row untouched.
func (v *verbs) ensureMainWorktree(ctx context.Context, log dlog.Logger, repoDir, defaultBranch string) (bool, error) {
	_, err := v.deps.DB.WorkspaceByDir(ctx, repoDir)
	switch {
	case err == nil:
		log.Debug(opRegister, "the repository's main worktree is already a registered workspace", dlog.Context{"repo_dir": repoDir})
		return false, nil
	case !errors.Is(err, state.ErrNotFound):
		log.Error(opRegister, "could not look up the repository's main-worktree workspace", dlog.Context{"repo_dir": repoDir, "cause": err.Error()})
		return false, fmt.Errorf("ensure the main worktree %q: %w", repoDir, err)
	}
	// registerAdmitted recorded any failure itself (at ERROR, or a refusal at
	// INFO), so it is wrapped and not recorded again.
	main, _, err := v.registerAdmitted(ctx, repoDir, workspacestate.RegisterFacts{
		RepoDir:       repoDir,
		DefaultBranch: defaultBranch,
	})
	if err != nil {
		return true, fmt.Errorf("ensure the main worktree %q: %w", repoDir, err)
	}
	log.Info(opRegister, "registered the repository's main worktree as its open lead", dlog.Context{
		"repo_dir": repoDir, dlog.KeyWorkspaceID: string(main.ID),
	})
	return true, nil
}

// EnsureMainWorktrees registers, as its open lead, the main worktree of every
// repository the registry holds without one. It is the boot's half of the
// main-worktree guarantee: a registry written before the guarantee existed
// holds repositories whose main worktree was never registered, and this is
// the one place they are brought under it.
//
// A REPOSITORY WHOSE DIRECTORY IS GONE is passed over: it is no place to
// register anything, and retiring it is the boot's own step. A stat that does
// not say "not exist" is never read as gone.
func (v *verbs) EnsureMainWorktrees(ctx context.Context) error {
	global := v.deps.Log.Global()
	repositories, err := v.deps.DB.ListRepositories(ctx)
	if err != nil {
		global.Error(opRegister, "could not list the repositories to ensure their main worktrees", dlog.Context{"cause": err.Error()})
		return fmt.Errorf("ensure the main worktrees: list the repositories: %w", err)
	}
	ensured := 0
	for _, repo := range repositories {
		if _, err := os.Stat(repo.Dir); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				global.Debug(opRegister, "the repository's directory is gone; its main worktree is not ensured", dlog.Context{
					"repository": string(repo.ID), "dir": repo.Dir,
				})
				continue
			}
			global.Error(opRegister, "could not stat the repository's directory to ensure its main worktree", dlog.Context{
				"repository": string(repo.ID), "dir": repo.Dir, "cause": err.Error(),
			})
			return fmt.Errorf("ensure the main worktrees: stat %q: %w", repo.Dir, err)
		}
		registered, err := v.ensureMainWorktree(ctx, global, repo.Dir, repo.DefaultBranch)
		if err != nil {
			return fmt.Errorf("ensure the main worktrees: %w", err)
		}
		if registered {
			ensured++
		}
		renamed, err := v.nameMainWorktree(ctx, global, repo)
		if err != nil {
			return fmt.Errorf("ensure the main worktrees: %w", err)
		}
		if renamed {
			ensured++
		}
	}
	// ONE ROSTER for every main worktree the walk registered, and none when it
	// registered nothing.
	if ensured > 0 {
		v.republishRegistry(ctx, global, opRegister)
	}
	global.Debug(opRegister, "every repository's main worktree is a registered workspace", dlog.Context{
		"repositories": len(repositories), "registered": ensured,
	})
	return nil
}

// nameMainWorktree gives REPO's main worktree workspace its rule name
// (workspacestate.MainWorkspaceName) when it holds another, and answers whether it
// renamed it. It is how a main workspace registered before the rule is brought
// under it. The name is written directly: the rule's name is not one a user
// may supply, so the supplied-name check (SetName) would refuse it. A name
// another workspace already holds is a defect and fails the boot.
func (v *verbs) nameMainWorktree(ctx context.Context, log dlog.Logger, repo workspacestate.Repository) (bool, error) {
	main, err := v.deps.DB.WorkspaceByDir(ctx, repo.Dir)
	if err != nil {
		log.Error(opRegister, "could not read the repository's main-worktree workspace to name it", dlog.Context{
			"repository": string(repo.ID), "dir": repo.Dir, "cause": err.Error(),
		})
		return false, fmt.Errorf("name the main worktree %q: %w", repo.Dir, err)
	}
	name := workspacestate.MainWorkspaceName(repo.Name)
	if main.Name == name {
		return false, nil
	}
	fields := dlog.Context{dlog.KeyWorkspaceID: string(main.ID), "name": name, "previous": main.Name, "repo_dir": repo.Dir}
	v.names.mu.Lock()
	defer v.names.mu.Unlock()
	held, err := v.holdersLocked(ctx)
	if err != nil {
		log.Error(opRegister, "could not read the names already taken; the main workspace is not renamed", dlog.WithCause(fields, err))
		return false, fmt.Errorf("name the main worktree %q: %w", repo.Dir, err)
	}
	if holder, taken := held[name]; taken && holder.Workspace != main.ID {
		err := fmt.Errorf("the name %q is already held by workspace %s", name, holder.Workspace)
		log.Error(opRegister, "the main workspace's rule name is already taken", dlog.WithCause(fields, err))
		return false, fmt.Errorf("name the main worktree %q: %w", repo.Dir, err)
	}
	if err := v.deps.DB.SetName(ctx, main.ID, name); err != nil {
		log.Error(opRegister, "could not record the main workspace's rule name", dlog.WithCause(fields, err))
		return false, fmt.Errorf("name the main worktree %q: %w", repo.Dir, err)
	}
	log.Info(opRegister, "renamed the repository's main workspace to its rule name", fields)
	v.deps.Feed.SetWorkspaceName(main.ID, name)
	return true, nil
}

// reviveRecordedConversation brings a KNOWN workspace's recorded conversation
// back up when Emacs announces it again.
//
// bindResolvers binds one workspace's directory on every resolver that needs
// telling, and its pull request target on the feed (bindPullTarget), before
// anything is drawn for it. A failure is the caller's, never absorbed: a
// resolver that does not know where a workspace is cannot serve its views at
// all.
func (v *verbs) bindResolvers(ctx context.Context, log dlog.Logger, facts viewFacts, record workspacestate.Workspace) error {
	id, dir := record.ID, record.Dir
	leave := facts.enter("workspace_dirs")
	binds := []struct {
		name string
		bind func(ids.WorkspaceID, string) error
	}{
		{"footer", v.deps.Footer.SetWorkspaceDir},
		{"topbar", v.deps.Topbar.SetWorkspaceDir},
	}
	for _, b := range binds {
		if err := b.bind(id, dir); err != nil {
			log.Error(opRegister, "a resolver could not be bound to the workspace's directory", dlog.Context{
				"resolver": b.name, dlog.KeyWorkspaceID: string(id), "cause": err.Error(),
			})
			return fmt.Errorf("bind the %s resolver to %q: %w", b.name, dir, err)
		}
	}
	leave()
	// THE FEED'S FIRST WORD OF A WORKSPACE is its pull request target, so what
	// the feed reads to open it is timed here too.
	leave = facts.enter("pull_target")
	err := v.bindPullTarget(ctx, log, facts, record)
	leave()
	if err != nil {
		return err
	}
	log.Debug(opRegister, "bound the workspace's directory on every resolver that needs it", dlog.Context{
		dlog.KeyWorkspaceID: string(id),
	})
	return nil
}

// bringUpViews binds RECORD's directory on every resolver (bindResolvers) and
// then publishes its topbar naming (publishNaming): the two every workspace
// needs before anything is drawn for it, in the order the naming needs, since
// it writes to the sinks the binding resolves. Both record their own failures,
// so the caller only propagates one.
//
// FACTS are what the views state, and where the caller's pass reads each from.
func (v *verbs) bringUpViews(ctx context.Context, log dlog.Logger, facts viewFacts, record workspacestate.Workspace) error {
	if err := v.bindResolvers(ctx, log, facts, record); err != nil {
		return err
	}
	if err := v.publishNaming(ctx, log, facts, record); err != nil {
		return fmt.Errorf("publish the naming of %q: %w", record.ID, err)
	}
	v.restoreDisabled(record)
	return nil
}

// bringUpViewsAlone is bringUpViews for a pass that brings up ONE
// workspace, reading the production standings it names it with. A thread
// names no production checks (publishNaming), so none are read for it.
func (v *verbs) bringUpViewsAlone(ctx context.Context, log dlog.Logger, record workspacestate.Workspace) error {
	var standings productionStandings
	if !record.IsThread() {
		read, err := v.readProductionStandings(ctx)
		if err != nil {
			log.Error(opRegister, "could not read the repositories' production standings for the workspace's topbar", dlog.WithCause(dlog.Context{dlog.KeyWorkspaceID: string(record.ID)}, err))
			return err
		}
		standings = read
	}
	return v.bringUpViews(ctx, log, v.factsNow(standings), record)
}

// holdRow reads the row of ID and keeps it standing until RELEASE: no forget or
// purge deletes it meanwhile (verbs.rowDeletions), so views brought up from it
// read every other row of the workspace. FOUND is false, holding nothing, when
// the workspace was forgotten before the read; a failed read holds nothing
// either, and is the caller's to record.
//
// A bring-up that held nothing met a forget halfway: a lead whose worktree was
// just made was deleted with its repository between two of its reads, and the
// second was recorded as an ERROR (2026-12-26).
func (v *verbs) holdRow(ctx context.Context, id ids.WorkspaceID) (record workspacestate.Workspace, release func(), found bool, err error) {
	v.rowDeletions.RLock()
	record, err = v.deps.DB.Workspace(ctx, id)
	if err == nil {
		return record, v.rowDeletions.RUnlock, true, nil
	}
	v.rowDeletions.RUnlock()
	if errors.Is(err, state.ErrNotFound) {
		v.deps.Log.Global().Info(opRegister, "the workspace was forgotten before its views were brought up; there is nothing to draw", dlog.Context{dlog.KeyWorkspaceID: string(id)})
		return workspacestate.Workspace{}, nil, false, nil
	}
	return workspacestate.Workspace{}, nil, false, err
}

// deleteRows runs DELETION, the store's deletion of workspace rows, once no
// views are being brought up from any row (holdRow).
func deleteRows[R any](v *verbs, deletion func() (R, error)) (R, error) {
	v.rowDeletions.Lock()
	defer v.rowDeletions.Unlock()
	return deletion()
}

// BringUpMadeLead implements Verbs. The row is read again, so the views state
// the lead as it stands once its worktree is settled, and it is held until they
// are installed (holdRow). A lead forgotten meanwhile has no views to bring up.
func (v *verbs) BringUpMadeLead(ctx context.Context, id ids.WorkspaceID) error {
	record, release, found, err := v.holdRow(ctx, id)
	if err != nil {
		v.deps.Log.Global().Error(opRegister, "could not read the lead whose worktree was just made; its topbar is not drawn", dlog.WithCause(dlog.Context{dlog.KeyWorkspaceID: string(id)}, err))
		return fmt.Errorf("bring up the made lead %q: %w", id, err)
	}
	if !found {
		return nil
	}
	defer release()
	log := v.deps.Log.WorkspaceOrCentral(record.Dir).With(dlog.Context{dlog.KeyWorkspaceID: string(id)})
	if err := v.bringUpViewsAlone(ctx, log, record); err != nil {
		return fmt.Errorf("bring up the made lead %q: %w", id, err)
	}
	log.Info(opRegister, "brought up the views of a space's lead whose worktree was just made", dlog.Context{"dir": record.Dir, "leads": string(record.Leads)})
	return nil
}

// topbarName is the name the topbar draws for RECORD: a repository's lead and
// its merge queue's lead, and a subsection's or the one-shots space's lead are
// shown under workspacestate.LeadDisplayName, every other workspace under its own name. The failure is recorded here, at ERROR.
func (v *verbs) topbarName(ctx context.Context, log dlog.Logger, facts viewFacts, record workspacestate.Workspace) (string, error) {
	if record.Leads == workspacestate.LeadsNothing {
		return record.Name, nil
	}
	repos, err := facts.repositories(ctx)
	if err != nil {
		log.Error(opRegister, "could not read the repositories for the lead's topbar name", dlog.WithCause(dlog.Context{dlog.KeyWorkspaceID: string(record.ID)}, err))
		return "", fmt.Errorf("read the repositories for %q's topbar name: %w", record.ID, err)
	}
	repo, found := workspacestate.RepositoryWithID(repos, record.Repo)
	if !found {
		log.Error(opRegister, "the lead's repository is not registered, so its topbar name has no repository name", dlog.Context{dlog.KeyWorkspaceID: string(record.ID), "repo": string(record.Repo)})
		return "", fmt.Errorf("workspace %q's repository %q is not registered", record.ID, record.Repo)
	}
	return workspacestate.LeadDisplayName(record, repo.Name), nil
}

// publishNaming installs the topbar's naming and account lines: both are
// DAEMON facts (the registry's name and branch, the repo-under-root account
// rule) and no vendor frame carries either, so nothing else can state them.
// It then restores the workspace's persisted links and summary, which
// outranks the name in the title.
// Until they are installed the topbar is not complete and publishes NO view at
// all, so this is part of registration rather than of a session's bring-up.
//
// EVERY FAILURE IS RECORDED HERE, at ERROR, before it is returned, so its
// callers propagate it and never record it again.
func (v *verbs) publishNaming(ctx context.Context, log dlog.Logger, facts viewFacts, record workspacestate.Workspace) error {
	configDir, err := v.accountRootIn(ctx, facts, record)
	if err != nil {
		log.Error(opRegister, "could not read the workspace's account root for its topbar", dlog.WithCause(dlog.Context{dlog.KeyWorkspaceID: string(record.ID)}, err))
		return err
	}
	if err := v.publishAccount(ctx, log, facts, record, configDir); err != nil {
		return err
	}
	v.publishEffortSettings(log, facts, record, configDir)
	// THE REMOTE-CONTROL MODE RIDES THE NAMING, so the strip that the naming
	// completes already draws its chip (topbar remotecontrol.go).
	remote, err := facts.remoteControl(ctx, record.ID)
	if err != nil {
		log.Error(opRegister, "could not read the workspace's remote-control mode for its topbar", dlog.WithCause(dlog.Context{dlog.KeyWorkspaceID: string(record.ID)}, err))
		return fmt.Errorf("read the remote-control mode of %q: %w", record.ID, err)
	}
	// THE QUEUE-BYPASS CHIP RIDES THE NAMING TOO, for the same reason.
	bypass, err := v.queueBypassChipOf(ctx, facts, record, configDir)
	if err != nil {
		log.Error(opRegister, "could not read the workspace's queue bypass standing for its topbar", dlog.WithCause(dlog.Context{dlog.KeyWorkspaceID: string(record.ID)}, err))
		return err
	}
	// THE PRODUCTION-CHECKS CHIP RIDES THE NAMING TOO, for the same reason. A
	// thread lives in the zettel home, which is no git repository and checks
	// no production, so it draws no chip.
	var production viewapi.ProductionChecks
	if !record.IsThread() {
		production, err = v.productionChecksOf(ctx, facts, record.Repo)
		if err != nil {
			log.Error(opRegister, "could not read the workspace's repository's production-check standing for its topbar", dlog.WithCause(dlog.Context{dlog.KeyWorkspaceID: string(record.ID)}, err))
			return err
		}
	}
	title, err := v.topbarName(ctx, log, facts, record)
	if err != nil {
		return err
	}
	leave := facts.enter("draw_naming")
	v.deps.Topbar.SetNaming(record.ID, viewapi.TopbarNaming{
		Name:             title,
		NamePrefix:       nameprefix.Of(record),
		ConfigDir:        configDir,
		RemoteControl:    remote.On,
		Disabled:         record.Disabled(),
		QueueBypass:      bypass,
		ProductionChecks: production,
	})
	leave()
	// THE LINKS ARE DURABLE, so a restarted daemon's title opens the same
	// links the workspace had.
	links, err := facts.links(ctx, record.ID)
	if err != nil {
		log.Error(opRegister, "could not read the workspace's links for its title", dlog.WithCause(dlog.Context{dlog.KeyWorkspaceID: string(record.ID)}, err))
		return fmt.Errorf("read the links of %q: %w", record.ID, err)
	}
	leave = facts.enter("draw_links")
	v.publishLinks(record.ID, links)
	leave()
	log.Debug(opRegister, "installed the topbar's naming and account lines", dlog.Context{
		dlog.KeyWorkspaceID: string(record.ID), "config_dir": configDir,
	})
	if err := facts.drawSummary(ctx, record.ID); err != nil {
		return fmt.Errorf("restore the summary of %q: %w", record.ID, err)
	}
	return nil
}

// accountRoot answers the root this workspace's session spends as right now:
// the reader's choice, then the root the session is filed under, then the path
// routing. It is what the topbar's account cell reports and what the session
// line names.
func (v *verbs) accountRoot(ctx context.Context, record workspacestate.Workspace) (string, error) {
	return v.accountRootIn(ctx, v.factsNow(nil), record)
}

// accountRootIn is accountRoot reading the session record from FACTS.
func (v *verbs) accountRootIn(ctx context.Context, facts viewFacts, record workspacestate.Workspace) (string, error) {
	session, err := facts.session(ctx, record.ID)
	if err != nil {
		return "", err
	}
	return spawnRootFor(v.deps.Accounts, record.Dir, session), nil
}

// publishAccount installs the topbar's account cell: the root in force, and
// EVERY root the daemon knows as an option beside it, with that one marked.
//
// THE WHOLE ROSTER, ALWAYS. The cell's click is a dropdown of the login
// options (owner ruling, 2026-09-13), so the options are what makes the click
// mean anything — a cell published without them is the empty reveal the ruling
// was about.
func (v *verbs) publishAccount(ctx context.Context, log dlog.Logger, facts viewFacts, record workspacestate.Workspace, configDir string) error {
	roster, err := facts.roster(ctx)
	if err != nil {
		log.Error(opRegister, "the account roster could not be read", dlog.Context{"cause": err.Error()})
		return fmt.Errorf("read the account roster: %w", err)
	}
	current, known := findAccount(roster, configDir)
	if !known {
		// A root the roster does not hold is still the root this session
		// spends from, so it is READ on its own rather than dropped: the cell
		// must never draw an account the workspace is not actually running as.
		current, err = facts.accountAt(ctx, configDir)
		if err != nil {
			log.Error(opRegister, "the account root could not be read", dlog.Context{
				"config_dir": configDir, "cause": err.Error(),
			})
			return fmt.Errorf("read the account root %q: %w", configDir, err)
		}
	}
	options := make([]viewapi.TopbarAccountOption, 0, len(roster))
	for _, acct := range roster {
		options = append(options, viewapi.TopbarAccountOption{
			ConfigDir: acct.ConfigDir, Email: acct.Email, Current: acct.ConfigDir == configDir,
		})
	}
	// An EMPTY email is the logged-out arm, which the topbar draws as a
	// warning rather than a blank label: it is an answer, never a gap.
	defaultModel, err := facts.defaultModel(ctx, configDir)
	if err != nil {
		log.Error(opRegister, "the login's default model could not be read", dlog.Context{
			"config_dir": configDir, "cause": err.Error(),
		})
		return err
	}
	defer facts.enter("draw_account")()
	v.deps.Topbar.SetAccount(record.ID, viewapi.TopbarAccount{
		Email: current.Email, Options: options, ConfigDir: configDir, DefaultModel: defaultModel,
	})
	// THE SAME ACCOUNT, for the feed's failed-turn markers to name.
	v.deps.Feed.SetAccount(record.ID, current.Email)
	// THE SAME ROOT, for the footer's usage line: the usage is the ACCOUNT'S,
	// so every workspace on one root draws the figures any of them learns.
	v.deps.Footer.SetAccount(record.ID, configDir)
	log.Debug(opRegister, "installed the topbar's account cell", dlog.Context{
		dlog.KeyWorkspaceID: string(record.ID), "config_dir": configDir,
		"logged_in": current.LoggedIn, "options": len(options),
	})
	return nil
}

// findAccount picks one root out of the roster.
func findAccount(roster []account.Account, configDir string) (account.Account, bool) {
	for _, acct := range roster {
		if acct.ConfigDir == configDir {
			return acct, true
		}
	}
	return account.Account{}, false
}

// BindViews binds every registered workspace whose directory exists, before
// the boot reconciliation publishes anything for it.
//
// IT WRITES NOTHING, so a joining successor's read-only handle can run it: a
// workspace whose directory is gone is passed over here, and closing its row is
// left to the boot's own missing-directory step (or PublishOpeningViews, for a
// successor). A stat that does not say "not exist" is never read as gone.
//
// WHAT IT BOUND IS REMEMBERED for the opening walk that ends the start, which
// binds none of it again (startBindings).
func (v *verbs) BindViews(ctx context.Context) error {
	global := v.deps.Log.Global()
	steps := startsteps.From(ctx)
	defer steps.Enter("bind_views")()
	facts := v.factsOfWalk(steps, nil)
	leave := steps.Enter("workspaces")
	workspaces, err := v.deps.DB.ListWorkspaces(ctx)
	leave()
	if err != nil {
		global.Error(opRegister, "could not list the workspaces to bind their views", dlog.Context{"cause": err.Error()})
		return fmt.Errorf("bind the views: list the workspaces: %w", err)
	}
	bindings := newStartBindings()
	bound := 0
	var gone []ids.WorkspaceID
	for _, ws := range workspaces {
		leave := steps.Enter("stat")
		_, err := os.Stat(ws.Dir)
		leave()
		if errors.Is(err, fs.ErrNotExist) {
			global.Debug(opRegister, "the workspace's directory is gone; its views are not bound", dlog.Context{
				dlog.KeyWorkspaceID: string(ws.ID), "dir": ws.Dir,
			})
			gone = append(gone, ws.ID)
			continue
		}
		if err := v.bindResolvers(ctx, global, facts, ws); err != nil {
			return fmt.Errorf("bind the views: %w", err)
		}
		bindings.remember(ctx, facts, ws)
		bound++
	}
	// THE ROW OF A GONE DIRECTORY IS STILL DRAWN (a finished workspace, its
	// worktree removed), and the row's detail states its summary.
	leave = steps.Enter("summaries")
	stored, err := v.deps.Summaries.StoredOf(ctx, gone)
	leave()
	if err != nil {
		return fmt.Errorf("bind the views: restore the summaries of the workspaces whose directory is gone: %w", err)
	}
	leave = steps.Enter("draw_summaries")
	for _, id := range gone {
		v.deps.Summaries.Draw(id, wssummary.Stored{}, stored[id])
	}
	leave()
	v.startBound = bindings
	global.Debug(opRegister, "bound every registered workspace's views before the boot reconciliation", dlog.Context{
		"workspaces": len(workspaces), "bound": bound,
	})
	return nil
}

// PublishRegistry publishes the roster's durable half once, from what the
// registry holds right now.
//
// It exists because the roster is EDITOR-GLOBAL and is otherwise published
// only as a side effect of a verb: a daemon that has just booted and has been
// asked for nothing yet would leave `WatchWorkspaceRoster` with no value to
// deliver, and the first client would wait for a workspace to change before it
// saw the roster at all — including the EMPTY roster, which is a roster.
//
// ITS WALK HOLDS NO LOCK, AND ITS INSTALL IS EVERY OTHER'S (installRegistry).
// The walk can restore a missing worktree (SettleMissingDirectory, a git
// `worktree add`), and a select made meanwhile used to wait for the restore
// behind the selection lock. The roster it installs is read after the walk,
// so it carries every row the walk settled, and installRegistry never
// installs a read a select overtook.
//
// EACH WORKSPACE'S OWN ROWS ARE READ AS THE WALK REACHES IT, because a daemon
// that serves is writing them: a merge that landed calls this. The start, which
// serves nothing yet, publishes through PublishOpeningViews instead.
func (v *verbs) PublishRegistry(ctx context.Context) error {
	return v.publishWalkedRoster(ctx, nil, func(_ []workspacestate.Workspace, standings productionStandings) (rosterWalk, error) {
		return servingWalk{v: v, facts: v.factsOfWalk(nil, standings)}, nil
	})
}

// rosterWalk brings up the views of every workspace whose directory stands, for
// publishWalkedRoster: what differs between a walk of the start and one of a
// daemon that serves.
type rosterWalk interface {
	// bringUp brings one workspace's views up.
	bringUp(ctx context.Context, log dlog.Logger, ws workspacestate.Workspace) error
	// finish ends the walk, before the roster is installed.
	finish(ctx context.Context, log dlog.Logger) error
}

// servingWalk is PublishRegistry's rosterWalk.
type servingWalk struct {
	v     *verbs
	facts walkFacts
}

// bringUp brings WS's views up from its row as it stands now, held until they
// are installed (holdRow): a daemon that serves can forget a workspace the walk
// has not reached yet, and that one is passed over.
func (w servingWalk) bringUp(ctx context.Context, log dlog.Logger, ws workspacestate.Workspace) error {
	record, release, found, err := w.v.holdRow(ctx, ws.ID)
	if err != nil {
		log.Error(opRegister, "could not read the workspace again to bring its views up", dlog.WithCause(dlog.Context{dlog.KeyWorkspaceID: string(ws.ID)}, err))
		return fmt.Errorf("read %q to bring its views up: %w", ws.ID, err)
	}
	if !found {
		return nil
	}
	defer release()
	return w.v.bringUpViews(ctx, log, w.facts, record)
}

func (servingWalk) finish(context.Context, dlog.Logger) error { return nil }

// publishWalkedRoster is PublishRegistry over the walk BEGIN answers for the
// roster's members and the repositories' production standings, timed by STEPS
// when the start runs it.
func (v *verbs) publishWalkedRoster(ctx context.Context, steps *startsteps.Recorder, begin func([]workspacestate.Workspace, productionStandings) (rosterWalk, error)) error {
	log := v.deps.Log.Global()
	leave := steps.Enter("arrangement")
	arrangement, err := v.deps.DB.ReadArrangement(ctx)
	leave()
	if err != nil {
		log.Error(opRegister, "could not read the workspaces, repositories and subsections for the opening roster", dlog.Context{"cause": err.Error()})
		return fmt.Errorf("publish the opening roster: read the arrangement: %w", err)
	}
	// A SPACE'S LEAD IS BROUGHT UP AS EVERY MEMBER IS. The arrangement reads the
	// leads of the subsections and the one-shots apart from its members
	// (viewstate.Arrangement.SpaceLeads), and a walk of the members alone left
	// every lead with no session of its own with no topbar at all: its strip
	// waited for a naming and an account nothing else states (2026-12-26).
	workspaces := arrangement.RosterWorkspaces()
	// THE PRODUCTION STANDINGS ARE READ ONCE FOR THE WHOLE WALK: each
	// repository's is the same for every workspace of it.
	leave = steps.Enter("production_standings")
	standings, err := v.readProductionStandings(ctx)
	leave()
	if err != nil {
		log.Error(opRegister, "could not read the repositories' production standings for the opening roster", dlog.Context{"cause": err.Error()})
		return fmt.Errorf("publish the opening roster: %w", err)
	}
	// Every workspace the registry already holds is bound too: a daemon that
	// has just restarted did not run Register for the rows it inherited, and
	// an unbound resolver cannot serve their views.
	walk, err := begin(workspaces, standings)
	if err != nil {
		return fmt.Errorf("publish the opening roster: %w", err)
	}
	for i := range workspaces {
		ws := &workspaces[i]
		// A gone directory is settled, and binds nothing (settleGoneDirectory).
		leave := steps.Enter("directories")
		present, err := v.settleGoneDirectory(ctx, *ws)
		leave()
		if err != nil {
			return fmt.Errorf("publish the opening roster: %w", err)
		}
		if !present {
			continue
		}
		if err := walk.bringUp(ctx, log, *ws); err != nil {
			return fmt.Errorf("publish the opening roster: %w", err)
		}
	}
	if err := walk.finish(ctx, log); err != nil {
		return fmt.Errorf("publish the opening roster: %w", err)
	}
	defer steps.Enter("install_roster")()
	reg, err := v.installRegistry(ctx, log, opRegister, v.deps.Sidebar.SetRegistry)
	if err != nil {
		return fmt.Errorf("publish the opening roster: %w", err)
	}
	log.Debug(opRegister, "published the opening roster", dlog.Context{
		"workspaces": len(reg.Workspaces), "repositories": len(reg.Repositories), "tasks": len(reg.Tasks),
		"sessions": len(reg.Sessions),
	})
	return nil
}

// settleGoneDirectory settles WS's directory for the roster's publish walk,
// answering whether the directory stands, so its views may be bound.
//
// A WORKSPACE WHOSE WORKTREE IS GONE binds nothing: a merged or nuked
// workspace keeps its registry row (the roster draws it under
// recently_merged) while its directory has been removed, and its log sink
// lives inside that directory. It is an ordinary state, not a reason to
// refuse the whole roster -- and refusing it failed the BOOT of every daemon
// that inherited one, a handover's successor included.
//
// AND AN OPEN ONE IS SETTLED HERE, recreated or closed as
// SettleMissingDirectory rules. The boot reconciliation settles these rows
// (internal/boot/sequence.go closeMissingDirs), but a JOINING SUCCESSOR
// RECONCILES NOTHING -- it takes ownership workspace by workspace and never
// runs that step -- and a running daemon reaches no boot at all, so this
// walk, which publishes the roster, is what keeps either from handing Emacs
// a live row for a directory that is not there. An already-closed row is
// left alone, which is every merged and nuked one.
//
// A WORKSPACE THAT OWES ITS WORKTREE HAS NO DIRECTORY YET, and none is gone:
// its views are brought up once the owed-worktree service has made it
// (BringUpMadeLead).
func (v *verbs) settleGoneDirectory(ctx context.Context, ws workspacestate.Workspace) (bool, error) {
	if ws.WorktreeOwed() {
		return false, nil
	}
	_, statErr := os.Stat(ws.Dir)
	if !errors.Is(statErr, fs.ErrNotExist) {
		return true, nil
	}
	if !ws.Finished {
		restored, err := v.SettleMissingDirectory(ctx, opRegister, ws, statErr)
		if err != nil {
			return false, err
		}
		// A RECREATED WORKSPACE IS PUBLISHED OPEN: the restore bound its
		// views and published its naming. An unrestored one was closed in
		// WSM, which the roster installed after the walk reads.
		if restored {
			return false, nil
		}
	}
	v.deps.Log.Global().Debug(opRegister, "the workspace's directory is gone; its views are not bound", dlog.Context{
		dlog.KeyWorkspaceID: string(ws.ID), "dir": ws.Dir,
	})
	return false, nil
}
