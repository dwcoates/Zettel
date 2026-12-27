package db

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func sameFunction(a, b any) bool {
	return reflect.ValueOf(a).Pointer() == reflect.ValueOf(b).Pointer()
}

// Sync asks macOS for F_FULLFSYNC. An ordinary fsync leaves the bytes in the
// drive's own cache, where a power cut loses them.
func TestAStoreFlushesTheNewFileToTheDriveItself(t *testing.T) {
	// Arrange and Act
	files := realRewriteFiles(false)

	// Assert
	if !sameFunction(files.flush, (*os.File).Sync) {
		t.Error("flush is not (*os.File).Sync")
	}
	if !sameFunction(files.sync, (*os.File).Sync) {
		t.Error("sync is not (*os.File).Sync")
	}
}

func TestTheStartClearsWhatAnUnfinishedRewriteLeft(t *testing.T) {
	for _, tt := range []struct {
		name string
		// leave puts files beside a closed store.
		leave      func(t *testing.T, path string)
		gone, kept []string
	}{
		{"the second file and its siblings", func(t *testing.T, path string) {
			for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
				writeFile(t, path+rewriteSuffix+suffix)
			}
		}, []string{rewriteSuffix, rewriteSuffix + "-wal", rewriteSuffix + "-shm", rewriteSuffix + "-journal"}, nil},
		{"the live file's second name", func(t *testing.T, path string) {
			if err := os.Link(path, path+keptFileSuffix); err != nil {
				t.Fatalf("Link: %v", err)
			}
		}, []string{keptFileSuffix}, nil},
		{"not the file kept from a finished rewrite", func(t *testing.T, path string) { writeFile(t, path+keptFileSuffix) }, nil, []string{keptFileSuffix}},
		{"not the marker of a rewrite that did not finish", func(t *testing.T, path string) { writeFile(t, path+rewriteAttemptSuffix) }, nil, []string{rewriteAttemptSuffix}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _ := newFileStore(t)
			writeOne(t, d, "a")
			if err := d.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			tt.leave(t, d.path)

			// Act
			back, _ := reopen(t, d.path)

			// Assert
			for _, suffix := range tt.gone {
				if exists(t, d.path+suffix) {
					t.Errorf("%s is still there", suffix)
				}
			}
			for _, suffix := range tt.kept {
				if !exists(t, d.path+suffix) {
					t.Errorf("%s is gone", suffix)
				}
			}
			if held := scalar[int](t, back, `SELECT count(*) FROM entry`); held != 1 {
				t.Errorf("the store holds %d entries, want 1", held)
			}
		})
	}
}

// writeFile makes a file that is no database, and as a log holds no frame. SQLite
// takes one of a single byte for an empty database.
func writeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("no database"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

func TestALeftoverThatCannotBeRemovedIsRecordedAndStopsTheStart(t *testing.T) {
	broken := errors.New("not permitted")
	for _, tt := range []struct {
		name  string
		leave func(t *testing.T, path string)
	}{
		{"the second file", func(t *testing.T, path string) { writeFile(t, path+rewriteSuffix) }},
		{"the live file's second name", func(t *testing.T, path string) {
			if err := os.Link(path, path+keptFileSuffix); err != nil {
				t.Fatalf("Link: %v", err)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "store.db")
			writeFile(t, path)
			tt.leave(t, path)
			s, log := newSink(t)
			files := realRewriteFiles(true)
			files.remove = func(string) error { return broken }

			// Act
			err := clearRewriteLeftovers(path, log, files)

			// Assert
			if !errors.Is(err, broken) {
				t.Fatalf("clearRewriteLeftovers = %v, want %v", err, broken)
			}
			s.assertLogged(t, "error", "clearing what an unfinished rewrite left behind failed: not permitted")
		})
	}
}

func TestFileAge(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "f")
	writeFile(t, path)
	at := time.UnixMilli(testNow).Add(-90 * time.Second)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	// Act
	age, there, err := fileAge(path, testNow)
	_, missing, missingErr := fileAge(path+"-missing", testNow)
	_, _, brokenErr := fileAge(filepath.Join(path, "below-a-file"), testNow)

	// Assert
	if err != nil || !there || age != 90*time.Second {
		t.Errorf("fileAge = %v, %t, %v; want 90s", age, there, err)
	}
	if missingErr != nil || missing {
		t.Errorf("fileAge of a missing file = %t, %v; want none and no error", missing, missingErr)
	}
	if brokenErr == nil {
		t.Error("fileAge of an unreadable path answered no error")
	}
}

