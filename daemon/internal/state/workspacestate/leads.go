package workspacestate

import (
	"errors"

	"zettel/daemon/internal/ids"
)

// MergeQueueLeadName is the workspace name, branch and worktree directory a
// merge queue lead is made under (owner ruling, 2026-11-25: named plainly),
// which no other workspace may take.
const MergeQueueLeadName = "deploy-mediator"

// retiredProductionMediatorName is the name each production mediator was
// made under, before the repository's lead took its checks (2026-12). It
// stays reserved: a retired mediator's branch and worktree directory may
// still stand, and a workspace made under its name would collide with them.
const retiredProductionMediatorName = "prod-mediator"

// ReservedLeadNames are the workspace names, branches and directories only the
// daemon's checks make workspaces under.
var ReservedLeadNames = []string{MergeQueueLeadName, retiredProductionMediatorName}

// Lead is a repository's lead of one kind of space, as its checks find it.
type Lead struct {
	Workspace ids.WorkspaceID
	// Briefed is whether the lead was briefed in its checks yet: its first
	// brief states its checks in full, every later one only the new check.
	Briefed bool
}

// ErrNoCheckingLead is a kind of space whose lead runs no checks: only the
// merge queue's lead and the repository's lead do. Asking for another kind
// is a defect.
var ErrNoCheckingLead = errors.New("wsm: only the merge queue's and the repository's leads run checks")

// ErrLeadsAnotherSpace refuses making a workspace the merge queue's lead when
// it already leads another space: a workspace leads at most one space.
var ErrLeadsAnotherSpace = errors.New("wsm: the workspace already leads another space")
