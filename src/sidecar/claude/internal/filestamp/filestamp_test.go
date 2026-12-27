package filestamp

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func stat(t *testing.T, path string) fs.FileInfo {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAStampMovesWithWhatItStamps(t *testing.T) {
	past := time.Unix(1_700_000_000, 0)
	tests := []struct {
		name   string
		of     string
		change func(t *testing.T, dir string)
		moves  bool
	}{
		{name: "nothing happened", of: "f", change: func(*testing.T, string) {}},
		{name: "a file grew", of: "f", moves: true, change: func(t *testing.T, dir string) { write(t, filepath.Join(dir, "f"), "longer") }},
		{name: "a directory gained an entry", of: ".", moves: true, change: func(t *testing.T, dir string) { write(t, filepath.Join(dir, "g"), "") }},
		{
			name: "a file of the same size and time took its place", of: "f", moves: true,
			change: func(t *testing.T, dir string) {
				write(t, filepath.Join(dir, "g"), "x")
				if err := os.Chtimes(filepath.Join(dir, "g"), past, past); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(filepath.Join(dir, "g"), filepath.Join(dir, "f")); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "a directory gained an entry under a restored time", of: ".", moves: true,
			change: func(t *testing.T, dir string) {
				write(t, filepath.Join(dir, "g"), "")
				if err := os.Chtimes(dir, past, past); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			dir := t.TempDir()
			write(t, filepath.Join(dir, "f"), "x")
			for _, path := range []string{filepath.Join(dir, "f"), dir} {
				if err := os.Chtimes(path, past, past); err != nil {
					t.Fatal(err)
				}
			}
			before := Of(stat(t, filepath.Join(dir, tt.of)))

			// Act.
			tt.change(t, dir)

			// Assert.
			if moved := Of(stat(t, filepath.Join(dir, tt.of))) != before; moved != tt.moves {
				t.Fatalf("the stamp moved = %t, want %t", moved, tt.moves)
			}
		})
	}
}

func TestSettledBy(t *testing.T) {
	const at = int64(1_700_000_000_000_000_000)
	look := time.Unix(0, at)
	margin := int64(Margin)
	tests := []struct {
		name         string
		mtime, ctime int64
		want         bool
	}{
		{name: "changed long before the look", mtime: at - 2*margin, ctime: at - 2*margin, want: true},
		{name: "changed just over the margin before", mtime: at - margin - 1, ctime: at - margin - 1, want: true},
		{name: "changed exactly the margin before", mtime: at - margin, ctime: at - margin},
		{name: "written within the margin", mtime: at - 1, ctime: at - 2*margin},
		{name: "changed within the margin under a restored time", mtime: at - 2*margin, ctime: at - 1},
		{name: "changed after the look", mtime: at + 1, ctime: at + 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act and Assert.
			if got := (Stamp{mtime: tt.mtime, ctime: tt.ctime}).SettledBy(look); got != tt.want {
				t.Fatalf("SettledBy = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestTheZeroStampIsSettled(t *testing.T) {
	// It stands for nothing being there, which any file that appears moves.
	if !(Stamp{}).SettledBy(time.Now()) {
		t.Fatal("the zero stamp is not settled")
	}
}

type foreignInfo struct{ fs.FileInfo }

func (foreignInfo) Name() string { return "foreign" }
func (foreignInfo) Sys() any     { return nil }

func TestAStatOfNoUnixFilesystemPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("Of read a stamp out of a stat that carries none")
		}
	}()
	Of(foreignInfo{})
}
