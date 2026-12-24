package db

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// asideAtTestNow is what a database set aside at testNow has after its name.
const asideAtTestNow = ".set-aside-20231114T221320.000Z"

// killedDatabase stages a database as a process killed now leaves it: one row in
// the file, and a second one in its log alone.
func killedDatabase(t *testing.T, schema string) (path string) {
	t.Helper()
	live := filepath.Join(t.TempDir(), "live.db")
	open := func() *sql.DB {
		pool, err := openPool("file:"+live+"?_pragma=synchronous(OFF)&_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)", 1, "the database to stage")
		if err != nil {
			t.Fatalf("openPool: %v", err)
		}
		t.Cleanup(func() { pool.Close() }) //nolint:errcheck // test teardown
		return pool
	}
	exec := func(pool *sql.DB, statement string) {
		if _, err := pool.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	first := open()
	exec(first, schema+`; CREATE TABLE kept (says TEXT); INSERT INTO kept VALUES ('in the file')`)
	if err := first.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	exec(open(), `INSERT INTO kept VALUES ('in the log')`)
	path = filepath.Join(t.TempDir(), "store.db")
	for _, suffix := range []string{"", "-wal"} {
		body, err := os.ReadFile(live + suffix)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if err := os.WriteFile(path+suffix, body, 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}
	return path
}

func TestAStartSetsADatabaseItCannotServeAsideWithItsLog(t *testing.T) {
	newer := fmt.Sprintf(`CREATE TABLE schema_meta (version INTEGER NOT NULL); INSERT INTO schema_meta VALUES (%d)`, SchemaVersion+1)
	for _, tt := range []struct {
		name   string
		schema string
		// damageAt is where the file is damaged, and nowhere below 0.
		damageAt int64
		says     string
	}{
		{"a newer build's", newer, -1, fmt.Sprintf("version %d", SchemaVersion+1)},
		{"somebody else's", `CREATE TABLE somebody_elses (id)`, -1, "version 0"},
		// The byte that says what kind of page the schema's first one is.
		{"a damaged one", `CREATE TABLE somebody_elses (id)`, 100, "malformed"},
		{"one that no longer says it is a database", `CREATE TABLE somebody_elses (id)`, 0, "not a database"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := killedDatabase(t, tt.schema)
			whole := ""
			if tt.damageAt >= 0 {
				whole = overwrite(t, path, tt.damageAt, "\xff")
			}
			s, log := newSink(t)

			// Act
			d, err := OpenWithOptions(path, log, Options{unsynced: true, Now: func() int64 { return testNow }})

			// Assert: a new database serves.
			if err != nil {
				t.Fatalf("OpenWithOptions: %v", err)
			}
			t.Cleanup(func() { d.Close() }) //nolint:errcheck // test teardown
			writeOne(t, d, "a")
			// The other one is whole beside it, once its damage is mended.
			aside := path + asideAtTestNow
			info, err := os.Stat(aside)
			if err != nil {
				t.Fatalf("Stat: %v", err)
			}
			said := recordsAtLevel(t, s, "error")
			if len(said) != 1 || !strings.Contains(said[0], aside) || !strings.Contains(said[0], tt.says) || !strings.Contains(said[0], " bytes)") {
				t.Errorf("error records = %q, want one naming %s, its size and %q", said, aside, tt.says)
			}
			if info.Size() == 0 {
				t.Error("the database set aside is empty")
			}
			if whole != "" {
				overwrite(t, aside, tt.damageAt, whole)
			}
			pool, err := openPool("file:"+aside, 1, "the database set aside")
			if err != nil {
				t.Fatalf("openPool: %v", err)
			}
			defer pool.Close() //nolint:errcheck // test teardown
			var says string
			if err := pool.QueryRow(`SELECT group_concat(says, ' and ') FROM kept`).Scan(&says); err != nil || says != "in the file and in the log" {
				t.Errorf("the database set aside says %q, %v; want the row of its log too", says, err)
			}
		})
	}
}

// stagedFiles puts a database's files at a path, each saying which it is.
func stagedFiles(t *testing.T, suffixes ...string) (path string) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "store.db")
	for _, suffix := range suffixes {
		if err := os.WriteFile(path+suffix, []byte("body"+suffix), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}
	return path
}

func TestSetAsideMovesEveryFileOfTheDatabase(t *testing.T) {
	for _, tt := range []struct {
		name     string
		suffixes []string
		bytes    int64
		// opts of the last one flush the directory as a real store does.
		opts Options
	}{
		{"the database alone", []string{""}, 4, Options{unsynced: true}},
		{"with its log", []string{"", "-wal", "-shm"}, 20, Options{unsynced: true}},
		{"with its journal", []string{"", "-journal"}, 16, Options{unsynced: true}},
		{"flushed", []string{""}, 4, Options{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := stagedFiles(t, tt.suffixes...)
			want := map[string]string{}
			for _, suffix := range tt.suffixes {
				want["aside.db"+suffix] = "body" + suffix
			}

			// Act
			bytes, err := asideFilesFor(tt.opts).setAside(path, filepath.Join(filepath.Dir(path), "aside.db"))

			// Assert
			if err != nil || bytes != tt.bytes {
				t.Fatalf("setAside = %d bytes, %v; want %d", bytes, err, tt.bytes)
			}
			if got := filesBeside(t, path); !maps.Equal(got, want) {
				t.Fatalf("the files are %q, want %q", got, want)
			}
		})
	}
}

