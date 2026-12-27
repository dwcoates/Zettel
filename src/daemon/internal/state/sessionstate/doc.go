// Package sessionstate is the rows of an agent session: its standing, its lease and
// the daemon serving it, its context usage, keep-alives and cold gate.
//
// It holds no statement: internal/wsm reads and writes the rows.
package sessionstate
