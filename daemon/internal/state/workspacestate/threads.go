package workspacestate

import (
	"errors"
	"time"
)

// A CHAT THREAD IS A KIND OF WORKSPACE (learn, docs/plans/knowledge-graph/PLAN.md).
// It reuses the whole session lifecycle a workspace has -- a shim, its turns,
// interrupt, rollback, hibernation, its name and summary -- and has nothing a
// repository gives a workspace: no worktree, no branch, no merge, no deploy.
//
// THE WORKSPACES TABLE REQUIRES A REPOSITORY for every row (repo_id NOT NULL,
// owner ruling 2026-09-13), and eighteen tables reference it, so a thread is
// not modeled by rebuilding that table: threads belong to ONE repository row
// of kind `zettel`, the zettel home (~/zettel/threads), which is a container of
// threads and never a git repository. Two triggers make the pairing
// structural: a thread's repository is the zettel home, and nothing else lives
// there. Every repository feature skips the zettel home by its kind, and every
// workspace feature that needs a branch skips a thread by its kind.

// WorkspaceKind is what a workspace is.
type WorkspaceKind string

const (
	// WorkspaceKindRepository is an agent workspace: a git worktree of a
	// registered repository.
	WorkspaceKindRepository WorkspaceKind = "repository"
	// WorkspaceKindThread is a learn chat thread, living in the zettel home.
	WorkspaceKindThread WorkspaceKind = "thread"
)

// RepositoryKind is what a repository row is.
type RepositoryKind string

const (
	// RepositoryKindGit is a git repository registered by its main worktree.
	RepositoryKindGit RepositoryKind = "git"
	// RepositoryKindZettel is the zettel home: the one container every thread
	// belongs to. It is not a git repository.
	RepositoryKindZettel RepositoryKind = "zettel"
)

// IsThread reports whether the workspace is a learn chat thread.
func (w Workspace) IsThread() bool { return w.Kind == WorkspaceKindThread }

// LastInteractedAt is when the user last interacted with the workspace: the
// latest of its selection, its activity and its creation. Opening a thread
// counts, so the sidebar's thread list and the Chat app's "most recent" read
// the same instant.
func (w Workspace) LastInteractedAt() time.Time {
	at := w.CreatedAt
	for _, t := range []*time.Time{w.LastSelectedAt, w.LastActivityAt} {
		if t != nil && t.After(at) {
			at = *t
		}
	}
	return at
}

// AskedAt is when a thread was last asked a question, or created when it has
// not been asked one yet: the Chats list's order, newest first.
func (w Workspace) AskedAt() time.Time {
	if w.LastAskedAt != nil && w.LastAskedAt.After(w.CreatedAt) {
		return *w.LastAskedAt
	}
	return w.CreatedAt
}

// IsZettelHome reports whether the repository is the zettel home.
func (r Repository) IsZettelHome() bool { return r.Kind == RepositoryKindZettel }

// ErrThreadNameTaken refuses a thread whose directory another workspace
// already holds.
var ErrThreadNameTaken = errors.New("wsm: a workspace already holds this thread's directory")
