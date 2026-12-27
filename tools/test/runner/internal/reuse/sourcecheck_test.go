package reuse

import (
	"slices"
	"strings"
	"testing"

	"zettel/testrun/internal/suites"
	"zettel/testrun/roster"
)

// sourceCheck is the source check the roster names NAME, called "bc" and run
// by the fixture's SCRIPT over SOURCES, each a unit.
func sourceCheck(t *testing.T, name, script string, sources ...string) (roster.Suite, suites.Units) {
	t.Helper()
	s, ok := roster.Lookup(name)
	if !ok || s.Kind != roster.SourceCheck {
		t.Fatalf("the roster has no source check %s", name)
	}
	s.Name, s.Path = "bc", script
	var u suites.Units
	for _, f := range sources {
		u.Splits = append(u.Splits, suites.Split{Group: "bc/" + f, Items: []string{f}, Chunk: specChunk})
	}
	return s, u
}

func TestAnEditChecksOnlyTheSourcesThatReadIt(t *testing.T) {
	elisp := []string{"src/emacs/init/init.el", "src/emacs/lisp/base.el", "src/emacs/lisp/boot.el", "src/emacs/lisp/mid.el", "src/emacs/lisp/top.el"}
	shell := []string{"bin/alone.sh", "tools/lib/lib-low.sh", "tools/lib/lib-mid.sh", "bin/run.sh", "tools/diagnose/far.sh"}
	tests := []struct {
		name    string
		fixture func(*testing.T, fixture) (roster.Suite, suites.Units)
		all     []string
		file    string
		want    []string
	}{
		{name: "an elisp test file", fixture: compileFixture, all: elisp, file: "src/emacs/lisp/test-base.el"},
		{name: "a new file of src/emacs/lisp/", fixture: compileFixture, all: elisp, file: "src/emacs/lisp/test-new.el"},
		{name: "a source nothing requires", fixture: compileFixture, all: elisp, file: "src/emacs/lisp/top.el", want: []string{"src/emacs/lisp/top.el"}},
		{name: "a source others require", fixture: compileFixture, all: elisp, file: "src/emacs/lisp/base.el", want: []string{"src/emacs/lisp/base.el", "src/emacs/lisp/boot.el", "src/emacs/lisp/mid.el", "src/emacs/lisp/top.el"}},
		{name: "the compile's script", fixture: compileFixture, all: elisp, file: "bin/bc.sh", want: elisp},
		{name: "a script nothing sources", fixture: shellFixture, all: shell, file: "bin/alone.sh", want: []string{"bin/alone.sh"}},
		{name: "a new script", fixture: shellFixture, all: shell, file: "bin/new.sh"},
		{name: "a file that is no script", fixture: shellFixture, all: shell, file: "bin/notes.md"},
		{name: "a script others source", fixture: shellFixture, all: shell, file: "tools/lib/lib-low.sh", want: []string{"tools/lib/lib-low.sh", "tools/lib/lib-mid.sh", "bin/run.sh", "tools/diagnose/far.sh"}},
		{name: "the gate's script", fixture: shellFixture, all: shell, file: "bin/sc.sh", want: shell},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			s, u := tt.fixture(t, f)
			before := digests(f.decide(t, Reusing, s, u))

			// Act
			write(t, f.d.Repo, tt.file, "edited")
			f.d.Hashes = NewHashCache()
			after := digests(f.decide(t, Reusing, s, u))

			// Assert
			if len(before) != len(tt.all) {
				t.Fatalf("keys = %v, want one for each of %v", before, tt.all)
			}
			var moved []string
			for _, file := range tt.all {
				if before[file] != after[file] {
					moved = append(moved, file)
				}
			}
			if !slices.Equal(moved, tt.want) {
				t.Errorf("the edit moved the keys of %v, want %v", moved, tt.want)
			}
		})
	}
}

func TestDeriveSourceCheckFailures(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(s *roster.Suite, u *suites.Units)
		want    string
	}{
		{"a unit that is no batch", func(_ *roster.Suite, u *suites.Units) { u.Atomic = append(u.Atomic, spec("bc:mystery")) }, "bc:mystery is no batch of sources"},
		{"a group of no batch", func(_ *roster.Suite, u *suites.Units) { u.Splits[0].Group = "bc" }, "is no batch group of bc"},
		{"a source outside the source directories", func(_ *roster.Suite, u *suites.Units) { u.Splits[0].Items = []string{"bin/bc.sh"} }, "bin/bc.sh, which lies in none of src/emacs/lisp/, src/emacs/init/"},
		{"two sources in one sandbox", func(_ *roster.Suite, u *suites.Units) {
			u.Splits[0].Items = []string{"src/emacs/lisp/base.el", "src/emacs/lisp/mid.el"}
		}, "checks src/emacs/lisp/base.el, src/emacs/lisp/mid.el in one sandbox"},
		{"one source in two batches", func(_ *roster.Suite, u *suites.Units) { u.Splits[1].Items = u.Splits[0].Items }, "runs src/emacs/lisp/base.el in two batches"},
		{"a language with no scan", func(s *roster.Suite, _ *suites.Units) { s.Sources = &roster.Sources{Dirs: s.Sources.Dirs} }, "bc checks sources in the unknown language 0"},
		{"a source that is gone", func(_ *roster.Suite, u *suites.Units) { u.Splits[0].Items = []string{"src/emacs/lisp/gone.el"} }, "read src/emacs/lisp/gone.el"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			s, u := compileFixture(t, f)
			tt.arrange(&s, &u)

			// Act
			_, err := derive(f.d, s, u, true)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q in it", err, tt.want)
			}
		})
	}
}

func TestASourceIsCheckedInASandboxOfItsOwnInputsAlone(t *testing.T) {
	tests := []struct {
		name    string
		fixture func(*testing.T, fixture) (roster.Suite, suites.Units)
		// file reads other in a spelling the scan does not read.
		file, body, other string
	}{
		{"a compile's load", compileFixture, "src/emacs/lisp/base.el", `(eval-when-compile (load "mid" t))`, "src/emacs/lisp/mid.el"},
		{"a script's source", shellFixture, "bin/alone.sh", `. "$A/$B/lib-low.sh"`, "tools/lib/lib-low.sh"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			s, u := tt.fixture(t, f)
			write(t, f.d.Repo, tt.file, tt.body)

			// Act
			su, err := derive(f.d, s, u, true)

			// Assert: the read finds nothing there, so the source fails rather
			// than passing on a file it is not keyed on.
			if err != nil {
				t.Fatal(err)
			}
			set := unitsByName(su)[tt.file].Set
			if !set.Contains(tt.file) || set.Contains(tt.other) {
				t.Fatalf("%s's sandbox holds %v, want itself, and not %s", tt.file, set.Files(), tt.other)
			}
			if slices.Contains(set.Dirs(), "bin") {
				t.Errorf("%s is keyed on the listing of bin/, so any script added there would check it again", tt.file)
			}
		})
	}
}
