package wsm

import "testing"

func TestPlaceholdersSpellsOneParameterPerValue(t *testing.T) {
	tests := []struct {
		name string
		n    int
		want string
	}{
		{name: "one", n: 1, want: "?"},
		{name: "several", n: 3, want: "?, ?, ?"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := placeholders(tt.n)

			// Assert
			if got != tt.want {
				t.Fatalf("placeholders(%d) = %q, want %q", tt.n, got, tt.want)
			}
		})
	}
}

func TestPlaceholdersRefusesAnEmptyList(t *testing.T) {
	// Assert
	defer func() {
		if recover() == nil {
			t.Fatal("placeholders(0) answered; an empty IN list matches nothing in silence")
		}
	}()

	// Act
	placeholders(0)
}
