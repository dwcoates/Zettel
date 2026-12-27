package disk

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

func TestGone(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "no error", err: nil},
		{name: "nothing at the path", err: &fs.PathError{Op: "stat", Path: "/x", Err: syscall.ENOENT}, want: true},
		{name: "an ancestor that is no directory", err: fmt.Errorf("list: %w", syscall.ENOTDIR), want: true},
		{name: "a full file table", err: syscall.ENFILE},
		{name: "a refused read", err: syscall.EACCES},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act and Assert.
			if got := Gone(tt.err); got != tt.want {
				t.Fatalf("Gone(%v) = %t, want %t", tt.err, got, tt.want)
			}
		})
	}
}

func TestNoDir(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	refused := &fs.PathError{Op: "stat", Path: dir, Err: syscall.EACCES}
	tests := []struct {
		name string
		stat func() (fs.FileInfo, error)
		want bool
	}{
		{name: "a directory", stat: func() (fs.FileInfo, error) { return os.Stat(dir) }},
		{name: "a file", stat: func() (fs.FileInfo, error) { return os.Stat(file) }, want: true},
		{name: "nothing at the path", stat: func() (fs.FileInfo, error) { return os.Stat(file + "-missing") }, want: true},
		{name: "a path beneath a file", stat: func() (fs.FileInfo, error) { return os.Stat(filepath.Join(file, "below")) }, want: true},
		{name: "a refused stat", stat: func() (fs.FileInfo, error) { return nil, refused }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act and Assert.
			if got := NoDir(tt.stat()); got != tt.want {
				t.Fatalf("NoDir = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestReadNamesAnswersEveryNameInOrder(t *testing.T) {
	// Arrange.
	dir := t.TempDir()
	for _, name := range []string{"b", "a", "c"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Act.
	names, err := OS{}.ReadNames(dir)

	// Assert.
	if err != nil || !slices.Equal(names, []string{"a", "b", "c"}) {
		t.Fatalf("ReadNames = %v, %v, want a b c", names, err)
	}
}

func TestReadNamesFailsAsAListingDoes(t *testing.T) {
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"nothing there": file + "-missing", "not a directory": file} {
		t.Run(name, func(t *testing.T) {
			// Act.
			_, err := OS{}.ReadNames(path)

			// Assert.
			var at *fs.PathError
			if !Gone(err) || !errors.As(err, &at) || at.Path != path {
				t.Fatalf("ReadNames = %v, want a gone path naming %s", err, path)
			}
		})
	}
}
