package workspaceapi

import (
	"zettel/daemon/internal/state/workspacestate"
)

// RegisteredRepository is what RegisterRepository answers: the repository, and
// the MAIN-WORKTREE WORKSPACE registered under it.
//
// The two already-known bools are INDEPENDENT and neither implies the other. A
// repository minted by an earlier registration is already known while its
// workspace is too; a repository a registry written before the main-worktree
// guarantee holds is already known while its workspace is freshly minted.
type RegisteredRepository struct {
	// Repository is the repository's record, keyed by its main-worktree dir.
	Repository workspacestate.Repository
	// RepositoryAlreadyKnown reports that the registry already held the
	// repository, so nothing was minted for it.
	RepositoryAlreadyKnown bool
	// Workspace is the main worktree, registered as an open workspace through
	// the SAME registration RegisterWorkspace runs. Always set on success.
	Workspace workspacestate.Workspace
	// WorkspaceAlreadyKnown reports that the registry already held a workspace
	// for the main-worktree dir, so this call adopted it.
	WorkspaceAlreadyKnown bool
}
