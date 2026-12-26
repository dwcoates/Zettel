// Package mergeapi is what the merge queue tells the rest of the daemon of a
// merge: its standing and step for the footer and the sidebar, its queue for the
// roster, what became of a reader's fold of its bubble, and how it ended for the
// user's banner.
//
// It is a contract: values and pure functions, and nothing that does I/O.
// internal/merge fills the values in, and the views draw them.
package mergeapi
