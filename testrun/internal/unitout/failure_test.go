package unitout

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// show prints tests with their failures, which %+v shows as pointers.
func show(tests []Test) string {
	var b strings.Builder
	for _, t := range tests {
		fmt.Fprintf(&b, "\n%+v", t)
		if t.Failure != nil {
			fmt.Fprintf(&b, " %+v", *t.Failure)
		}
	}
	return b.String()
}

func TestBound(t *testing.T) {
	tests := []struct {
		name string
		text string
		cut  bool
	}{
		{name: "a text at the bound is whole", text: strings.Repeat("a", TextBytes)},
		{name: "one byte past it is cut", text: strings.Repeat("a", TextBytes+1), cut: true},
		{name: "a cut never splits a rune", text: strings.Repeat("é€", TextBytes), cut: true},
		{name: "a cut keeps both ends", text: "first\n" + strings.Repeat("middle\n", 5000) + "last", cut: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, omitted := Bound(tt.text)

			// Assert
			if !tt.cut {
				if got != tt.text || omitted != 0 {
					t.Fatalf("Bound = %d bytes, %d omitted; want it whole", len(got), omitted)
				}
				return
			}
			mark := fmt.Sprintf(cutMark, omitted)
			head, tail, marked := strings.Cut(got, "\n"+mark+"\n")
			if len(got) > TextBytes || !utf8.ValidString(got) || !marked ||
				!strings.HasPrefix(tt.text, head) || !strings.HasSuffix(tt.text, tail) || len(head)+omitted+len(tail) != len(tt.text) {
				t.Fatalf("Bound = %d bytes, %d omitted of %d:\n%s", len(got), omitted, len(tt.text), got)
			}
		})
	}
}

func TestBudgetFailure(t *testing.T) {
	tests := []struct {
		name  string
		used  int
		lines []string
		want  Failure
	}{
		{name: "colors are stripped and bytes made UTF-8", lines: []string{"", "\x1b[31mred\x1b[0m \xff", ""}, want: Failure{Text: "red �"}},
		{name: "blank lines say nothing", lines: []string{"", "  "}, want: Failure{Why: NothingSaid}},
		{name: "a text the unit has no room for", used: UnitTextBytes - 2, lines: []string{"abc"}, want: Failure{Why: OverUnitBudget}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := &budget{used: tt.used}

			// Act
			got := b.failure(tt.lines, false)

			// Assert
			if *got != tt.want {
				t.Fatalf("failure = %+v, want %+v", *got, tt.want)
			}
		})
	}
}
