package mergeapi

import (
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/linkstate"
)

// This file is the GITHUB MERGE QUEUE'S SHARE of the merge queue: a workspace
// whose owned pull request stands in its repository's GitHub merge queue is
// drawn as deploying, and in the sidebar's Merge Queue at the pull request's
// GitHub place. GitHub lands it, so nothing here runs a merge; the
// pull-request watcher (prwatch, deployments.go) tells the orchestrator every
// such pull request after each poll, and the orchestrator is the ONE place it
// meets the merges Zettel runs:
//
//   - the merge facts every surface reads are composed here (surfaceFacts):
//     a merge Zettel runs for the workspace wins, since it is what the
//     workspace's session is doing; otherwise the GitHub standing;
//   - the orchestrator's own facts (o.facts) stay the merges it runs, so its
//     admission, notices and composer gate never see a GitHub standing.
//
// The workspace's agent does nothing but own the pull request
// (wsm/pullrequestowner.go): its place and its status are the daemon's.

// GithubDeployment is one owned pull request standing in its GitHub merge
// queue.
type GithubDeployment struct {
	// Workspace owns the pull request.
	Workspace   ids.WorkspaceID
	PullRequest linkstate.PullRequestKey
	// Place is its 1-based place in the GitHub queue; Total the queue's
	// length, every pull request included.
	Place, Total int
	// QueuedAt is when the pull request joined the queue.
	QueuedAt time.Time
}
