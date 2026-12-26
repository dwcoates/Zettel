// Package prioritywire is the ONE mapping between a workspace's roster
// priority as the registry stores it (workspacestate.Priority) and as the contract and
// the command line spell it (zettel.v1.WorkspacePriority, `-priority
// p05|p1|p2|p3`). Every reader and writer of a priority goes through it, so
// a level added to one spelling cannot be missed by another.
package prioritywire

import (
	"fmt"

	"zettel/daemon/internal/state/workspacestate"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/watchkeys"
)

// Of reads a contract priority, false when its level is unset.
func Of(p *zettelv1.WorkspacePriority) (workspacestate.Priority, bool) {
	switch p.GetLevel().(type) {
	case *zettelv1.WorkspacePriority_P05:
		return workspacestate.PriorityP05, true
	case *zettelv1.WorkspacePriority_P1:
		return workspacestate.PriorityP1, true
	case *zettelv1.WorkspacePriority_P2:
		return workspacestate.PriorityP2, true
	case *zettelv1.WorkspacePriority_P3:
		return workspacestate.PriorityP3, true
	}
	return 0, false
}

// Proto spells P as the contract does. A level the registry does not declare
// is a defect, and panics.
func Proto(p workspacestate.Priority) *zettelv1.WorkspacePriority {
	switch p {
	case workspacestate.PriorityP05:
		return &zettelv1.WorkspacePriority{Level: &zettelv1.WorkspacePriority_P05{P05: &zettelv1.WorkspacePriorityP05{}}}
	case workspacestate.PriorityP1:
		return &zettelv1.WorkspacePriority{Level: &zettelv1.WorkspacePriority_P1{P1: &zettelv1.WorkspacePriorityP1{}}}
	case workspacestate.PriorityP2:
		return &zettelv1.WorkspacePriority{Level: &zettelv1.WorkspacePriority_P2{P2: &zettelv1.WorkspacePriorityP2{}}}
	case workspacestate.PriorityP3:
		return &zettelv1.WorkspacePriority{Level: &zettelv1.WorkspacePriority_P3{P3: &zettelv1.WorkspacePriorityP3{}}}
	}
	panic(fmt.Sprintf("prioritywire: no priority %d", int(p)))
}

// Spelled spells P as `-priority` does (watchkeys.Priority.Spelled). A level
// the registry does not declare is a defect, and panics.
func Spelled(p workspacestate.Priority) string { return p.Spelled() }

// Parse reads a `-priority` spelling, false for one that names no level
// (watchkeys.ParsePriority).
func Parse(text string) (workspacestate.Priority, bool) { return watchkeys.ParsePriority(text) }
