// Package mergelogs is the files the merge queue keeps its runs' output in, and
// the scripts run whole into one of them: where such a file lives and is named,
// how it is opened, and RunKeptScript, which both the queue and the workspace
// verbs run a script hook through.
//
// EVERY FILE IS OPENED UNDER THE LOCK THE LOG RETENTION PASS HONORS (CreateLog,
// OpenLogAt), so none is pruned while it is being written.
package mergelogs
