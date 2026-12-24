package redundancy

import "testing"

func TestAFaultsKeyDoesNotNameItsNumber(t *testing.T) {
	// Arrange
	f := Fault{ID: 7, Pkg: "p", File: "a.go", Line: 3, Col: 9, Func: "f", Op: "negate"}
	again := f
	again.ID = 8

	// Act and assert
	if want := "a.go:3:9:negate"; f.Key() != want || again.Key() != want {
		t.Fatalf("keys %q and %q, want %q", f.Key(), again.Key(), want)
	}
}

func TestOverlaps(t *testing.T) {
	cases := []struct {
		name string
		f, g Fault
		want bool
	}{
		{"one site, no range", Fault{File: "a", Line: 1, Col: 2}, Fault{File: "a", Line: 1, Col: 2}, true},
		{"one line, no range", Fault{File: "a", Line: 1, Col: 2}, Fault{File: "a", Line: 1, Col: 3}, false},
		{"one site of two files", Fault{File: "a", Line: 1, Col: 2}, Fault{File: "b", Line: 1, Col: 2}, false},
		{"one inside the other", Fault{File: "a", Start: 0, End: 9}, Fault{File: "a", Start: 3, End: 5}, true},
		{"side by side", Fault{File: "a", Start: 0, End: 3}, Fault{File: "a", Start: 3, End: 5}, false},
		{"both insert at one place", Fault{File: "a", Start: 3, End: 3}, Fault{File: "a", Start: 3, End: 3}, true},
		{"one range in two files", Fault{File: "a", Start: 0, End: 9}, Fault{File: "b", Start: 0, End: 9}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, back := tc.f.Overlaps(tc.g), tc.g.Overlaps(tc.f); got != tc.want || back != tc.want {
				t.Fatalf("overlaps: %t, the other way %t, want %t", got, back, tc.want)
			}
		})
	}
}
