// Package viewapi is what the feed, the footer and the topbar take from their
// callers and answer them: a page's watch token refused, a question's edit, a
// response that can be revised, a rollback's choice, a turn's boundary, and what
// became of a sent prompt.
//
// It is a contract: values and pure functions, and nothing that does I/O. The
// views themselves are internal/resolve/feed, footer and topbar.
package viewapi
