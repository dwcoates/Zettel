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
