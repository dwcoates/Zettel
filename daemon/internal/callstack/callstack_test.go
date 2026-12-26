package callstack

import (
	"slices"
	"testing"
)

const here = "zettel/daemon/internal/callstack."

// inner and outer are a call chain Outward is asked about.
func inner(skip int) []string { return Outward(skip) }

func outer(skip int) []string {
	// A closure between the two is named by the function it is written in.
	return func() []string { return inner(skip) }()
}

func TestOutward(t *testing.T) {
	tests := []struct {
		name string
		skip int
		want []string
	}{
		{name: "it starts at the caller and names a closure once, by its function",
			skip: 0, want: []string{here + "inner", here + "outer", here + "TestOutward"}},
		{name: "a skipped function is left out",
			skip: 1, want: []string{here + "outer", here + "TestOutward"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got := outer(tt.skip)

			// Assert.
			if len(got) < len(tt.want) || !slices.Equal(got[:len(tt.want)], tt.want) {
				t.Fatalf("Outward(%d) = %v, want it to begin %v", tt.skip, got, tt.want)
			}
		})
	}
}

func TestOutwardIsBounded(t *testing.T) {
	// Arrange: two functions that alternate, so no run collapses.
	var ping, pong func(n int) []string
	ping = func(n int) []string { return pong(n - 1) }
	pong = func(n int) []string {
		if n <= 0 {
			return Outward(0)
		}
		return ping(n - 1)
	}

	// Act.
	got := ping(4 * depth)

	// Assert.
	if len(got) == 0 || len(got) > depth {
		t.Fatalf("Outward named %d functions, want between 1 and %d", len(got), depth)
	}
}
