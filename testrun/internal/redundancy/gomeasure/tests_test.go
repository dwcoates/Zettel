package gomeasure

import (
	"strings"
	"testing"
)

func TestCandidates(t *testing.T) {
	// Arrange
	dir := writeModule(t, map[string]string{"a_test.go": `package a

import "testing"

// TestA has
// a comment.
func TestA(t *testing.T) {
}

type s struct{}

func (s) TestB(t *testing.T) {}

func ExampleX() {}
`})

	// Act
	got, err := candidates(dir, []string{"TestA", "ExampleX"})

	// Assert
	if err != nil || len(got) != 1 || got[0].Name != "TestA" || got[0].File != "a_test.go" || got[0].Line != 5 || got[0].Lines != 4 {
		t.Fatalf("candidates %+v (%v)", got, err)
	}
}

func TestCandidatesRefuses(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"a package with none", "package a\n", "holds no test"},
		{"a file that does not parse", "package a\nfunc {", "parse"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			_, err := candidates(writeModule(t, map[string]string{"a_test.go": tc.src}), nil)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("candidates: %v, want %q", err, tc.want)
			}
		})
	}
}
