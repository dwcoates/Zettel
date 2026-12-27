// Package mergefacts is what the rest of the daemon draws or asks of a merge: the
// step it is on and its facts for the footer and the roster, what became of a
// reader's fold of its bubble, whose hooks a workspace's landing runs, and the
// loader of a brief.
//
// It is a contract: values and pure functions, and nothing that does I/O. It stands
// apart from internal/mergeapi, whose verbs and queue change with the merge queue
// while these seldom do.
package mergefacts
