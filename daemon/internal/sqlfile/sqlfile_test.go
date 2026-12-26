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
	made, err := CreateWhole(context.Background(), path, "", func(ctx context.Context, db *sql.DB) error {
		if err := fillNotes(ctx, db); err != nil {
			return err
		}
		_, whileFilling = os.Stat(path)
		return nil
	})

	// Assert
	if err != nil || !made || !errors.Is(whileFilling, fs.ErrNotExist) {
		t.Fatalf("CreateWhole = (%v, %v), with the path found %v while it filled; want it made, and no file there yet", made, err, whileFilling)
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
	made, err := CreateWhole(context.Background(), path, "", func(ctx context.Context, db *sql.DB) error {
		return errors.Join(fillNotes(ctx, db), refused)
	})

	// Assert
	if made || !errors.Is(err, refused) {
		t.Fatalf("CreateWhole = (%v, %v), want the fill's own error", made, err)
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
			made, err := CreateWhole(context.Background(), path, "", fillNotes)

			// Assert
			if err != nil || !made {
				t.Fatalf("CreateWhole = (%v, %v), want it made", made, err)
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
	made, err := CreateWhole(context.Background(), path, "_pragma=synchronous(OFF)", func(ctx context.Context, db *sql.DB) error {
		return db.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&synchronous)
	})

	// Assert
	if err != nil || !made || synchronous != 0 {
		t.Fatalf("CreateWhole = (%v, %v) filling at synchronous %d, want 0 (OFF)", made, err, synchronous)
	}
}

func TestCreateWholeNamesWhatItCouldNotDo(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, dir string)
		// at is the database's name in the directory.
		at   string
		fill func(ctx context.Context, db *sql.DB) error
		want string
	}{
		{name: "a directory that is not there", at: "gone/state.db", want: "hold the directory"},
		{name: "a leftover it cannot clear", at: "state.db", want: "clear a half-made",
			arrange: func(t *testing.T, dir string) { mkdirWithEntry(t, filepath.Join(dir, ".state.db.building")) }},
		{name: "a sidecar it cannot clear", at: "state.db", want: "clear what stands beside",
			arrange: func(t *testing.T, dir string) { mkdirWithEntry(t, filepath.Join(dir, "state.db-wal")) }},
		{name: "a build with no file to move", at: "state.db", want: "move the filled database",
			fill: func(context.Context, *sql.DB) error { return nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			if tt.arrange != nil {
				tt.arrange(t, dir)
			}
			fill := fillNotes
			if tt.fill != nil {
				fill = tt.fill
			}

			// Act
			made, err := CreateWhole(context.Background(), filepath.Join(dir, tt.at), "", fill)

			// Assert
			if made || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("CreateWhole = (%v, %v), want an error saying %q", made, err, tt.want)
			}
		})
	}
}

// A CALLER THAT COMES WHILE ANOTHER FILLS WAITS FOR IT, and then keeps the file
// the other made. Without the lock the second would clear the first's build and
// the first would move the second's half-filled one to the path.
func TestCreateWholeWaitsForAnothersMakingAndKeepsItsFile(t *testing.T) {
	// Arrange: a second caller, started while the first is filling.
	path := filepath.Join(t.TempDir(), "state.db")
	type answer struct {
		made bool
		err  error
	}
	second := make(chan answer, 1)
	secondFilled := false

	// Act
	made, err := CreateWhole(context.Background(), path, "", func(ctx context.Context, db *sql.DB) error {
		// The directory's lock is this call's: a caller that will not wait
		// gets nothing.
		ended, end := context.WithCancel(ctx)
		end()
		if made, err := CreateWhole(ended, path, "", fillNotes); made || !errors.Is(err, context.Canceled) {
			t.Errorf("CreateWhole during another's = (%v, %v), want it cut while it waited", made, err)
		}
		go func() {
			made, err := CreateWhole(context.WithoutCancel(ctx), path, "", func(context.Context, *sql.DB) error {
				secondFilled = true
				return errors.New("filled a second time")
			})
			second <- answer{made, err}
		}()
		return fillNotes(ctx, db)
	})
	got := <-second

	// Assert
	if err != nil || !made {
		t.Fatalf("the first CreateWhole = (%v, %v), want it made", made, err)
	}
	if got.made || got.err != nil || secondFilled {
		t.Fatalf("the second CreateWhole = (%v, %v), filled %v; want the first's file kept", got.made, got.err, secondFilled)
	}
	if body := note(t, path); body != "whole" {
		t.Fatalf("the database holds %q, want the first's row", body)
	}
}

// mkdirWithEntry makes DIR a directory os.Remove refuses.
func mkdirWithEntry(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "entry"), 0o700); err != nil {
		t.Fatal(err)
	}
}
