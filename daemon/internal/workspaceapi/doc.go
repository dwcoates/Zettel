// Package workspaceapi is what the workspace verbs take and answer: a creation
// request and its steps, a fork's hold, a standing finish, a rename, a rollback,
// an interrupt, a registration, and every refusal of one.
//
// It is a contract: values and pure functions, and nothing that does I/O. The
// verbs themselves are internal/workspace.
package workspaceapi
