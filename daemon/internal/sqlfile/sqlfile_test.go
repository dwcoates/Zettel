package sqlfile

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fillNotes gives a database one table holding one row.
func fillNotes(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `CREATE TABLE notes (body TEXT); INSERT INTO notes VALUES ('whole')`)
	return err
}

// note reads fillNotes' row out of the database at PATH.
func note(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var body string
	if err := db.QueryRow(`SELECT body FROM notes`).Scan(&body); err != nil {
		t.Fatalf("read the row of %s: %v", path, err)
	}
	return body
}

// names is every entry of DIR.
func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestCreateWholeShowsNothingAtThePathUntilItIsFilled(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "state.db")
	var whileFilling error

	// Act
	err := CreateWhole(context.Background(), path, "", func(ctx context.Context, db *sql.DB) error {
		if err := fillNotes(ctx, db); err != nil {
			return err
		}
		_, whileFilling = os.Stat(path)
		return nil
	})

	// Assert
	if err != nil || !errors.Is(whileFilling, fs.ErrNotExist) {
		t.Fatalf("CreateWhole = %v, with the path found %v while it filled; want no file there yet", err, whileFilling)
	}
	if got := note(t, path); got != "whole" {
		t.Fatalf("the database holds %q, want its row", got)
	}
	if got := names(t, filepath.Dir(path)); !slices.Equal(got, []string{"state.db"}) {
		t.Fatalf("the directory holds %v, want the database alone", got)
	}
}

func TestCreateWholeLeavesNothingOfAFillThatFails(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "state.db")
	refused := errors.New("refused")

	// Act
	err := CreateWhole(context.Background(), path, "", func(ctx context.Context, db *sql.DB) error {
		return errors.Join(fillNotes(ctx, db), refused)
	})

	// Assert
	if !errors.Is(err, refused) {
		t.Fatalf("CreateWhole = %v, want the fill's own error", err)
	}
	if got := names(t, filepath.Dir(path)); len(got) != 0 {
		t.Fatalf("the directory holds %v, want nothing", got)
	}
}

func TestCreateWholeStartsOverWhatACrashLeft(t *testing.T) {
	tests := []struct {
		name string
		left string
	}{
		{"a half-made build", ".state.db.building"},
		{"a half-made build's journal", ".state.db.building-journal"},
		{"a deleted database's write-ahead log", "state.db-wal"},
		{"a deleted database's shared memory", "state.db-shm"},
		{"a deleted database's journal", "state.db-journal"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			path := filepath.Join(dir, "state.db")
			if err := os.WriteFile(filepath.Join(dir, tt.left), []byte("left behind"), 0o600); err != nil {
				t.Fatal(err)
			}

			// Act
			err := CreateWhole(context.Background(), path, "", fillNotes)

			// Assert
			if err != nil {
				t.Fatalf("CreateWhole = %v", err)
			}
			if got := names(t, dir); !slices.Equal(got, []string{"state.db"}) || note(t, path) != "whole" {
				t.Fatalf("the directory holds %v, want the new database alone", got)
			}
		})
	}
}

func TestCreateWholeOpensWithTheCallersPragmas(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "state.db")
	synchronous := -1

	// Act
	err := CreateWhole(context.Background(), path, "_pragma=synchronous(OFF)", func(ctx context.Context, db *sql.DB) error {
		return db.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&synchronous)
	})

	// Assert
	if err != nil || synchronous != 0 {
		t.Fatalf("CreateWhole = %v filling at synchronous %d, want 0 (OFF)", err, synchronous)
	}
}

func TestCreateWholeNamesWhatItCouldNotDo(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, dir string)
		want    string
	}{
		{"a leftover it cannot clear", func(t *testing.T, dir string) { mkdirWithEntry(t, filepath.Join(dir, ".state.db.building")) }, "clear a half-made"},
		{"a sidecar it cannot clear", func(t *testing.T, dir string) { mkdirWithEntry(t, filepath.Join(dir, "state.db-wal")) }, "clear what stands beside"},
		{"a path it cannot move to", func(t *testing.T, dir string) { mkdirWithEntry(t, filepath.Join(dir, "state.db")) }, "move the filled database"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			tt.arrange(t, dir)

			// Act
			err := CreateWhole(context.Background(), filepath.Join(dir, "state.db"), "", fillNotes)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("CreateWhole = %v, want an error saying %q", err, tt.want)
			}
		})
	}
}

// mkdirWithEntry makes DIR a directory os.Remove refuses.
func mkdirWithEntry(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "entry"), 0o700); err != nil {
		t.Fatal(err)
	}
}
