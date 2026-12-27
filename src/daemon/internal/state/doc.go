// Package state holds what every row package of the state database shares: the
// errors a read or a write answers whatever its table.
//
// It holds no statement: internal/wsm reads and writes the rows.
package state
