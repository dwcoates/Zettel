package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
)

// treeOf answers every file under DIR and what it holds.
func treeOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	err := repofiles.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			tree[name] = "directory"
			return nil
		}
		body, err := os.ReadFile(path)
		tree[name] = string(body)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func same(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for name, body := range a {
		if b[name] != body {
			return false
		}
	}
	return true
}

func TestWritePutsEveryChangeOnDisk(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	for name, body := range map[string]string{"old.go": "old", "gone.go": "gone"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	old, gone := filepath.Join(dir, "old.go"), filepath.Join(dir, "gone.go")
	if err := os.Chmod(old, 0o600); err != nil {
		t.Fatal(err)
	}
	c := changes{
		files:   map[string][]byte{old: []byte("new"), filepath.Join(dir, "x/y/z.go"): []byte("z")},
		removed: []string{gone},
		was:     map[string][]byte{old: []byte("old"), gone: []byte("gone")},
	}

	// Act
	err := c.write()

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(old); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("old.go is %v (%v), want the permissions it had", info, err)
	}
	if got, want := treeOf(t, dir), map[string]string{".": "directory", "old.go": "new", "x": "directory", "x/y": "directory", "x/y/z.go": "z"}; !same(got, want) {
		t.Errorf("the tree is %q, want %q", got, want)
	}
}

func TestWriteThatFailsLeavesTheTreeAsItWas(t *testing.T) {
	tests := []struct {
		name, want string
		change     func(t *testing.T, dir string, c *changes)
	}{
		{"a directory that cannot be made", "permission denied", func(t *testing.T, dir string, c *changes) {
			if err := os.Chmod(filepath.Join(dir, "z"), 0o555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Chmod(filepath.Join(dir, "z"), 0o755); err != nil {
					t.Error(err)
				}
			})
			c.files[filepath.Join(dir, "z/below/z.go")] = []byte("z")
		}},
		{"a file that is a directory", "z is no regular file", func(t *testing.T, dir string, c *changes) {
			c.files[filepath.Join(dir, "z")] = []byte("z")
		}},
		{"a file changed since it was read", "a.go changed after it was read", func(t *testing.T, dir string, c *changes) {
			c.was[filepath.Join(dir, "a.go")] = []byte("before")
		}},
		{"a file that came since", "gone.go changed after it was read", func(t *testing.T, dir string, c *changes) {
			delete(c.was, filepath.Join(dir, "gone.go"))
		}},
		{"a file to remove that left since", "absent.go", func(t *testing.T, dir string, c *changes) {
			absent := filepath.Join(dir, "absent.go")
			c.removed, c.was[absent] = append(c.removed, absent), []byte("absent")
		}},
		{"what a killed run left", "a.go.movedecls-was: file exists", func(t *testing.T, dir string, c *changes) {
			if err := os.WriteFile(filepath.Join(dir, "a.go"+keptSuffix), []byte("a.go"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "z", "full"), 0o755); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"a.go", "gone.go"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			a, gone := filepath.Join(dir, "a.go"), filepath.Join(dir, "gone.go")
			c := changes{
				files:   map[string][]byte{a: []byte("new"), filepath.Join(dir, "new/b.go"): []byte("b")},
				removed: []string{gone},
				was:     map[string][]byte{a: []byte("a.go"), gone: []byte("gone.go")},
			}
			tt.change(t, dir, &c)
			before := treeOf(t, dir)

			// Act
			err := c.write()

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("the refusal is %v, want one saying %q", err, tt.want)
			}
			if got := treeOf(t, dir); !same(got, before) {
				t.Errorf("the tree is %q, want it as it was, %q", got, before)
			}
		})
	}
}

func TestRecordAddsTheMovesToWhatTheFileHolds(t *testing.T) {
	tests := []struct{ name, held, want string }{
		{"a file that is there", "a\tA\tb\n", "a\tA\tb\nc\tB\td\nc\tC\td\n"},
		{"a file that is not", "", "c\tB\td\nc\tC\td\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			name := filepath.Join(t.TempDir(), "moves.tsv")
			if tt.held != "" {
				if err := os.WriteFile(name, []byte(tt.held), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			c := changes{files: map[string][]byte{}, was: map[string][]byte{}}

			// Act
			err := c.record(name, moveSet{{"c", "C"}: "d", {"c", "B"}: "d"})

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if got := string(c.files[name]); got != tt.want {
				t.Errorf("the file is to hold %q, want %q", got, tt.want)
			}
			if err := c.write(); err != nil {
				t.Errorf("the record cannot be written: %v", err)
			}
		})
	}
}

func TestRecordRefusesWhatItCannotRead(t *testing.T) {
	dir := t.TempDir()

	err := changes{}.record(dir, moveSet{})

	if err == nil || !strings.Contains(err.Error(), "is a directory") {
		t.Errorf("the refusal is %v", err)
	}
}
