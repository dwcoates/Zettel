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
		"bin/bc.sh":                   "#!/bin/sh",
		"src/emacs/lisp/base.el":      "(provide 'base)",
		"src/emacs/lisp/mid.el":       "(require 'cl-lib)\n(require 'base)",
		"src/emacs/lisp/top.el":       "(defun f ()\n  (require 'mid))",
		"src/emacs/lisp/boot.el":      `(eval-and-compile (load (expand-file-name "base.el" dir) nil t t))`,
		"src/emacs/lisp/test-base.el": "(require 'base)",
		"src/emacs/init/init.el":      "(message \"hi\")",
	} {
		write(t, f.d.Repo, p, body)
	}
	return sourceCheck(t, "byte-compile", "bin/bc.sh", "src/emacs/lisp/base.el", "src/emacs/lisp/boot.el", "src/emacs/lisp/mid.el", "src/emacs/lisp/top.el", "src/emacs/init/init.el")
}

func TestElispCompileReads(t *testing.T) {
	tests := []struct {
		name    string
		files   map[string]string
		file    string
		want    []string
		wantErr string
	}{
		{name: "a source that requires only Emacs's libraries", file: "src/emacs/lisp/base.el", want: []string{"src/emacs/lisp/base.el"}},
		{name: "a require inside a function, and what it requires", file: "src/emacs/lisp/top.el", want: []string{"src/emacs/lisp/base.el", "src/emacs/lisp/mid.el", "src/emacs/lisp/top.el"}},
		{name: "a sibling loaded by its file name", file: "src/emacs/lisp/boot.el", want: []string{"src/emacs/lisp/base.el", "src/emacs/lisp/boot.el"}},
		{name: "siblings loaded from a list of their names", files: map[string]string{"src/emacs/lisp/boot.el": "(dolist (file '(\"base.el\"\n \"top.el\"))\n  (load (expand-file-name file dir)))"}, file: "src/emacs/lisp/boot.el", want: []string{"src/emacs/lisp/base.el", "src/emacs/lisp/boot.el", "src/emacs/lisp/mid.el", "src/emacs/lisp/top.el"}},
		{name: "a source of emacs/ finds what it requires in src/emacs/lisp/", files: map[string]string{"src/emacs/init/init.el": "(require 'base)"}, file: "src/emacs/init/init.el", want: []string{"src/emacs/init/init.el", "src/emacs/lisp/base.el"}},
		{name: "a file that takes a library's name", files: map[string]string{"src/emacs/lisp/cl-lib.el": "(provide 'cl-lib)"}, file: "src/emacs/lisp/mid.el", want: []string{"src/emacs/lisp/base.el", "src/emacs/lisp/cl-lib.el", "src/emacs/lisp/mid.el"}},
		{name: "two sources that require each other", files: map[string]string{"src/emacs/lisp/base.el": "(require 'mid)"}, file: "src/emacs/lisp/base.el", want: []string{"src/emacs/lisp/base.el", "src/emacs/lisp/mid.el"}},
		{name: "directory settings above it", files: map[string]string{"src/emacs/lisp/.dir-locals.el": "()", "src/emacs/lisp/.dir-locals-2.el": "()", ".dir-locals.el": "()", "emacs/.dir-locals.el": "()"}, file: "src/emacs/lisp/base.el", want: []string{".dir-locals.el", "src/emacs/lisp/.dir-locals-2.el", "src/emacs/lisp/.dir-locals.el", "src/emacs/lisp/base.el"}},
		{name: "a top-level require of no quoted name", files: map[string]string{"src/emacs/lisp/base.el": "(require feature)"}, file: "src/emacs/lisp/top.el", wantErr: "src/emacs/lisp/base.el requires what no scan can name ((require feature))"},
		{name: "a require of a computed name inside a function", files: map[string]string{"src/emacs/lisp/base.el": "(defun g (feature)\n  (require feature))"}, file: "src/emacs/lisp/base.el", want: []string{"src/emacs/lisp/base.el"}},
		{name: "a source that is not there", file: "src/emacs/lisp/gone.el", wantErr: "read src/emacs/lisp/gone.el"},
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
			if err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("reads = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}
