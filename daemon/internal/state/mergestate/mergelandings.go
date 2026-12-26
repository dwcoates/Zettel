package mergestate

import (
	"errors"
	"slices"
	"time"

	"zettel/daemon/internal/ids"
)

// LandingPath is the way a landing reached the main branch.
type LandingPath string

// The landing paths.
const (
	// LandingThroughQueue is a merge the repository's merge queue ran and
	// landed: a workspace's finish, a one-shot's, an async merge.
	LandingThroughQueue LandingPath = "queue"
	// LandingQueueBypass is land-direct.sh run by the workspace holding the
	// repository's queue bypass mode.
	LandingQueueBypass LandingPath = "queue_bypass"
	// LandingMergeQueueLead is the merge queue lead's own fix, landed directly
	// by the daemon's remediation finish.
	LandingMergeQueueLead LandingPath = "deploy_mediator"
	// LandingDirect is land-direct.sh run by a caller holding neither role.
	LandingDirect LandingPath = "direct"
)

// LandingPaths is every landing path, the queue's first.
var LandingPaths = []LandingPath{LandingThroughQueue, LandingQueueBypass, LandingMergeQueueLead, LandingDirect}

// Valid reports whether p is one of LandingPaths.
func (p LandingPath) Valid() bool {
	return slices.Contains(LandingPaths, p)
}

// MergeLanding is one landing onto a repository's main branch.
type MergeLanding struct {
	// Repo is the queue key of the repository landed on.
	Repo RepoKey
	// Head is the main branch's commit once the landing was done.
	Head string
	// Path is the way it landed.
	Path LandingPath
	// Branch is the branch that landed.
	Branch string
	// Workspace and WorkspaceName are the workspace whose landing it was,
	// both empty for a direct landing no workspace asked for.
	Workspace     ids.WorkspaceID
	WorkspaceName string
	// LandedAt is when it landed.
	LandedAt time.Time
	// Duration is how long the merge took from its enqueue to its landing;
	// zero when not recorded (a landing before layout 226, or one the queue
	// did not make).
	Duration time.Duration
	// Version is the version tag the landing created, "" when it moved none
	// or was recorded before layout 226.
	Version string
	// JudgedAt is when how the landing's deploy ended was told to its
	// workspace's followers; zero while it has not been (TakeUnjudgedMergeLandings).
	JudgedAt time.Time
}

// ErrIncompleteLanding refuses a landing record missing what names it.
var ErrIncompleteLanding = errors.New("wsm: a landing names its repository, head, path, branch and instant")
