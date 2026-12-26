// Package viewapi is what the feed, the footer and the topbar take from their
// callers and answer them: a page's watch token refused, a question's edit, a
// response that can be revised, a rollback's choice, a turn's boundary and how it
// ended, what became of a sent prompt, a turn's start and the step of its
// delivery, a cold gate and its answer, the topbar's naming, account and links,
// and the names of a footer status.
//
// It is a contract: values and pure functions, and nothing that does I/O. The
// views themselves are internal/resolve/feed, footer and topbar.
package viewapi
