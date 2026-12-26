package db

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// orphanedLog is the path of a database whose log alone is left, with one row.
func orphanedLog(t *testing.T) (path string) {
	t.Helper()
	path = killedDatabase(t, `CREATE TABLE t (a)`)
	if err := os.Remove(path); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	return path
}

func TestAStartNeverLosesALogWithoutItsDatabase(t *testing.T) {
	for _, tt := range []struct {
		name  string
		leave func(t *testing.T, path string)
	}{
		{"the database is missing", func(*testing.T, string) {}},
		{"the database is empty", func(t *testing.T, path string) {
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
		}},
		{"the database is one byte, which SQLite takes for empty", func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
		}},
		{"another database is set aside", func(t *testing.T, path string) { writeFile(t, path+asideAtTestNow+"-wal") }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := orphanedLog(t)
			tt.leave(t, path)
			before := filesBeside(t, path)

			// Act
			s, err := refusedOpen(t, path)

			// Assert
			if !errors.Is(err, errLogWithoutDatabase) || !errors.Is(err, ErrStorage) {
				t.Errorf("Open = %v, want errLogWithoutDatabase", err)
			}
			if after := filesBeside(t, path); !maps.Equal(after, before) {
				t.Error("the files are no longer what they were, byte for byte")
			}
			s.assertOnlyError(t, "its log still holds records")
		})
	}
}

// withoutLog makes a database that is not in WAL mode, as a kept file is.
func withoutLog(t *testing.T, path string) {
	t.Helper()
	pool, err := openPool("file:"+path+"?_pragma=synchronous(OFF)", 1, "a database without a log")
	if err != nil {
		t.Fatalf("openPool: %v", err)
	}
	defer pool.Close() //nolint:errcheck // test teardown
	if _, err := pool.Exec(`CREATE TABLE kept (a)`); err != nil {
		t.Fatalf("CREATE TABLE: %v", err)
	}
}

// walFrames reports whether the log of the database at path holds a frame.
func walFrames(t *testing.T, path string) bool {
	t.Helper()
	info, err := os.Stat(path + "-wal")
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	return info.Size() > walHeaderBytes
}

// A power cut may keep a log's frames and lose the database's mode, unless the mode
// is on the drive first. The next start would take that log for a stranger's.
func TestAStartHasTheWALModeOnTheDriveBeforeTheLogHasAFrame(t *testing.T) {
	broken := errors.New("the drive said no")
	for _, tt := range []struct {
		name string
		// there makes the database the start finds.
		there func(t *testing.T, path string)
		// failing is the flush that fails, counted from one.
		failing int
		want    []string
	}{
		{"a new database", func(*testing.T, string) {}, 0, []string{"store.db", "the directory"}},
		{"a database that has left WAL mode", func(t *testing.T, path string) {
			if err := os.Rename(closedStore(t), path); err != nil {
				t.Fatalf("Rename: %v", err)
			}
			pool, err := openPool("file:"+path+"?_pragma=synchronous(OFF)&_pragma=journal_mode(DELETE)", 1, "a database that leaves WAL mode")
			if err != nil {
				t.Fatalf("openPool: %v", err)
			}
			if err := pool.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
		}, 0, []string{"store.db", "the directory"}},
		{"the file cannot be flushed", func(*testing.T, string) {}, 1, []string{"store.db"}},
		{"the names cannot be flushed", func(*testing.T, string) {}, 2, []string{"store.db", "the directory"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "store.db")
			tt.there(t, path)
			s, log := newSink(t)
			files := realRewriteFiles(true)
			var flushed []string
			files.flush = func(f *os.File) error {
				name := filepath.Base(f.Name())
				if f.Name() == filepath.Dir(path) {
					name = "the directory"
				}
				flushed = append(flushed, name)
				if left, err := leftWALMode(path); left || err != nil || walFrames(t, path) {
					t.Errorf("flushing %s: the database is out of WAL mode (%v), or its log holds frames", name, err)
				}
				if len(flushed) == tt.failing {
					return broken
				}
				return nil
			}

			// Act
			d, err := OpenWithOptions(path, log, Options{unsynced: true, files: &files, Now: func() int64 { return testNow }})

			// Assert
			if !slices.Equal(flushed, tt.want) {
				t.Errorf("flushed %q, want %q", flushed, tt.want)
			}
			if tt.failing == 0 {
				if err != nil {
					t.Fatalf("OpenWithOptions: %v", err)
				}
				if err := d.Close(); err != nil {
					t.Fatalf("Close: %v", err)
				}
				return
			}
			if !errors.Is(err, broken) || !errors.Is(err, ErrStorage) {
				t.Fatalf("OpenWithOptions = %v, want %v", err, broken)
			}
			s.assertLogged(t, "error", "making the WAL mode last")
		})
	}
}

