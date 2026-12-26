package naming

import "testing"

func TestFirst(t *testing.T) {
	tests := []struct {
		name  string
		names []string
		want  string
	}{
		{name: "no names"},
		{name: "fewer than it may name", names: []string{"a"}, want: "a"},
		{name: "as many as it may name", names: []string{"b", "a"}, want: "b, a"},
		{name: "more than it may name", names: []string{"c", "b", "a", "d"}, want: "c, b and 2 more"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := First(2, tt.names)

			// Assert
			if got != tt.want {
				t.Fatalf("First(2, %q) = %q, want %q", tt.names, got, tt.want)
			}
		})
	}
}
