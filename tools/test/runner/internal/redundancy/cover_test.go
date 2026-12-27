package redundancy

import (
	"math/rand"
	"reflect"
	"testing"
)

func TestCover(t *testing.T) {
	cases := []struct {
		name  string
		tests []CoverTest
		needs [][]int
		want  []bool
	}{
		{name: "nothing is needed, so nothing is kept", tests: []CoverTest{{Weight: 1}, {Weight: 1}}, want: []bool{false, false}},
		{name: "a pinned test stays though nothing needs it", tests: []CoverTest{{Weight: 1, Pinned: true}, {Weight: 1}}, want: []bool{true, false}},
		{name: "a need's only test stays", tests: []CoverTest{{Weight: 9}, {Weight: 1}}, needs: [][]int{{0}}, want: []bool{true, false}},
		{name: "of two equal tests the lighter stays", tests: []CoverTest{{Weight: 9}, {Weight: 1}}, needs: [][]int{{0, 1}}, want: []bool{false, true}},
		{name: "a pinned test's needs ask for no other", tests: []CoverTest{{Weight: 9, Pinned: true}, {Weight: 1}}, needs: [][]int{{0, 1}}, want: []bool{true, false}},
		{name: "an early pick the later ones cover is dropped",
			// Test 0 is picked first for its three needs; 1 and 2, each picked
			// for one more, then cover all of them.
			tests: []CoverTest{{Weight: 1}, {Weight: 10}, {Weight: 10}, {Weight: 100}, {Weight: 100}},
			needs: [][]int{{0, 1}, {0, 1}, {0, 2}, {1, 3}, {2, 4}}, want: []bool{false, true, true, false, false}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := Cover(tc.tests, tc.needs)

			// Assert
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Cover = %v, want %v", got, tc.want)
			}
		})
	}
}

// WHATEVER THE SHAPE, every need keeps a test and no kept test is spare.
func TestCoverIsACoverAndIrreducible(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for range 200 {
		// Arrange
		tests := make([]CoverTest, 1+r.Intn(12))
		for i := range tests {
			tests[i].Weight = 1 + r.Float64()*20
		}
		needs := make([][]int, r.Intn(40))
		for i := range needs {
			needs[i] = r.Perm(len(tests))[:1+r.Intn(len(tests))]
		}

		// Act
		kept := Cover(tests, needs)

		// Assert
		covers := func(kept []bool) bool {
			for _, ts := range needs {
				ok := false
				for _, x := range ts {
					ok = ok || kept[x]
				}
				if !ok {
					return false
				}
			}
			return true
		}
		if !covers(kept) {
			t.Fatalf("Cover(%v, %v) = %v leaves a need without a test", tests, needs, kept)
		}
		for i := range kept {
			if !kept[i] {
				continue
			}
			kept[i] = false
			if covers(kept) {
				t.Fatalf("Cover(%v, %v) keeps test %d, which nothing needs", tests, needs, i)
			}
			kept[i] = true
		}
	}
}

func TestIndexSet(t *testing.T) {
	// Arrange
	s := NewIndexSet(130)

	// Act
	for _, i := range []int{0, 63, 64, 129, 64} {
		s.Add(i)
	}

	// Assert
	if s.Len() != 4 || !s.Has(0) || !s.Has(63) || !s.Has(64) || !s.Has(129) || s.Has(1) || s.Has(128) {
		t.Fatalf("the set holds %d and reads %v", s.Len(), s)
	}
	some := NewIndexSet(130)
	some.Add(129)
	if !some.Within(s) || s.Within(some) || !some.Within(some) {
		t.Fatalf("%v within %v: %t, the other way %t", some, s, some.Within(s), s.Within(some))
	}
}

func TestIndexSetUnion(t *testing.T) {
	// Arrange
	s, o := NewIndexSet(130), NewIndexSet(130)
	s.Add(1)
	o.Add(1)
	o.Add(129)

	// Act
	s.Union(o)

	// Assert
	if s.Len() != 2 || !s.Has(1) || !s.Has(129) || o.Len() != 2 {
		t.Fatalf("the union holds %d, the other %d", s.Len(), o.Len())
	}
}
