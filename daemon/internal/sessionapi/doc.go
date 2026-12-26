// Package sessionapi is how far a session's watches have been served, and the
// answer of a wait whose watcher closed under it.
//
// It is a contract: values and pure functions, and nothing that does I/O. The
// watcher itself is internal/sessionwatcher.
package sessionapi
