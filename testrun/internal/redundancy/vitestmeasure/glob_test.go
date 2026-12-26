package vitestmeasure

import (
	"strings"
	"testing"
)

func TestMatcher(t *testing.T) {
	tests := []struct {
		name  string
		globs []string
		path  string
		want  bool
	}{
		{name: "a file at any depth under **", globs: []string{"src/**/*.ts"}, path: "src/engine/session.ts", want: true},
		{name: "a file directly under **", globs: []string{"src/**/*.ts"}, path: "src/main.ts", want: true},
		{name: "another extension", globs: []string{"src/**/*.ts"}, path: "src/main.js", want: false},
		{name: "outside the glob's directory", globs: []string{"src/**/*.ts"}, path: "test/a.test.ts", want: false},
		{name: "a negated directory", globs: []string{"src/**/*.ts", "!src/fake/**"}, path: "src/fake/sdk.ts", want: false},
		{name: "a star never crosses a slash", globs: []string{"src/*.ts"}, path: "src/engine/session.ts", want: false},
		{name: "a question mark is one character", globs: []string{"src/?.ts"}, path: "src/a.ts", want: true},
		{name: "a dot is literal", globs: []string{"src/a.ts"}, path: "src/abts", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			m, err := newMatcher("-mutate", tt.globs)
			if err != nil {
				t.Fatal(err)
			}

			// Act
			got := m.match(tt.path)

			// Assert
			if got != tt.want {
				t.Fatalf("match(%q) under %v = %t, want %t", tt.path, tt.globs, got, tt.want)
			}
		})
	}
}

func TestAMatcherRefusesGlobsThatIncludeNothing(t *testing.T) {
	// Act
	_, err := newMatcher("-mutate", []string{"!src/fake/**"})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "the -mutate globs [!src/fake/**] include nothing") {
		t.Fatalf("err = %v, want the globs refused", err)
	}
}

func TestAMatcherNamesTheGlobNoPathIsMatchedBy(t *testing.T) {
	// Arrange
	m, err := newMatcher("-tests", []string{"test/a/*.ts", "!test/a/x.ts", "test/b/*.ts"})
	if err != nil {
		t.Fatal(err)
	}

	// Act
	none, both := m.idle([]string{"test/a/one.ts"}), m.idle([]string{"test/b/one.ts", "test/a/one.ts"})

	// Assert
	if none != "test/b/*.ts" || both != "" {
		t.Errorf("idle with one matched: %q, with both: %q", none, both)
	}
}
