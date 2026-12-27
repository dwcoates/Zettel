package redundancy

import (
	"math/bits"
	"sort"
)

// CoverTest is one candidate of a Cover: a test, what keeping it costs, and
// why it stays regardless.
type CoverTest struct {
	Weight float64
	Pinned bool
}

// Cover answers which tests to keep so that every need still has one kept
// test: needs[i] lists the tests that satisfy need i, by index. It is a
// weighted greedy cover followed by dropping every pick the rest make
// unnecessary, so the kept set is irreducible though not proven cheapest:
// the exact search Minimize runs does not end at tens of thousands of needs.
func Cover(tests []CoverTest, needs [][]int) []bool {
	n := len(tests)
	kept := make([]bool, n)
	count := make([]int, len(needs)) // kept tests satisfying each need
	of := make([][]int32, n)
	for i, ts := range needs {
		for _, t := range ts {
			of[t] = append(of[t], int32(i))
		}
	}
	open := make([]int, n) // unmet needs each test would satisfy
	for t := range tests {
		open[t] = len(of[t])
	}
	keep := func(t int) {
		kept[t] = true
		for _, i := range of[t] {
			if count[i]++; count[i] == 1 {
				for _, o := range needs[i] {
					open[o]--
				}
			}
		}
	}
	for t, ct := range tests {
		if ct.Pinned {
			keep(t)
		}
	}
	for _, ts := range needs {
		if len(ts) == 1 && !kept[ts[0]] {
			keep(ts[0])
		}
	}
	for {
		best := -1
		for t := range tests {
			if kept[t] || open[t] == 0 {
				continue
			}
			if best < 0 || tests[t].Weight*float64(open[best]) < tests[best].Weight*float64(open[t]) {
				best = t
			}
		}
		if best < 0 {
			break
		}
		keep(best)
	}
	order := make([]int, 0, n)
	for t := range tests {
		if kept[t] && !tests[t].Pinned {
			order = append(order, t)
		}
	}
	sort.SliceStable(order, func(a, b int) bool { return tests[order[a]].Weight > tests[order[b]].Weight })
	for _, t := range order {
		spare := true
		for _, i := range of[t] {
			if count[i] < 2 {
				spare = false
				break
			}
		}
		if spare {
			kept[t] = false
			for _, i := range of[t] {
				count[i]--
			}
		}
	}
	return kept
}

// IndexSet is a fixed-width set of small integers.
type IndexSet []uint64

// NewIndexSet holds 0 to n-1.
func NewIndexSet(n int) IndexSet { return make(IndexSet, (n+63)/64) }

// Add puts i in the set.
func (s IndexSet) Add(i int) { s[i/64] |= 1 << (uint(i) % 64) }

// Has says i is in the set.
func (s IndexSet) Has(i int) bool { return s[i/64]&(1<<(uint(i)%64)) != 0 }

// Union adds what o holds, as wide as s.
func (s IndexSet) Union(o IndexSet) {
	for i := range s {
		s[i] |= o[i]
	}
}

// Within says every member of s is in o too, a set of as many.
func (s IndexSet) Within(o IndexSet) bool {
	for i, w := range s {
		if w&^o[i] != 0 {
			return false
		}
	}
	return true
}

// Len counts the set.
func (s IndexSet) Len() int {
	n := 0
	for _, w := range s {
		n += bits.OnesCount64(w)
	}
	return n
}
