// Package sqlfile makes a SQLite file that no other process ever finds
// half-made.
package sqlfile

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"

	"zettel/daemon/internal/recordlock"
)

// sidecars are the files SQLite keeps beside a database.
var sidecars = []string{"-wal", "-shm", "-journal"}

// CreateWhole makes the database PATH, holding what FILL writes, unless one
// stands there, and answers whether it made it. PRAGMAS are the DSN's own `_pragma=` parameters, joined by `&`, or
// empty.
//
// A FILE AT PATH IS A WHOLE ONE. SQLite makes its file before the file holds a
// table, so a process that waits for another's database and opens it as soon
// as it stands reads a file without tables. This one is filled at a name
// beside PATH and then moved there, so a fill that fails or dies leaves
// nothing at PATH, and the next call starts over.
//
// ONE CALLER AT A TIME, of any process, makes a file in PATH's directory: the
// kernel's lock on that directory is held throughout, and dies with its holder.
// So the name beside PATH can be a fixed one, whose leftovers the next call
// clears, and a caller that waited finds the file the other made.
func CreateWhole(ctx context.Context, path, pragmas string, fill func(context.Context, *sql.DB) error) (made bool, err error) {
	release, err := recordlock.HoldDirectory(ctx, filepath.Dir(path), func() {})
	if err != nil {
		return false, fmt.Errorf("sqlfile: hold the directory of %s: %w", path, err)
	}
	if release == nil {
		return false, fmt.Errorf("sqlfile: wait for another's making of a file beside %s: %w", path, context.Cause(ctx))
	}
	defer release()
	if _, err := os.Lstat(path); err == nil {
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("sqlfile: look for %s: %w", path, err)
	}
	if err := createHeld(ctx, path, pragmas, fill); err != nil {
		return false, err
	}
	return true, nil
}

// createHeld is CreateWhole's making of PATH, which does not stand, under the
// lock.
func createHeld(ctx context.Context, path, pragmas string, fill func(context.Context, *sql.DB) error) (err error) {
	building := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".building")
	if err := remove(append([]string{building}, beside(building)...)); err != nil {
		return fmt.Errorf("sqlfile: clear a half-made %s: %w", building, err)
	}
	// A ROLLBACK JOURNAL, NEVER A WAL, WHILE FILLING: one file is moved, so
	// all of it must be in that file when the connection closes.
	dsn := (&url.URL{Scheme: "file", Path: building}).String() + "?_txlock=immediate"
	if pragmas != "" {
		dsn += "&" + pragmas
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return fmt.Errorf("sqlfile: open %s: %w", building, err)
	}
	db.SetMaxOpenConns(1)
	defer func() {
		if err != nil {
			err = errors.Join(err, remove(append([]string{building}, beside(building)...)))
		}
	}()
	err = fill(ctx, db)
	if cerr := db.Close(); cerr != nil {
		err = errors.Join(err, fmt.Errorf("sqlfile: close %s: %w", building, cerr))
	}
	if err != nil {
		return err
	}
	// WHAT A DELETED DATABASE LEFT BESIDE ITS NAME GOES FIRST: SQLite would
	// read a WAL or a journal standing there into the new file.
	if err := remove(beside(path)); err != nil {
		return fmt.Errorf("sqlfile: clear what stands beside %s: %w", path, err)
	}
	if err := os.Rename(building, path); err != nil {
		return fmt.Errorf("sqlfile: move the filled database to %s: %w", path, err)
	}
	return nil
}

// beside is the sidecars of the database at PATH.
func beside(path string) []string {
	out := make([]string, 0, len(sidecars))
	for _, suffix := range sidecars {
		out = append(out, path+suffix)
	}
	return out
}

// remove removes every one of PATHS that stands.
func remove(paths []string) error {
	var errs []error
	for _, p := range paths {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
