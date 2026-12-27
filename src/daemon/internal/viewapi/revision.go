package viewapi

// A FINAL RESPONSE REVISED FROM HIGHLIGHTED WORDS. The user highlighted words
// in a final response and asked about them; the shim rewrote the response on
// a side query and wrote the answer as the response_revision page line
// (conversation.v1.AgentResponseRevision). The feed draws no row for that
// line: it redraws the response's own bubble with the revised prose.
//
// THE REVISION IS FILED BY ITS RESPONSE UNIT, NOT APPLIED ONCE. Every draw of
// the response consults it (drawResponse), so the outcome is the same whatever
// order the two arrive in: a replay that loads the revision's page before the
// response's, a file-plane re-delivery of the response's original settle after
// the revision, and a live revision of a bubble already drawn all end with the
// revised prose standing.

// RevisableResponse is a final response a revision can rewrite: its unit and
// the markdown it says now.
type RevisableResponse struct {
	// Unit is the response block's activity id, which the revision names.
	Unit string
	// Markdown is what the response says now, a previous revision included.
	Markdown string
}
