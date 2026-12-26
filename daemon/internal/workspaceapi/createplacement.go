package workspaceapi

import (
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/workspacestate"
)

const (
	// ArmRequestedByMergeQueueLead is a create the repository's merge
	// queue lead asked for, which it never does (owner ruling, 2026-11-18).
	ArmRequestedByMergeQueueLead = "requested_by_merge_queue_lead"
	// ArmRequestedWhileBypassingQueue is a create asked by a workspace that
	// holds its repository's queue bypass mode, which does its own work
	// (owner ruling, 2026-12-21).
	ArmRequestedWhileBypassingQueue = "requested_while_bypassing_queue"
	// ArmStaysOpenUnstated is a create a workspace asked for that is no
	// one-shot and does not say why its workspace stays open.
	ArmStaysOpenUnstated = "stays_open_unstated"
)

// CreatePlacement is where a create files the workspace it makes
// (zettel.v1.CreateWorkspaceRequest.placement): an existing subsection by
// name, or a new one gathering other workspaces by name. Exactly one is set.
// The requester is the new subsection's creator.
type CreatePlacement struct {
	// Subsection is the name of an existing subsection of the repository.
	Subsection string
	// NewSubsection is a subsection created with the workspace in it.
	NewSubsection *workspacestate.NewSubsectionPlacement
}

// Facts is the placement as the register transaction writes it, CREATOR being
// the workspace whose agent files the new one.
func (p CreatePlacement) Facts(creator ids.WorkspaceID) workspacestate.RegisterPlacement {
	return workspacestate.RegisterPlacement{Into: p.Subsection, New: p.NewSubsection, CreatedBy: creator}
}
