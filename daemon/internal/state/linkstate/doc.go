// Package linkstate is the rows of a workspace's links and of what follows them:
// pull requests, Slack threads and the watcher service's requests.
//
// It holds no statement: internal/wsm reads and writes the rows, and
// internal/watcherstore those of the watcher service.
package linkstate
