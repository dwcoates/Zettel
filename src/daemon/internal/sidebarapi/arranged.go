package sidebarapi

import (
	"zettel/daemon/internal/state/workspacestate"
)

// ArrangedRepository is one repository of the arrangement as an agent reads
// it (zettel.v1.GetSidebarArrangement): its entries in walk order.
type ArrangedRepository struct {
	Repository workspacestate.Repository
	Entries    []ArrangedEntry
}

// ArrangedEntry is one entry of a repository: a family in no subsection
// (Subsection nil), or a subsection and its families.
type ArrangedEntry struct {
	Workspace  ArrangedWorkspace
	Subsection *ArrangedSubsection
}

// ArrangedSubsection is one subsection and its families.
type ArrangedSubsection struct {
	Subsection workspacestate.Subsection
	Workspaces []ArrangedWorkspace
}

// ArrangedWorkspace is one open workspace and its nested family.
type ArrangedWorkspace struct {
	Workspace workspacestate.Workspace
	Children  []ArrangedWorkspace
}
