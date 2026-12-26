package deploystate

import (
	"fmt"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
)

// DeployingStage is how far a deploying merge's deploy has come: which
// deploy carries it, and whether that deploy's check is owed. The stages
// only move forward.
type DeployingStage int

const (
	// DeployingLanded: no deploy has committed over the landing yet.
	DeployingLanded DeployingStage = iota
	// DeployingCovered: a deploy committed over the landing, and has not owed
	// its check.
	DeployingCovered
	// DeployingChecked: the deploy that covers the landing owes its check.
	DeployingChecked
)

// String names the stage in records.
func (s DeployingStage) String() string {
	switch s {
	case DeployingLanded:
		return "landed"
	case DeployingCovered:
		return "covered"
	case DeployingChecked:
		return "checked"
	}
	return fmt.Sprintf("DeployingStage(%d)", int(s))
}

// DeployingMerge is a queue's landed merge whose deploy's check is still
// owed.
type DeployingMerge struct {
	// Repo is the queue's key.
	Repo mergestate.RepoKey
	// Workspace is the workspace the merge ran in, landing its own branch.
	Workspace ids.WorkspaceID
	// Lease is the merge's ledger, which its bubble and its stages are read
	// under.
	Lease ids.LeaseID
	// Name is Workspace's name.
	Name string
	// Branch is the branch it landed.
	Branch string
	// TargetDir is the worktree it landed in.
	TargetDir string
	// ActiveSince is when its run was admitted, which its head clock counts
	// from.
	ActiveSince time.Time
	// DeployingSince is when its deploying step began, or its teardown when
	// its run never saw that step begin (Timed false).
	DeployingSince time.Time
	// Timed reports whether DeployingSince is the step's own start, so the
	// step's span is measured when the check ends.
	Timed bool
	// Stage is how far its deploy has come. RecordDeployingMerge records
	// every row at DeployingLanded, whatever M says.
	Stage DeployingStage
}

// MergeQueueDeploying is a queue's entries and its landed merge still
// deploying, read together.
type MergeQueueDeploying struct {
	// Entries are the queue's entries in order (MergeQueue).
	Entries []mergestate.MergeQueueEntry
	// Deploying is its landed merge still deploying, nil for none.
	Deploying *DeployingMerge
}

// CoveredLandings is what a deploy's commit covered: the landed merges still
// deploying it moved to DeployingCovered, and the remediation finishes
// deploying it marked covered.
type CoveredLandings struct {
	Merges, Finishes int
}
