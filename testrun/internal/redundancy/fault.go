package redundancy

import "fmt"

// Fault is one injected fault, at its position in the ORIGINAL source.
type Fault struct {
	ID int
	// Pkg is the package it is in, as the measurement of that package names
	// it (a Go import path); File is relative to the measured module's
	// directory.
	Pkg, File string
	Line, Col int
	// Func is the function holding it, "" at the top level.
	Func string
	// Op says what changes, e.g. "< -> <=".
	Op string
}

// Key is the fault's identity independent of its numbering.
func (f Fault) Key() string {
	return fmt.Sprintf("%s:%d:%d:%s", f.File, f.Line, f.Col, f.Op)
}
