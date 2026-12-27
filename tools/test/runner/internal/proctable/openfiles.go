package proctable

import (
	"cmp"
	"slices"
)

// Holder is one process and how many files it holds open.
type Holder struct {
	Pid   int
	Comm  string
	Files int
}

// mostFirst sorts holders by the files they hold, most first.
func mostFirst(holders []Holder) []Holder {
	slices.SortFunc(holders, func(a, b Holder) int { return cmp.Or(cmp.Compare(b.Files, a.Files), cmp.Compare(a.Pid, b.Pid)) })
	return holders
}
