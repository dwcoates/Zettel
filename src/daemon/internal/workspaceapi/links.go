package workspaceapi

// UnresolvedLink is what OpenFeedLink answers for a link that named no file:
// the href as clicked, and the question to submit to the workspace.
type UnresolvedLink struct {
	// Href is the link exactly as clicked.
	Href string
	// Question is the composed follow-up prompt, unquoted: the caller quotes
	// the source bubble ahead of it.
	Question string
}