func TestFreeBytes(t *testing.T) {
	// Act
	free, err := freeBytes(t.TempDir())
	_, missingErr := freeBytes(filepath.Join(t.TempDir(), "missing"))

	// Assert
	if err != nil || free <= 0 {
		t.Errorf("freeBytes = %d, %v", free, err)
	}
	if !errors.Is(missingErr, os.ErrNotExist) {
		t.Errorf("freeBytes of a missing directory = %v, want it not found", missingErr)
	}
}

// The second file may be whole, and then it is the last copy once somebody has
// removed the live one.
func TestTheSecondFileIsKeptWhileThereIsNoDatabase(t *testing.T) {
	for _, tt := range []struct {
		name  string
		leave func(t *testing.T, path string)
		want  error
	}{
		{"alone", func(*testing.T, string) {}, errSecondFileAlone},
		{"beside an empty database", func(t *testing.T, path string) {
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
		}, errSecondFileAlone},
		{"beside a link to an empty database", func(t *testing.T, path string) {
			target := filepath.Join(t.TempDir(), "elsewhere.db")
			if err := errors.Join(os.WriteFile(target, nil, 0o600), os.Symlink(target, path)); err != nil {
				t.Fatalf("linking to an empty database: %v", err)
			}
		}, errSecondFileAlone},
		{"beside the kept file", func(t *testing.T, path string) { writeFile(t, path+keptFileSuffix) }, errRecordsKept},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := closedStore(t)
			if err := os.Rename(path, path+rewriteSuffix); err != nil {
				t.Fatalf("Rename: %v", err)
			}
			tt.leave(t, path)
			before := filesBeside(t, path)

			// Act
			s, err := refusedOpen(t, path)

			// Assert
			if !errors.Is(err, tt.want) {
				t.Errorf("Open = %v, want %v", err, tt.want)
			}
			s.assertOnlyError(t, "the database is missing or empty", tt.want.Error())
			if after := filesBeside(t, path); !maps.Equal(after, before) {
				t.Error("the files are no longer what they were, byte for byte")
			}
		})
	}
}

// A store that served an empty database would look healthy on the day the kept
// file, with every record, is deleted.
func TestNoEmptyDatabaseIsServedWhileTheOldFileIsKept(t *testing.T) {
	for _, tt := range []struct {
		name string
		// leave puts in the live one's place what is there at the start.
		leave func(t *testing.T, path string)
		there bool
	}{
		{"no file", func(*testing.T, string) {}, false},
		{"an empty file, as sqlite3 leaves for a missing one", func(t *testing.T, path string) {
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
		}, true},
		{"a database without tables", func(t *testing.T, path string) {
			pool, err := openPool("file:"+path, 1, "a database without tables")
			if err != nil {
				t.Fatalf("openPool: %v", err)
			}
			defer pool.Close() //nolint:errcheck // test teardown
			if _, err := pool.Exec(`PRAGMA user_version=1`); err != nil {
				t.Fatalf("writing it: %v", err)
			}
		}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := closedStore(t)
			if err := os.Rename(path, path+keptFileSuffix); err != nil {
				t.Fatalf("Rename: %v", err)
			}
			tt.leave(t, path)

			// Act
			s, err := refusedOpen(t, path)

			// Assert
			if !errors.Is(err, errRecordsKept) {
				t.Errorf("Open = %v, want errRecordsKept", err)
			}
			s.assertOnlyError(t, "still holds the records")
			if exists(t, path) != tt.there || !exists(t, path+keptFileSuffix) {
				t.Error("the files are not what they were")
			}

			// And the kept file serves once it has the name.
			if err := os.Rename(path+keptFileSuffix, path); err != nil {
				t.Fatalf("Rename: %v", err)
			}
			back, _ := reopen(t, path)
			if held := scalar[int](t, back, `SELECT count(*) FROM entry`); held != 1 {
				t.Errorf("the store holds %d entries, want 1", held)
			}
		})
	}
}
