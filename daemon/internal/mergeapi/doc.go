// Package mergeapi is what the merge queue tells the rest of the daemon of a
// merge: its standing and step for the footer and the sidebar, its queue for the
// roster and how it ended for the user's banner. It is also what the views answer
// the merge: what a turn spent, from the footer, and what became of a reader's
// fold of a merge's bubble, from the feed.
//
// It is a contract: values and pure functions, and nothing that does I/O.
package mergeapi
