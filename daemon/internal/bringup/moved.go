package bringup

import (
	"zettel/daemon/internal/sessionapi"
)

var (
	ErrNotServed         = sessionapi.ErrNotServed
	ErrServedElsewhere   = sessionapi.ErrServedElsewhere
	ErrWorkspaceClosed   = sessionapi.ErrWorkspaceClosed
	ErrWorkspaceDisabled = sessionapi.ErrWorkspaceDisabled
	IsStandDown          = sessionapi.IsStandDown
)