func TestADatabaseSetAsideNeverTakesANameInUse(t *testing.T) {
	// Arrange: the first name is a database's, and only a log is left of the
	// second.
	path := stagedFiles(t, "", "-wal", asideAtTestNow, asideAtTestNow+"-2-wal")
	s, log := newSink(t)

	// Act
	err := setAsideDatabase(log, path, testNow, errors.New("it is damaged"), asideFilesFor(Options{unsynced: true}))

	// Assert
	if err != nil {
		t.Fatalf("setAsideDatabase: %v", err)
	}
	want := map[string]string{
		"store.db" + asideAtTestNow:            "body" + asideAtTestNow,
		"store.db" + asideAtTestNow + "-2-wal": "body" + asideAtTestNow + "-2-wal",
		"store.db" + asideAtTestNow + "-3":     "body",
		"store.db" + asideAtTestNow + "-3-wal": "body-wal",
	}
	if got := filesBeside(t, path); !maps.Equal(got, want) {
		t.Fatalf("the files are %q, want %q", got, want)
	}
	s.assertLogged(t, "error", asideAtTestNow+"-3 (12 bytes)")
}

func TestADatabaseThatCannotBeSetAsideStaysWhereItIs(t *testing.T) {
	refused := errors.New("not permitted")
	// failNth makes the nth call fail.
	failNth := func(nth int, real func(string) error) func(string) error {
		calls := 0
		return func(name string) error {
			if calls++; calls == nth {
				return refused
			}
			return real(name)
		}
	}
	for _, tt := range []struct {
		name string
		fail func(*asideFiles)
		// left is every file afterwards, by its ending.
		left []string
	}{
		{"the old name of the log's index", func(f *asideFiles) {
			remove := f.remove
			f.remove = func(name string) error {
				if strings.HasSuffix(name, "store.db-shm") {
					return refused
				}
				return remove(name)
			}
		}, []string{"", "-wal", "-shm"}},
		{"the database's new name", func(f *asideFiles) { f.link = func(string, string) error { return refused } }, []string{"", "-wal"}},
		{"the log's new name", func(f *asideFiles) {
			link := f.link
			f.link = func(from, to string) error {
				if strings.HasSuffix(from, "-wal") {
					return refused
				}
				return link(from, to)
			}
		}, []string{"", "-wal"}},
		{"making the names last", func(f *asideFiles) { f.flush = func(*os.File) error { return refused } }, []string{"", "-wal"}},
		{"the database's old name", func(f *asideFiles) { f.remove = failNth(1, f.remove) }, []string{"", "-wal"}},
		// Whole under the new name, with a log in the way that has no database.
		{"the log's old name", func(f *asideFiles) { f.remove = failNth(2, f.remove) }, []string{"-wal", asideAtTestNow, asideAtTestNow + "-wal"}},
		// Whole under the old name, with a second name for the database alone.
		{"taking a new name back as well", func(f *asideFiles) {
			f.flush = func(*os.File) error { return refused }
			f.remove = failNth(1, f.remove)
		}, []string{"", "-wal", asideAtTestNow}},
		{"taking back a name whose log's name is taken", func(f *asideFiles) {
			link := f.link
			f.link = func(from, to string) error {
				if strings.HasSuffix(from, "-wal") {
					return os.ErrExist
				}
				return link(from, to)
			}
			f.remove = failNth(1, f.remove)
		}, []string{"", "-wal", asideAtTestNow}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			files := asideFilesFor(Options{unsynced: true})
			tt.fail(&files)
			staged := []string{"", "-wal"}
			if slices.Contains(tt.left, "-shm") {
				staged = append(staged, "-shm")
			}
			path := stagedFiles(t, staged...)
			s, log := newSink(t)
			cause := errors.New("it is damaged")

			// Act
			err := setAsideDatabase(log, path, testNow, cause, files)

			// Assert
			if !errors.Is(err, refused) || !errors.Is(err, cause) {
				t.Fatalf("setAsideDatabase = %v, want both causes", err)
			}
			want := map[string]string{}
			for _, suffix := range tt.left {
				want["store.db"+suffix] = "body" + strings.TrimPrefix(suffix, asideAtTestNow)
			}
			if got := filesBeside(t, path); !maps.Equal(got, want) {
				t.Errorf("the files are %q, want %q", got, want)
			}
			if said := recordsAtLevel(t, s, "error"); len(said) != 1 || !strings.Contains(said[0], refused.Error()) || !strings.Contains(said[0], cause.Error()) {
				t.Errorf("error records = %q, want one with both causes", said)
			}
		})
	}
}

func TestSettingAsideSaysWhenTheDirectoryCannotBeOpened(t *testing.T) {
	// Act
	err := asideFilesFor(Options{}).flushDirectory(filepath.Join(t.TempDir(), "missing", "store.db"))

	// Assert
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("flushDirectory = %v, want it not found", err)
	}
}
