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
	// Kind groups the operators by what they break. A measurement checks how
	// well the rest stand in for each kind.
	Kind string `json:",omitempty"`
	// Start and End are the range of File it replaces, in bytes, both 0 where
	// the adapter gives none.
	Start, End int `json:",omitempty"`
}

// Overlaps says f and g cannot both take effect: one replaces what holds the
// other. Of faults without ranges it knows only those at one position, so one
// nested in another goes unnoticed.
func (f Fault) Overlaps(g Fault) bool {
	switch {
	case f.File != g.File:
		return false
	case f.End == 0 || g.End == 0:
		return f.Line == g.Line && f.Col == g.Col
	}
	return f.Start == g.Start || f.Start < g.End && g.Start < f.End
}

// Key is the fault's identity independent of its numbering.
func (f Fault) Key() string {
	return fmt.Sprintf("%s:%d:%d:%s", f.File, f.Line, f.Col, f.Op)
}
