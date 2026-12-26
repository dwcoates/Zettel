package workspaceapi

import (
	"zettel/daemon/internal/state/workspacestate"
)

// ForgottenRepository is one repository a ForgetRepository deleted: its
// record, and the records of every workspace that went with it.
type ForgottenRepository struct {
	// Repository is the repository's record as the registry held it.
	Repository workspacestate.Repository
	// Workspaces are the workspace records deleted with it, in id order.
	Workspaces []workspacestate.Workspace
}
