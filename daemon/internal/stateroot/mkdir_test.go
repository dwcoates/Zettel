package stateroot

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestMkdirBelow(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, base string)
		wantErr bool
	}{
		{name: "every missing directory below the base is made", arrange: func(*testing.T, string) {}},
		{name: "a directory that stands is taken", arrange: func(t *testing.T, base string) {
			if err := os.MkdirAll(filepath.Join(base, "a", "b"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a base that is gone is refused and stays gone", wantErr: true, arrange: func(t *testing.T, base string) {
			if err := os.Remove(base); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a file in the way is refused", wantErr: true, arrange: func(t *testing.T, base string) {
			if err := os.MkdirAll(filepath.Join(base, "a"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(base, "a", "b"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			base := filepath.Join(t.TempDir(), "root")
			if err := os.Mkdir(base, 0o755); err != nil {
				t.Fatal(err)
			}
			tt.arrange(t, base)
			dir := filepath.Join(base, "a", "b")
			_, beforeErr := os.Stat(base)

			// Act.
			err := MkdirBelow(base, dir, 0o755)

			// Assert.
			if (err != nil) != tt.wantErr {
				t.Fatalf("MkdirBelow = %v, want an error: %v", err, tt.wantErr)
			}
			if _, afterErr := os.Stat(base); errors.Is(beforeErr, fs.ErrNotExist) != errors.Is(afterErr, fs.ErrNotExist) {
				t.Fatalf("the base stood before as %v and after as %v", beforeErr, afterErr)
			}
			if !tt.wantErr {
				if info, err := os.Stat(dir); err != nil || !info.IsDir() {
					t.Fatalf("dir = (%v, %v), want a directory", info, err)
				}
			}
		})
	}
}

func TestMkdirBelowPanicsOnADirectoryOutsideItsBase(t *testing.T) {
	tests := []struct{ name, base, dir string }{
		{name: "the base itself", base: "/a/b", dir: "/a/b"},
		{name: "the base's parent", base: "/a/b", dir: "/a"},
		{name: "a sibling", base: "/a/b", dir: "/a/c"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Assert.
			defer func() {
				if recover() == nil {
					t.Fatal("MkdirBelow did not panic")
				}
			}()

			// Act.
			_ = MkdirBelow(tt.base, tt.dir, 0o755)
		})
	}
}
