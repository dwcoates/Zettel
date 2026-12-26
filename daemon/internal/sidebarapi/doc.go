// Package sidebarapi is the roster as it is asked for: the arrangement an agent
// reads, a page of merged workspaces, and the collapse that folds a tab off the
// tab bar.
//
// It is a contract: values and pure functions, and nothing that does I/O. The
// roster itself, and the rule that decides which tabs are folded, are
// internal/resolve/sidebar's.
package sidebarapi
