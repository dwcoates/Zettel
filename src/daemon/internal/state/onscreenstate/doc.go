// Package onscreenstate is whether a workspace is on screen, whether the sidebar draws
// its row, and what holds its shim: the answers its row and its session's keep. The
// rule that works them out is internal/state/visibilitystate.
//
// It holds no statement: internal/wsm reads and writes the rows.
package onscreenstate
