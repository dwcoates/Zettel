package unitout

import (
	"os"
	"regexp"
	"strconv"
	"testing"
)

func numbered(n int) []string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = strconv.Itoa(i)
	}
	return lines
}

func TestKeepEndsAndKeepLast(t *testing.T) {
	cases := []struct {
		name  string
		keep  func(lines []string, line string) []string
		added int
		len   int
		first string
		last  string
	}{
		{name: "ends, under the cap, keeps every line", keep: keepEnds, added: 2 * TextBytes, len: 2 * TextBytes, first: "0", last: strconv.Itoa(2*TextBytes - 1)},
		{name: "ends, past it, keeps the first and last", keep: keepEnds, added: 2*TextBytes + 1, len: TextBytes, first: "0", last: strconv.Itoa(2 * TextBytes)},
		{name: "last, under the cap, keeps every line", keep: func(l []string, s string) []string { return keepLast(l, s, 3) }, added: 6, len: 6, first: "0", last: "5"},
		{name: "last, past it, keeps the newest", keep: func(l []string, s string) []string { return keepLast(l, s, 3) }, added: 7, len: 3, first: "4", last: "6"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			var got []string
			for _, line := range numbered(tt.added) {
				got = tt.keep(got, line)
			}

			// Assert
			if len(got) != tt.len || got[0] != tt.first || got[len(got)-1] != tt.last {
				t.Fatalf("kept %d lines from %q to %q; want %d from %q to %q", len(got), got[0], got[len(got)-1], tt.len, tt.first, tt.last)
			}
		})
	}
}

// Every reader caps what it keeps through keepEnds or keepLast.
func TestNoReaderCapsLinesByHand(t *testing.T) {
	handRolled := regexp.MustCompile(`\[len\([^)]*\)-(TextBytes|keptTail)`)
	for _, name := range []string{"ert.go", "go.go", "script.go", "vitest.go", "xctest.go"} {
		// Act
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}

		// Assert
		if found := handRolled.Find(src); found != nil {
			t.Errorf("%s caps lines by hand (%s)", name, found)
		}
	}
}
