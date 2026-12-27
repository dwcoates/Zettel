// Package mergeapi is the merge queue as the rest of the daemon meets it: a merge
// as it is asked for and every refusal of one, its queue for the roster, the deploy
// checks' decisions, how it ended for the user's banner, and what a turn spent, from
// the footer. Its step and its facts are internal/mergefacts's.
//
// It is a contract: values and pure functions, and nothing that does I/O. The queue
// itself is internal/merge.
package mergeapi
