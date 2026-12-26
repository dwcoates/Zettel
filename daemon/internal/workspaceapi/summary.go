package workspaceapi

import (
	"zettel/daemon/internal/state/workspacestate"
)

// SummaryFields answers SUMMARY's two parts as the wire's optional fields
// (zettel.v1.WorkspaceStatus, zettel.v1.FoundWorkspace): both nil when
// no summary stands, and the long part nil for a summary set before long
// summaries existed. It is the ONE mapping every read that answers a summary
// takes.
func SummaryFields(summary *workspacestate.WorkspaceSummary) (short, long *string) {
	if summary == nil {
		return nil, nil
	}
	short = &summary.Short
	if summary.Long != "" {
		long = &summary.Long
	}
	return short, long
}
