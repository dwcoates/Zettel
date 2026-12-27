package reposcans

import (
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// scriptGoBuild is a shell line that compiles with the go command.
var scriptGoBuild = regexp.MustCompile(`(?m)^[^#\n]*\bgo build .*$`)

// sharedCompileFlags are the flags the test runs and the deploy compile every
// package with (tools/test/runner/internal/gobuild NoDWARF).
var sharedCompileFlags = []string{"-trimpath", "-gcflags=all=-dwarf=false"}

// unsharedGoBuilds are the lines of a script's go build that lack one of
// sharedCompileFlags.
func unsharedGoBuilds(script string) []string {
	var out []string
	for _, line := range scriptGoBuild.FindAllString(script, -1) {
		for _, flag := range sharedCompileFlags {
			if !regexp.MustCompile(`(^|\s)` + regexp.QuoteMeta(flag) + `(\s|$)`).MatchString(line) {
				out = append(out, line)
				break
			}
		}
	}
	return out
}

// TestEveryScriptsGoBuildSharesTheCompiledPackages holds every production
// script's own `go build` to the flags every other build passes: one that
// differs compiles, and keeps in the build cache, a second copy of every
// package it uses, the standard library's included. tools/build/build-frontend.sh
// passes them through GO_BUILD_FLAGS, which its harness checks.
func TestEveryScriptsGoBuildSharesTheCompiledPackages(t *testing.T) {
	// Arrange.
	root := sourcescan.RepoRoot(t)
	builds := 0
	var scripts []string
	for _, dir := range []string{"bin", "tools"} {
		err := repofiles.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(path, ".sh") {
				scripts = append(scripts, path)
			}
			return err
		})
		if err != nil {
			t.Fatalf("list the scripts: %v", err)
		}
	}
	for _, path := range scripts {
		// A test harness builds what it tests, never what a run or a deploy uses.
		if strings.HasPrefix(filepath.Base(path), "test-") && filepath.Base(path) != "test-all.sh" {
			continue
		}
		script, err := repofiles.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		builds += len(scriptGoBuild.FindAllString(string(script), -1))

		// Act.
		unshared := unsharedGoBuilds(string(script))

		// Assert.
		for _, line := range unshared {
			t.Errorf("%s builds without %v: %s", path, sharedCompileFlags, line)
		}
	}
	if builds == 0 {
		t.Fatal("no script builds with the go command; this scan reads the wrong files")
	}
}

func TestUnsharedGoBuilds(t *testing.T) {
	tests := []struct {
		name   string
		script string
		want   int
	}{
		{"every flag passed", "go build -trimpath -gcflags=all=-dwarf=false -o x .", 0},
		{"debug information compiled", "    if ! go build -trimpath -o x .; then", 1},
		{"paths kept", "go build -gcflags=all=-dwarf=false -o x .", 1},
		{"a comment is no build", "# go build -o x .", 0},
		{"another command's build is not this one's", "deploy_go build x", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got := unsharedGoBuilds(tt.script)

			// Assert.
			if len(got) != tt.want {
				t.Fatalf("unsharedGoBuilds(%q) = %q, want %d", tt.script, got, tt.want)
			}
		})
	}
}
