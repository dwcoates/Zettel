package workspacestate

import (
	"errors"
	"fmt"

	"zettel/daemon/internal/ids"
)

// ErrFinished refuses an acquisition on a workspace that is finished, a lease
// or its serving row (ClaimServing). A finished workspace never serves again
// unless it is opened again, so nothing may occupy it: a lease a
// relaunch or a stand-down took on one would start a session for a
// workspace whose worktree is gone (2026-12-14 22:27:28,
// landed-record-gone-compaction: a build-stale bounce relaunched the shim of
// a workspace a finish was removing, and its vendor spawn failed with ENOENT
// on the backoff for 35 minutes).
var ErrFinished = errors.New("wsm: the workspace is finished")

// ErrRepositoryInUse refuses a repository retirement while one of its
// workspaces is open or still holds live state. Retiring it would delete
// records a user can still act on, so the repository is kept and the refusal
// names what kept it.
var ErrRepositoryInUse = errors.New("wsm: repository still has an open workspace or live state")

// RepositoryInUseError is ErrRepositoryInUse naming what kept the repository:
// Count rows of What, one of them Workspace's.
type RepositoryInUseError struct {
	Repo      ids.RepoID
	What      string
	Count     int
	Workspace ids.WorkspaceID
}

func (e *RepositoryInUseError) Error() string {
	return fmt.Sprintf("wsm: repository %s has %d %s, one of workspace %s: %v", e.Repo, e.Count, e.What, e.Workspace, ErrRepositoryInUse)
}

func (e *RepositoryInUseError) Unwrap() error { return ErrRepositoryInUse }

// ErrMainWorktreeUnregistered refuses a workspace registration that would mint
// its repository from a LINKED worktree. A repository is known exactly as long
// as its main worktree is a registered workspace, so the main worktree is
// registered first and is the only registration that mints the repository
// row; a mint from anywhere else is the invariant broken by the caller.
var ErrMainWorktreeUnregistered = errors.New("wsm: a repository is minted only by registering its main worktree")

// ErrMainWorktreeInUse refuses forgetting a repository's main-worktree
// workspace while other workspaces are still registered under the
// repository. The main worktree's workspace stands as long as the repository
// is known; forgetting it is forgetting the repository, which only the
// repository's last workspace can do.
var ErrMainWorktreeInUse = errors.New("wsm: the main worktree's workspace stands while other workspaces are registered under its repository")

// ErrMainWorkspaceOneShot refuses a one-shot mark on a repository's main
// workspace (the workspace on its main checkout, IsMainWorktree). A main
// workspace sits on the main branch, lands nothing itself and splits its work
// off into created workspaces, so it is NEVER a one-shot. The store refuses
// the mark wherever it is written (SetOneShot, PutCreationJob), so no path --
// the agent API's verb, a create, an internal setter -- can record one.
var ErrMainWorkspaceOneShot = errors.New("wsm: a repository's main workspace is never a one-shot")

// ErrMainWorkspaceNotSortable refuses an agent's placement that would move a
// repository's main workspace, or a family whose root it is (a placement
// moves a family whole). A main workspace sits where the user put it: the
// user arranges it by hand (a drag, the sidebar's menus), and no agent sorts
// it into a subsection.
var ErrMainWorkspaceNotSortable = errors.New("wsm: a repository's main workspace is never sorted by an agent; only the user arranges it")

// ErrNotFinished is returned when a purge is asked of a workspace that is open:
// only a finished workspace is purged (OwePurge).
var ErrNotFinished = errors.New("wsm: the workspace is not finished")

// ErrPurgeOwed is returned when a reopen is asked of a workspace whose purge
// has begun (Reopen): its transcripts and record are being deleted.
var ErrPurgeOwed = errors.New("wsm: the workspace is being purged")
