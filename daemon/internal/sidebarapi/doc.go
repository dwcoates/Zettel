// Package sidebarapi is the roster as it is told and asked: the registry it
// draws and the select that moves it, the arrangement an agent reads, a page of
// merged workspaces, the mark each row publishes, the collapse that folds a tab
// off the tab bar, and where the user lands when their tab leaves it.
//
// It is a contract: values and pure functions, and nothing that does I/O. The
// roster itself, and the rule that decides which tabs are folded, are
// internal/resolve/sidebar's.
package sidebarapi
