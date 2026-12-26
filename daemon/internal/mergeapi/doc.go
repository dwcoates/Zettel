// Package mergeapi is the merge queue as the rest of the daemon meets it: a merge
// as it is asked for and every refusal of one, its standing and step for the footer
// and the sidebar, its queue for the roster, the deploy checks' decisions, and how
// it ended for the user's banner. It is also what the views answer the merge: what
// a turn spent, from the footer, and what became of a reader's fold of a merge's
// bubble, from the feed.
//
// It is a contract: values and pure functions, and nothing that does I/O. The queue
// itself is internal/merge.
package mergeapi
