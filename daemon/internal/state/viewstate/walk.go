package viewstate

import (
	idspkg "zettel/daemon/internal/ids"
)

// Anchor is where an arrangement puts something among a list's entries:
// BeforeWorkspace, BeforeSubsection, or AtEnd.
type Anchor interface{ anchor() }

// BeforeWorkspace is just before root workspace ID.
type BeforeWorkspace struct{ ID idspkg.WorkspaceID }

// BeforeSubsection is just before subsection ID.
type BeforeSubsection struct{ ID idspkg.SubsectionID }

// AtEnd is after every entry of the list.
type AtEnd struct{}

func (BeforeWorkspace) anchor() {}

func (BeforeSubsection) anchor() {}

func (AtEnd) anchor() {}
