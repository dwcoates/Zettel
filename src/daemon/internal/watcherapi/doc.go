// Package watcherapi is the one mapping between the Watcher's messages
// (watcher.v1) and the core's (zettel.v1), for the handlers that ask the
// Watcher and the passthrough that answers for it (internal/watcherpass).
//
// It is a contract: values and pure functions, and nothing that does I/O.
package watcherapi
