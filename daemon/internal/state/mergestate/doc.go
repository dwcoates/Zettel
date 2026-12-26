// Package mergestate is the rows of the merge queue: its entries, places, slots,
// clocks, pauses, rounds and landings.
//
// It holds no statement: internal/wsm reads and writes the rows.
package mergestate
