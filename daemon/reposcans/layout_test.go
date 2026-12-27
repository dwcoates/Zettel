package reposcans

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// layoutRules is where the directory rules stand, which a stray entry's
// failure names.
const layoutRules = `"Where files go" in skills/zettel-update-harness/SKILL.md`

// approvedEntries is every tracked entry each listed directory may hold, by the
// directory's path from the repository root ("" is the root). A new entry is
// added here only when the directory rules give it that place.
var approvedEntries = map[string][]string{
	"": {
		".claude", ".gitattributes", ".githooks", ".github", ".gitignore", ".zettel",
		"AGENTS.md", "CLAUDE.md", "LICENSE", "README.md", "go.work", "go.work.sum", "requirements.json",
		"agent-shim", "bin", "daemon", "docs", "doom", "emacs", "harness", "hooks", "images",
		"lisp", "proto", "scripts", "skills", "src", "tests", "tools",
		"tree-sitter-tldr", "webapp", "wifi-helper",
		// Loose files a later move takes elsewhere.
		"config.el", "doctor.el", "packages.el",
		// Forwarders to harness/, for what a version already running names.
		"metaprompt.md", "prompts",
	},
	"harness":    {"metaprompt", "prompts"},
	"tests":      {"e2e", "testdata"},
	"tools":      {"test"},
	"tools/test": {"runner", "service", "test_time.csv"},
	"docs": {
		"archive", "decisions", "design", "developer", "investigations", "operations", "optimization", "plans",
		"todo.md", "user",
	},
	"src": {"launcher", "logging", "metrics", "services", "shared", "shim", "sidecar", "sockethold", "store"},
	"src/services": {
		".gitignore", "AGENTS.md", "chessboard", "learn", "login", "news-digest", "resources", "watcher", "wifi",
	},
}

// strayEntries answers every entry, as its path from root, that a directory of
// approved holds without listing it, sorted. An entry git ignores is none, nor
// is a directory holding no file, which git does not track.
func strayEntries(root string, approved map[string][]string) ([]string, error) {
	var strays []string
	for dir, names := range approved {
		entries, err := repofiles.ReadDir(filepath.Join(root, filepath.FromSlash(dir)))
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			// .git is git's own: a directory, or a linked worktree's file.
			if e.Name() == ".git" || slices.Contains(names, e.Name()) {
				continue
			}
			if e.IsDir() {
				held, err := holdsAFile(filepath.Join(root, filepath.FromSlash(dir), e.Name()))
				if err != nil {
					return nil, err
				}
				if !held {
					continue
				}
			}
			strays = append(strays, strings.TrimPrefix(dir+"/"+e.Name(), "/"))
		}
	}
	slices.Sort(strays)
	return strays, nil
}

// holdsAFile reports whether dir holds a file at any depth that git does not
// ignore.
func holdsAFile(dir string) (bool, error) {
	held := false
	err := repofiles.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		held = true
		return fs.SkipAll
	})
	return held, err
}

func TestTheListedDirectoriesHoldOnlyApprovedEntries(t *testing.T) {
	// Arrange.
	root := sourcescan.RepoRoot(t)

	// Act.
	strays, err := strayEntries(root, approvedEntries)

	// Assert.
	if err != nil {
		t.Fatalf("list the repository's directories: %v", err)
	}
	for _, stray := range strays {
		t.Errorf("%s is not an approved entry: put it where %s says, or add it to approvedEntries in daemon/reposcans/layout_test.go if the rules give it that place", stray, layoutRules)
	}
}

func TestStrayEntries(t *testing.T) {
	approved := map[string][]string{"": {"README.md", "docs"}, "docs": {"todo.md", "user"}}
	clean := []string{"README.md", "docs/todo.md", "docs/user/guide.md"}
	tests := []struct {
		name  string
		extra []string
		want  []string
	}{
		{name: "an approved tree passes"},
		{name: "a stray root file", extra: []string{"notes.md"}, want: []string{"notes.md"}},
		{name: "a stray root directory", extra: []string{"plans/a.md"}, want: []string{"plans"}},
		{name: "a stray docs file", extra: []string{"docs/PLAN-x.md"}, want: []string{"docs/PLAN-x.md"}},
		{name: "a stray docs directory", extra: []string{"docs/protobuf-design/a.md"}, want: []string{"docs/protobuf-design"}},
		{name: "a directory below a listed one is free", extra: []string{"docs/user/more/deep.md"}},
		{name: "git's own entry is none", extra: []string{".git"}},
		{name: "a directory holding no file is none", extra: []string{"org/"}},
		{name: "several are sorted", extra: []string{"zz.md", "docs/a.md"}, want: []string{"docs/a.md", "zz.md"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			root := t.TempDir()
			for _, rel := range slices.Concat(clean, tt.extra) {
				full := filepath.Join(root, filepath.FromSlash(rel))
				if strings.HasSuffix(rel, "/") {
					if err := os.MkdirAll(full, 0o755); err != nil {
						t.Fatal(err)
					}
					continue
				}
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte("x\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			// Act.
			got, err := strayEntries(root, approved)

			// Assert.
			if err != nil {
				t.Fatalf("strayEntries: %v", err)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("strayEntries = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestStrayEntriesNamesAMissingListedDirectory(t *testing.T) {
	// Act.
	_, err := strayEntries(t.TempDir(), map[string][]string{"docs": nil})

	// Assert.
	if err == nil {
		t.Fatal("strayEntries of a tree without docs/ = nil error, want the listing's failure")
	}
}
