// Package confinetest builds the checkouts and input sets the tests of the
// confinement and of the reuse keys share.
package confinetest

import (
	"os"
	"path/filepath"
	"testing"

	"zettel/testrun/internal/confine"
)

// WriteTree writes files, by slash-separated path, under a fresh directory,
// free of symlinks as a profile's roots must be.
func WriteTree(t testing.TB, files map[string]string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for p, body := range files {
		abs := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// BaseSet places pkg flat, prompts/ as a tree whose Markdown is data, and
// pkg/gen/ and prompts/cache/ as generated.
func BaseSet(t testing.TB) *confine.InputSet {
	t.Helper()
	s := confine.NewInputSet()
	for _, err := range []error{s.AddFlatDir("pkg"), s.AddTree("prompts"), s.AddMarkdown("prompts"), s.AddGenerated("pkg/gen"), s.AddGenerated("prompts/cache"), s.AddFile("go.mod")} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// BaseFiles is a small checkout BaseSet places part of.
var BaseFiles = map[string]string{
	"go.mod":          "module m",
	"pkg/a.go":        "package pkg",
	"pkg/sub/deep.go": "package sub",
	"pkg/gen/out.js":  "built",
	"prompts/p.md":    "brief",
	"other/x.go":      "package other",
}
