package linkstate

import (
	"zettel/daemon/internal/ids"
)

// This file is how a FOLLOWER LEARNS ITS FOLLOWED WORKSPACE'S PULL REQUESTS:
// a workspace that subscribes to another (SubscribeWorkspace) holds a
// reference link to each pull request the followed workspace owns, and the
// Watcher follows each one's merge for it (watcherstore/follows.go, the
// followed-workspace follow derived from `workspace_subscriptions` and
// `pull_request_owners`). It is told the merge, and the end every
// subscription is told, never the queue, the checks or the comments on the
// way there (owner request, 2026-11-24).
//
// THE LINK IS TAKEN IN THE WRITE THAT MAKES IT DUE, from either side: the
// subscription to the workspace taken while the workspace owns the pull
// request (SubscribeWorkspace), or the pull request stored as an owned link
// while the workspace is followed (SetWorkspaceLink). Both writes are one
// transaction each, so no ordering of the two can leave a follower without
// its link, and the Watcher's next reconcile follows the merge.
//
// A follower's own hold on the pull request is never changed: a link it
// already holds to the url keeps its label and ownership. A pull request the
// followed workspace's own follow already saw end is not linked, since its
// merge was already told or never comes.

// FollowedPullRequest is one pull request a follower was given a link to.
type FollowedPullRequest struct {
	Subscriber  ids.WorkspaceID
	PullRequest PullRequestKey
}
