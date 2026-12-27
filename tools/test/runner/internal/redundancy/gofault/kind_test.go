package gofault

import "testing"

func TestKindOf(t *testing.T) {
	cases := []struct {
		op, kind string
		retired  bool
	}{
		{"SQL: AND -> OR", "queries", false},
		{"range: only the first", "repetition", false},
		{"loop: only once", "repetition", false},
		{"+= -> =", "repetition", false},
		{"remove call", "statements", true},
		{"remove return", "statements", false},
		{"value -> zero", "values", false},
		{"nil -> error", "values", false},
		{"flip constant", "values", true},
		{"negate", "conditions", false},
		{"&& -> ||", "conditions", true},
		{"< -> <=", "operators", true},
	}
	for _, tc := range cases {
		t.Run(tc.op, func(t *testing.T) {
			if got, retired := kindOf(tc.op), Retired(tc.op); got != tc.kind || retired != tc.retired {
				t.Fatalf("kind %q, retired %t, want %q and %t", got, retired, tc.kind, tc.retired)
			}
		})
	}
}
