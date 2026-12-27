// Package deploystate is the rows of a landing's deploy and of the checks that
// follow it: the holds, the problems found, their remediation, the production
// checks and the log sites they read.
//
// It holds no statement: internal/wsm reads and writes the rows.
package deploystate
