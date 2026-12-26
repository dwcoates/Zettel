package linkstate

import (
	"fmt"

	"zettel/daemon/internal/ids"
)

// PullRequestOwnedElsewhereError refuses storing a pull request owned while
// another open workspace owns it.
type PullRequestOwnedElsewhereError struct {
	PullRequest PullRequestKey
	// Owner is the workspace that owns it, OwnerName its name.
	Owner     ids.WorkspaceID
	OwnerName string
}

func (e *PullRequestOwnedElsewhereError) Error() string {
	return fmt.Sprintf("wsm: %s is owned by workspace %s (%s)", e.PullRequest, e.OwnerName, e.Owner)
}

// PullRequestOwner is the workspace a pull request's canonical owned link
// belongs to (zettel.v1.FindPullRequestOwnerOwned).
type PullRequestOwner struct {
	Workspace ids.WorkspaceID
	// Closed is true when the owner is a closed workspace, which a click
	// reopens before selecting it.
	Closed bool
}
