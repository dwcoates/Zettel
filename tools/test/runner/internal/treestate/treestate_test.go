package treestate

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// tree makes a checkout holding a.go, dir/b.go and an empty cache directory.
func tree(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(repo, "a.go"), "package a")
	write(t, filepath.Join(repo, "dir", "b.go"), "package b")
	if err := os.Mkdir(filepath.Join(repo, "cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	return repo
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func take(t *testing.T, repo string, files ...string) State {
	t.Helper()
	s, err := Take(repo, files)
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	return s
}

// clockMovesOn returns once the file system stamps a write later than one made
// as it was called, so a change right after a state never bears its times.
func clockMovesOn(t *testing.T) {
	t.Helper()
	probe := filepath.Join(t.TempDir(), "probe")
	stampOf := func() int64 {
		write(t, probe, "x")
		st, err := read(probe)
		if err != nil {
			t.Fatal(err)
		}
		return st.changed
	}
	first := stampOf()
	for range 1_000_000 {
		if stampOf() > first {
			return
		}
	}
	t.Fatal("the file system's clock never moved on")
}

func TestChangedNamesEveryPathThatDiffers(t *testing.T) {
	tests := []struct {
		name   string
		change func(t *testing.T, repo string)
		// later are the files listed the second time; nil is the first list.
		later []string
		want  []string
	}{
		{name: "nothing changed", change: func(*testing.T, string) {}},
		{name: "an edited file", want: []string{"a.go"}, change: func(t *testing.T, repo string) { write(t, filepath.Join(repo, "a.go"), "package aa") }},
		{name: "a file restored to its bytes and its modification time", want: []string{"a.go"}, change: func(t *testing.T, repo string) {
			path := filepath.Join(repo, "a.go")
			info, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			write(t, path, "package x")
			write(t, path, "package a")
			if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a changed mode", want: []string{"dir/b.go"}, change: func(t *testing.T, repo string) {
			if err := os.Chmod(filepath.Join(repo, "dir", "b.go"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a file replaced by one of the same bytes", want: []string{"./", "a.go"}, change: func(t *testing.T, repo string) {
			write(t, filepath.Join(repo, "new"), "package a")
			if err := os.Rename(filepath.Join(repo, "new"), filepath.Join(repo, "a.go")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a listed file deleted from the checkout", want: []string{"./", "a.go"}, change: func(t *testing.T, repo string) {
			if err := os.Remove(filepath.Join(repo, "a.go")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a listed file whose directory became a file", want: []string{"./", "dir/", "dir/b.go"}, change: func(t *testing.T, repo string) {
			if err := os.RemoveAll(filepath.Join(repo, "dir")); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(repo, "dir"), "a file")
		}},
		{name: "a file no longer listed", change: func(*testing.T, string) {}, later: []string{"a.go"}, want: []string{"dir/", "dir/b.go"}},
		{name: "a new file", later: []string{"a.go", "c.go", "dir/b.go"}, want: []string{"./", "c.go"}, change: func(t *testing.T, repo string) { write(t, filepath.Join(repo, "c.go"), "package c") }},
		{name: "a file that came and went", want: []string{"dir/"}, change: func(t *testing.T, repo string) {
			path := filepath.Join(repo, "dir", "go.mod")
			write(t, path, "module hidden")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a directory renamed away and back", want: []string{"./", "dir/"}, change: func(t *testing.T, repo string) {
			dir, away := filepath.Join(repo, "dir"), filepath.Join(repo, "away")
			if err := errors.Join(os.Rename(dir, away), os.Rename(away, dir)); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "an unlisted file beside the sources", want: []string{"dir/"}, change: func(t *testing.T, repo string) { write(t, filepath.Join(repo, "dir", "ignored"), "state") }},
		{name: "a file written in a directory that holds no listed one", change: func(t *testing.T, repo string) { write(t, filepath.Join(repo, "cache", "x"), "state") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			repo := tree(t)
			before := take(t, repo, "a.go", "dir/b.go")
			clockMovesOn(t)
			tt.change(t, repo)
			later := tt.later
			if later == nil {
				later = []string{"a.go", "dir/b.go"}
			}

			// Act
			got := before.Changed(take(t, repo, later...))

			// Assert
			if !slices.Equal(got, tt.want) {
				t.Fatalf("Changed() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestALinksStateIsItsOwn(t *testing.T) {
	// Arrange: a link to a file outside the list, which then changes.
	repo := tree(t)
	if err := os.Symlink("a.go", filepath.Join(repo, "link")); err != nil {
		t.Fatal(err)
	}
	before := take(t, repo, "link")
	write(t, filepath.Join(repo, "a.go"), "package changed")

	// Act
	got := before.Changed(take(t, repo, "link"))

	// Assert
	if len(got) != 0 {
		t.Fatalf("Changed() = %v, want none: what the link names is listed on its own", got)
	}
}

func TestAFileThatCannotBeReadIsAnError(t *testing.T) {
	// Arrange: a name longer than the file system takes.
	repo := tree(t)

	// Act
	_, err := Take(repo, []string{"a.go", strings.Repeat("x", 300)})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "read the state of "+repo) {
		t.Fatalf("Take() err = %v, want it to name the checkout", err)
	}
}

func TestStampHoldsTheModificationTime(t *testing.T) {
	// Arrange
	repo := tree(t)
	at := time.Date(2026, 12, 24, 1, 2, 3, 4000, time.UTC)
	if err := os.Chtimes(filepath.Join(repo, "a.go"), at, at); err != nil {
		t.Fatal(err)
	}

	// Act
	got := take(t, repo, "a.go").paths["a.go"]

	// Assert
	if got.modified != at.UnixNano() {
		t.Fatalf("stamp = %+v, want its modification time %v", got, at)
	}
}

func TestIsDir(t *testing.T) {
	// Arrange
	tests := []struct {
		path string
		want bool
	}{{"a.go", false}, {"dir/", true}, {Root, true}}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			// Act
			got := IsDir(tt.path)

			// Assert
			if got != tt.want {
				t.Fatalf("IsDir(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}
