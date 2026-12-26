// Package sessionapi is a session as the daemon follows and brings it up: what a
// watcher starts from, how far its watches have been served, what it tells of a
// departure, a notification and live work, the answer of a wait whose watcher
// closed under it, the class of a failure, and every refusal of a bring-up.
//
// It is a contract: values and pure functions, and nothing that does I/O. The
// watcher itself is internal/sessionwatcher, and the bring-up internal/bringup.
package sessionapi
