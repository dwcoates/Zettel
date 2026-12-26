package workspacestate

// WorkspaceSummary is one workspace's stored summary.
type WorkspaceSummary struct {
	// Long is the long summary, two to four sentences. Empty only for a
	// summary set before long summaries existed, which the workspace still
	// owes (wssummary).
	Long string
	// Short is the one-sentence short summary the topbar draws as its title.
	// Never empty in a stored summary.
	Short string
}

// Complete reports whether both parts stand.
func (w WorkspaceSummary) Complete() bool {
	return w.Long != "" && w.Short != ""
}
