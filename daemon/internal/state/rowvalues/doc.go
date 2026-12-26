// Package rowvalues is the single values a workspace's or a session's row holds that
// another subject's rows name too: a turn's result, what a landing does to other
// workspaces, a cache's lapse and the work a session's next start owes. It imports no
// package of rows, so none links another through it.
//
// It holds no statement: internal/wsm reads and writes the rows.
package rowvalues
