package sidebarapi

// ResultReadBy is what marked a workspace's row viewed (its last result read):
// the closed vocabulary zettel_workspace_results_read_total counts by.
type ResultReadBy string

// The markers of a viewed row.
const (
	// ReadByInteraction is the user's interaction with the workspace
	// (SetInteracted) viewing its row on its status.
	ReadByInteraction ResultReadBy = "interaction"
)

// ResultReadersAll is every marker, for a caller that serves each from 0.
var ResultReadersAll = []ResultReadBy{ReadByInteraction}
