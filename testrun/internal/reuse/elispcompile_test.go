package reuse

import (
	"slices"
	"strings"
	"testing"

	"zettel/testrun/internal/suites"
	"zettel/testrun/roster"
)

// compileFixture is a checkout of five sources, each a unit, and the suite that
// compiles them.
func compileFixture(t *testing.T, f fixture) (roster.Suite, suites.Units) {
	t.Helper()
	for p, body := range map[string]string{
		"bin/bc.sh":              "#!/bin/sh",
		"bin/compile-prelude.el": "(require 'cl-lib)",
		"lisp/base.el":           "(provide 'base)",
		"lisp/mid.el":            "(require 'cl-lib)\n(require 'base)",
		"lisp/top.el":            "(defun f ()\n  (require 'mid))",
		"lisp/boot.el":           `(eval-and-compile (load (expand-file-name "base.el" dir) nil t t))`,
		"lisp/test-base.el":      "(require 'base)",
		"emacs/init.el":          "(message \"hi\")",
	} {
		write(t, f.d.Repo, p, body)
	}
	// What the real suite declares every compile reads, declared here too.
	i := slices.IndexFunc(roster.Suites, func(s roster.Suite) bool { return s.Kind == roster.ElispCompile })
	s := roster.Suites[i]
	s.Name, s.Path = "bc", "bin/bc.sh"
	var u suites.Units
	for _, f := range []string{"lisp/base.el", "lisp/boot.el", "lisp/mid.el", "lisp/top.el", "emacs/init.el"} {
		u.Splits = append(u.Splits, suites.Split{Group: "bc/" + f, Items: []string{f}, Chunk: specChunk})
	}
	return s, u
}

func TestElispCompileReads(t *testing.T) {
	tests := []struct {
		name    string
		files   map[string]string
		file    string
		want    []string
		wantErr string
	}{
		{name: "a source that requires only Emacs's libraries", file: "lisp/base.el", want: []string{"lisp/base.el"}},
		{name: "a require inside a function, and what it requires", file: "lisp/top.el", want: []string{"lisp/base.el", "lisp/mid.el", "lisp/top.el"}},
		{name: "a sibling loaded by its file name", file: "lisp/boot.el", want: []string{"lisp/base.el", "lisp/boot.el"}},
		{name: "a source of emacs/ finds what it requires in lisp/", files: map[string]string{"emacs/init.el": "(require 'base)"}, file: "emacs/init.el", want: []string{"emacs/init.el", "lisp/base.el"}},
		{name: "a file that takes a library's name", files: map[string]string{"lisp/cl-lib.el": "(provide 'cl-lib)"}, file: "lisp/mid.el", want: []string{"lisp/base.el", "lisp/cl-lib.el", "lisp/mid.el"}},
		{name: "two sources that require each other", files: map[string]string{"lisp/base.el": "(require 'mid)"}, file: "lisp/base.el", want: []string{"lisp/base.el", "lisp/mid.el"}},
		{name: "directory settings above it", files: map[string]string{"lisp/.dir-locals.el": "()", "lisp/.dir-locals-2.el": "()", ".dir-locals.el": "()", "emacs/.dir-locals.el": "()"}, file: "lisp/base.el", want: []string{".dir-locals.el", "lisp/.dir-locals-2.el", "lisp/.dir-locals.el", "lisp/base.el"}},
		{name: "what the prelude requires", files: map[string]string{"bin/compile-prelude.el": "(require 'mid)"}, file: "emacs/init.el", want: []string{"emacs/init.el", "lisp/base.el", "lisp/mid.el"}},
		{name: "a top-level require of no quoted name", files: map[string]string{"lisp/base.el": "(require feature)"}, file: "lisp/top.el", wantErr: "lisp/base.el requires what no scan can name ((require feature))"},
		{name: "a require of a computed name inside a function", files: map[string]string{"lisp/base.el": "(defun g (feature)\n  (require feature))"}, file: "lisp/base.el", want: []string{"lisp/base.el"}},
		{name: "a source that is not there", file: "lisp/gone.el", wantErr: "read lisp/gone.el"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			compileFixture(t, f)
			for p, body := range tt.files {
				write(t, f.d.Repo, p, body)
			}

			// Act
			got, err := elispCompileReads(f.d.Repo, tt.file)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q in it", err, tt.wantErr)
				}
				return
			}
			want := append([]string{elispCompilePrelude}, tt.want...)
			slices.Sort(want)
			if err != nil || !slices.Equal(got, want) {
				t.Fatalf("reads = %v, %v; want %v", got, err, want)
			}
		})
	}
}