// A person who gives the kept file the live name, beside the log the live file
// left, would have that log written into the one file with every record.
func TestALogIsNeverReplayedIntoAnotherDatabase(t *testing.T) {
	// Arrange
	path := orphanedLog(t)
	withoutLog(t, path+keptFileSuffix)
	if err := os.Rename(path+keptFileSuffix, path); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	before := filesBeside(t, path)

	// Act
	s, err := refusedOpen(t, path)

	// Assert
	if !errors.Is(err, errLogOfAnother) || !errors.Is(err, ErrStorage) {
		t.Errorf("Open = %v, want errLogOfAnother", err)
	}
	if after := filesBeside(t, path); !maps.Equal(after, before) {
		t.Error("the files are no longer what they were, byte for byte")
	}
	s.assertOnlyError(t, "keep that log, but move it away")
}

func TestADatabaseWhoseHeaderCannotBeReadStopsTheStart(t *testing.T) {
	// Arrange
	path := killedDatabase(t, `CREATE TABLE t (a)`)
	if err := os.Chmod(path, 0); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	s, log := newSink(t)

	// Act
	err := checkLog(path, log, os.Remove)

	// Assert
	if !errors.Is(err, os.ErrPermission) || !errors.Is(err, ErrStorage) {
		t.Fatalf("checkLog = %v, want the refused read", err)
	}
	s.assertLogged(t, "error", "reading the database's header")
}

func TestALogWithoutFramesOrWithADatabaseStopsNoStart(t *testing.T) {
	for _, tt := range []struct {
		name  string
		leave func(t *testing.T, path string)
	}{
		{"nothing at all", func(*testing.T, string) {}},
		{"a log with its header alone", func(t *testing.T, path string) {
			if err := os.WriteFile(path+"-wal", make([]byte, walHeaderBytes), 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
		}},
		{"a log beside a file that is no database", func(t *testing.T, path string) {
			writeFile(t, path)
			if err := os.WriteFile(path+"-wal", make([]byte, 100), 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
		}},
		{"a database that has left WAL mode, without a log", func(t *testing.T, path string) { withoutLog(t, path) }},
		{"a database with its log", func(t *testing.T, path string) {
			from := killedDatabase(t, `CREATE TABLE t (a)`)
			for _, suffix := range []string{"", "-wal"} {
				if err := os.Rename(from+suffix, path+suffix); err != nil {
					t.Fatalf("Rename: %v", err)
				}
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "store.db")
			tt.leave(t, path)
			before := filesBeside(t, path)
			_, log := newSink(t)

			// Act
			err := checkLog(path, log, os.Remove)

			// Assert
			if err != nil {
				t.Fatalf("checkLog = %v", err)
			}
			if after := filesBeside(t, path); !maps.Equal(after, before) {
				t.Error("the files changed")
			}
		})
	}
}

// A store that dies between the names of a database it sets aside leaves the log
// under both, and the next start must not take that for a loss.
func TestTheOldNameOfALogSetAsideIsRemoved(t *testing.T) {
	refused := errors.New("not permitted")
	for _, tt := range []struct {
		name   string
		remove func(string) error
		want   error
		there  bool
		level  string
		says   string
	}{
		{"removed", os.Remove, nil, false, "info", "removed the old name of the log set aside as store.db" + asideAtTestNow + "-wal"},
		{"not to be removed", func(string) error { return refused }, refused, true, "error", refused.Error()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := orphanedLog(t)
			if err := os.Link(path+"-wal", path+asideAtTestNow+"-wal"); err != nil {
				t.Fatalf("Link: %v", err)
			}
			s, log := newSink(t)

			// Act
			err := checkLog(path, log, tt.remove)

			// Assert
			if !errors.Is(err, tt.want) {
				t.Fatalf("checkLog = %v, want %v", err, tt.want)
			}
			if exists(t, path+"-wal") != tt.there || !exists(t, path+asideAtTestNow+"-wal") {
				t.Error("the wrong name of the log is left")
			}
			s.assertLogged(t, tt.level, tt.says)
		})
	}
}

func TestALogOrDatabaseThatCannotBeLookedForStopsTheStart(t *testing.T) {
	// Arrange: a file where the directory should be.
	file := filepath.Join(t.TempDir(), "file")
	writeFile(t, file)
	s, log := newSink(t)

	// Act
	err := checkLog(filepath.Join(file, "store.db"), log, os.Remove)

	// Assert
	if err == nil || !errors.Is(err, ErrStorage) {
		t.Fatalf("checkLog = %v, want an ErrStorage", err)
	}
	s.assertLogged(t, "error", "looking for the database's log")
}

// A start that died between the two would otherwise refuse to begin for a log
// nobody wants.
func TestASupersededDatabasesLogGoesBeforeTheDatabase(t *testing.T) {
	// Arrange: a directory with something in it cannot be removed.
	path := filepath.Join(t.TempDir(), "store.db")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	writeFile(t, filepath.Join(path, "in-the-way"))
	writeFile(t, path+"-wal")
	writeFile(t, path+keptFileSuffix)

	// Act
	err := removeDatabaseFiles(path)

	// Assert
	if err == nil {
		t.Fatal("removeDatabaseFiles answered no error")
	}
	if exists(t, path+"-wal") || exists(t, path+keptFileSuffix) {
		t.Error("the log or the kept file is still there")
	}
}
