package reuse

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/testrun/internal/suites"
	"zettel/testrun/roster"
)

// shellFixture is a checkout of five scripts, each a unit, and the suite that
// checks them.
func shellFixture(t *testing.T, f fixture) (roster.Suite, suites.Units) {
	t.Helper()
	for p, body := range map[string]string{
		"bin/sc.sh":             "#!/bin/sh",
		"bin/alone.sh":          "echo alone",
		"tools/lib/lib-low.sh":  "low=1",
		"tools/lib/lib-mid.sh":  `. "$(dirname "${BASH_SOURCE[0]}")/lib-low.sh"`,
		"bin/run.sh":            "# shellcheck source=lib-mid.sh\n. \"$HERE/lib-mid.sh\"",
		"bin/notes.md":          "notes",
		"tools/diagnose/far.sh": "# shellcheck source=../lib/lib-mid.sh\n. \"$BIN/lib-mid.sh\"",
	} {
		write(t, f.d.Repo, p, body)
	}
	return sourceCheck(t, "shellcheck", "bin/sc.sh", "bin/alone.sh", "tools/lib/lib-low.sh", "tools/lib/lib-mid.sh", "bin/run.sh", "tools/diagnose/far.sh")
}

func TestShellReads(t *testing.T) {
	tests := []struct {
		name string
		body string
		// file is the script read, bin/x.sh by default.
		file string
		want []string
	}{
		{name: "a script that sources nothing", body: "echo lib-low.sh"},
		{name: "a library through the library that sources it", body: `. "$HERE/lib-mid.sh"`, want: []string{"tools/lib/lib-low.sh", "tools/lib/lib-mid.sh"}},
		{name: "a library of tools/lib/ whose own source is looked for from there", file: "tools/diagnose/x.sh", body: `source "$HERE/../lib/lib-mid.sh"`, want: []string{"tools/lib/lib-low.sh", "tools/lib/lib-mid.sh"}},
		{name: "the script's own directory comes before the libraries", file: "tools/diagnose/x.sh", body: `. "$HERE/lib-both.sh"`, want: []string{"tools/diagnose/lib-both.sh"}},
		{name: "a directive in place of a computed name", body: "# shellcheck source=lib-low.sh disable=SC2016 # why\n. \"$1\"", want: []string{"tools/lib/lib-low.sh"}},
		{name: "a directive after another", body: "# shellcheck disable=SC2016 source=lib-low.sh\n. \"$1\"", want: []string{"tools/lib/lib-low.sh"}},
		{name: "a directive at the end of a line of code", body: "{ # shellcheck disable=SC2016 source=lib-low.sh\n. \"$1\"\n}", want: []string{"tools/lib/lib-low.sh"}},
		{name: "a directive after a source on its line", body: ". \"$HERE/lib-low.sh\"; { # shellcheck source=/dev/null\n. \"$HERE/lib-both.sh\"\n}", want: []string{"tools/lib/lib-low.sh"}},
		{name: "a directive that has nothing followed", body: "# shellcheck source=/dev/null\n. \"$HERE/lib-low.sh\""},
		{name: "a directive holds for the next command alone", body: "# shellcheck source=/dev/null\n\n# why\n. \"$1\"\n. \"$HERE/lib-low.sh\"", want: []string{"tools/lib/lib-low.sh"}},
		{name: "a comment that only speaks of one", body: "# . \"$HERE/lib-low.sh\""},
		{name: "a source inside a subshell", body: `x="$(. "$HERE/lib-low.sh"; echo "$low")"`, want: []string{"tools/lib/lib-low.sh"}},
		{name: "two sources on a line", body: `. "$HERE/lib-low.sh"; . "$HERE/lib-both.sh"`, want: []string{"tools/lib/lib-both.sh", "tools/lib/lib-low.sh"}},
		{name: "two scripts that source each other", body: `. ./loop.sh`, want: []string{"bin/loop.sh"}},
		{name: "a file that is not there", body: `. "$HERE/lib-gone.sh"`},
		{name: "a file where the sourced one's directory would be", body: `. "$HERE/lib-low.sh/deeper.sh"`},
		{name: "a directory", body: `. "$HERE/../bin"`},
		{name: "a file of no root the gate checks", body: `. "$HERE/../docs/lib-docs.sh"`},
		{name: "a file the gate takes for no script", body: `. "$HERE/lib.bash"`},
		{name: "a path out of the checkout", body: `. ../../lib-low.sh`},
		{name: "a file of the host", body: `. /etc/profile`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			shellFixture(t, f)
			if tt.file == "" {
				tt.file = "bin/x.sh"
			}
			for p, body := range map[string]string{
				"tools/lib/lib-both.sh": "", "docs/lib-docs.sh": "", "bin/lib.bash": "", "tools/diagnose/lib-both.sh": "", "bin/loop.sh": ". ./x.sh", tt.file: tt.body,
			} {
				write(t, f.d.Repo, p, body)
			}

			// Act
			got, err := shellReads(f.d.Repo, tt.file)

			// Assert
			want := append([]string{tt.file}, tt.want...)
			slices.Sort(want)
			if err != nil || !slices.Equal(got, want) {
				t.Fatalf("reads = %v, %v; want %v", got, err, want)
			}
		})
	}
}

func TestShellReadsRefusesWhatItCannotRead(t *testing.T) {
	// Arrange
	f := newFixture(t)
	shellFixture(t, f)
	write(t, f.d.Repo, "bin/y.sh", `. "$HERE/lib-shut.sh"`)
	write(t, f.d.Repo, "tools/lib/lib-shut.sh", "")
	if err := os.Chmod(filepath.Join(f.d.Repo, "tools", "lib", "lib-shut.sh"), 0); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{
		"bin/gone.sh": "read bin/gone.sh, which bin/gone.sh's check reads",
		"bin/y.sh":    "read tools/lib/lib-shut.sh, which bin/y.sh's check reads",
	} {
		t.Run(file, func(t *testing.T) {
			// Act
			got, err := shellReads(f.d.Repo, file)

			// Assert
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("reads = %v, %v; want an error naming %q", got, err, want)
			}
		})
	}
}

func TestSourcedPath(t *testing.T) {
	tests := []struct{ text, want string }{
		{`./lib.sh arg`, "./lib.sh"},
		{`lib.sh;`, "lib.sh"},
		{`lib.sh)`, "lib.sh"},
		{`'a lib.sh' x`, "a lib.sh"},
		{`"$D/lib.sh"`, "./lib.sh"},
		{`"$D"/lib.sh`, "./lib.sh"},
		{`$D/lib.sh`, "./lib.sh"},
		{`"${D}/../bin/lib.sh"; x`, "./../bin/lib.sh"},
		{`"${D:-"$E/x"}/lib.sh"`, "./lib.sh"},
		{`"$(dirname "${BASH_SOURCE[0]}")/lib.sh"`, "./lib.sh"},
		{`"$(cd "$(dirname "$0")/.." && (pwd -P) || echo ')')/lib.sh"`, "./lib.sh"},
		{"`dirname $0`/lib.sh", "./lib.sh"},
		{`"$1"`, ""},
		{`"$A/$B/lib.sh"`, ""},
		{`"$A.sh"`, ""},
		{`"lib-$A.sh"`, ""},
		{`"$(unclosed`, ""},
		{`'unclosed`, "unclosed"},
		{``, ""},
	}
	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			// Act
			got := sourcedPath(tt.text)

			// Assert
			if got != tt.want {
				t.Fatalf("sourcedPath(%q) = %q, want %q", tt.text, got, tt.want)
			}
		})
	}
}