func TestAnEditCompilesOnlyTheSourcesThatReadIt(t *testing.T) {
	all := []string{"emacs/init.el", "lisp/base.el", "lisp/boot.el", "lisp/mid.el", "lisp/top.el"}
	tests := []struct {
		name string
		file string
		want []string
	}{
		{name: "a test file", file: "lisp/test-base.el"},
		{name: "a new file of lisp/", file: "lisp/test-new.el"},
		{name: "a source nothing requires", file: "lisp/top.el", want: []string{"lisp/top.el"}},
		{name: "a source others require", file: "lisp/base.el", want: []string{"lisp/base.el", "lisp/boot.el", "lisp/mid.el", "lisp/top.el"}},
		{name: "the prelude", file: "bin/compile-prelude.el", want: all},
		{name: "the script", file: "bin/bc.sh", want: all},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			s, u := compileFixture(t, f)
			before := digests(f.decide(t, Reusing, s, u))

			// Act
			write(t, f.d.Repo, tt.file, "(provide 'edited)")
			f.d.Hashes = NewHashCache()
			after := digests(f.decide(t, Reusing, s, u))

			// Assert
			if len(before) != len(all) {
				t.Fatalf("keys = %v, want one for each of %v", before, all)
			}
			var moved []string
			for _, file := range all {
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

func TestDeriveElispCompileFailures(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(u *suites.Units)
		want    string
	}{
		{"a unit that is no batch", func(u *suites.Units) { u.Atomic = append(u.Atomic, spec("bc:mystery")) }, "bc:mystery is no batch of sources"},
		{"a group of no batch", func(u *suites.Units) { u.Splits[0].Group = "bc" }, "is no batch group of bc"},
		{"a source outside the compiled directories", func(u *suites.Units) { u.Splits[0].Items = []string{"bin/compile-prelude.el"} }, "bin/compile-prelude.el, which lies in none of lisp, emacs"},
		{"two sources in one sandbox", func(u *suites.Units) { u.Splits[0].Items = []string{"lisp/base.el", "lisp/mid.el"} }, "compiles lisp/base.el, lisp/mid.el in one sandbox"},
		{"one source in two batches", func(u *suites.Units) { u.Splits[1].Items = u.Splits[0].Items }, "runs lisp/base.el in two batches"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			s, u := compileFixture(t, f)
			tt.arrange(&u)

			// Act
			_, err := derive(f.d, s, u, true)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q in it", err, tt.want)
			}
		})
	}
}

func TestASourceIsCompiledInASandboxOfItsOwnInputsAlone(t *testing.T) {
	// Arrange: base.el loads mid.el in a spelling the scan does not read.
	f := newFixture(t)
	s, u := compileFixture(t, f)
	write(t, f.d.Repo, "lisp/base.el", `(eval-when-compile (load "mid" t))`)

	// Act
	su, err := derive(f.d, s, u, true)

	// Assert: that load finds nothing there, so the source fails rather than
	// passing on a file it is not keyed on.
	if err != nil {
		t.Fatal(err)
	}
	set := unitsByName(su)["lisp/base.el"].Set
	if !set.Contains("lisp/base.el") || !set.Contains(elispCompilePrelude) || set.Contains("lisp/mid.el") {
		t.Fatalf("base.el's sandbox holds %v, want itself and the prelude, and not mid.el", set.Files())
	}
	if slices.Contains(set.Dirs(), "bin") {
		t.Error("base.el is keyed on the listing of bin/, so any script added there would compile it again")
	}
}
