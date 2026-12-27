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
		"assets", "bin", "docs", "harness", "skills", "src", "tests", "tools",
		// What a Doom configuration of the user's own loads from the root.
		"config.el", "doctor.el", "packages.el",
	},
	"assets":  {"glyphs", "p05.png", "p1.png", "p2.png", "p3.png"},
	"bin":     {"logs.sh", "zettel", "zettel-emacs", "zettel-emacs-refresh", "zettel-install", "zettel-runtime"},
	"harness": {"metaprompt", "prompts"},
	"tests":   {"e2e", "testdata"},
	"tools":   {"AGENTS.md", "build", "deploy", "diagnose", "install", "lib", "lint", "test"},
	"tools/test": {
		"background.sh", "coverage-honesty.mjs", "coverage-honesty.sh", "cpu-clamp.py", "e2e-perf.sh",
		"ensure-e2e-deps.sh", "fake-git.go", "fake-git.sh", "require-background.mjs", "runner", "service",
		"test-all.sh", "test-all.sh.accepts", "test-background.sh", "test-e2e-perf.sh", "test-e2e.sh",
		"test-test-all.sh", "test-wifi-helper.sh", "test-with-cpu-load.sh", "test_time.csv",
		"with-cpu-load.sh",
	},
	"docs": {
		"archive", "decisions", "design", "developer", "investigations", "operations", "optimization", "plans",
		"todo.md", "user",
	},
	"src":       {"daemon", "emacs", "launcher", "logging", "metrics", "proto", "services", "shared", "shim", "sidecar", "sockethold", "store", "tree-sitter-tldr", "webapp"},
	"src/emacs": {"doom", "init", "lisp", "prepare-commit-msg-emoji.sh"},
	"src/services": {
		".gitignore", "AGENTS.md", "chessboard", "learn", "login", "news-digest", "resources", "watcher", "wifi",
	},
	"src/shim": {"AGENTS.md", "claude", "lock", "vendor-holder"},
}

// approvedSubdirectories is every directory each tools/ group may hold. A
// group's files are free, since each new script adds one.
var approvedSubdirectories = map[string][]string{
	"tools/build":    nil,
	"tools/deploy":   {"hooks"},
	"tools/diagnose": nil,
	"tools/install":  {"second-install", "testdata"},
	"tools/lib":      nil,
	"tools/lint":     nil,
}

// strayEntries answers every entry, as its path from root, that a directory of
// approved holds without listing it, sorted. An entry git ignores is none, nor
// is a directory holding no file, which git does not track.
func strayEntries(root string, approved map[string][]string) ([]string, error) {
	return strays(root, approved, false)
}

// straySubdirectories is strayEntries of the directories alone.
func straySubdirectories(root string, approved map[string][]string) ([]string, error) {
	return strays(root, approved, true)
}

func strays(root string, approved map[string][]string, directoriesOnly bool) ([]string, error) {
	var strays []string
	for dir, names := range approved {
		entries, err := repofiles.ReadDir(filepath.Join(root, filepath.FromSlash(dir)))
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			// .git is git's own: a directory, or a linked worktree's file.
			if e.Name() == ".git" || slices.Contains(names, e.Name()) || directoriesOnly && !e.IsDir() {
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
	entries, err := strayEntries(root, approvedEntries)
	if err != nil {
		t.Fatalf("list the repository's directories: %v", err)
	}
	subdirectories, err := straySubdirectories(root, approvedSubdirectories)

	// Assert.
	if err != nil {
		t.Fatalf("list the tools' groups: %v", err)
	}
	for _, stray := range slices.Concat(entries, subdirectories) {
		t.Errorf("%s is not an approved entry: put it where %s says, or approve it in src/daemon/reposcans/layout_test.go if the rules give it that place", stray, layoutRules)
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

func TestStraySubdirectoriesNamesDirectoriesAlone(t *testing.T) {
	// Arrange.
	root := t.TempDir()
	for _, rel := range []string{"tools/a.sh", "tools/hooks/h.sh", "tools/nested/n.sh"} {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Act.
	got, err := straySubdirectories(root, map[string][]string{"tools": {"hooks"}})

	// Assert.
	if err != nil || !slices.Equal(got, []string{"tools/nested"}) {
		t.Fatalf("straySubdirectories = %v, %v; want tools/nested alone", got, err)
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
