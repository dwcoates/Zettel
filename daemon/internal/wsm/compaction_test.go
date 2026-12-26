package wsm

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/lastdaemon/lastdaemontest"
)

// watchedQuerier is the compaction's connection with every statement shown to AT
// first, which fails the ones it answers an error for.
type watchedQuerier struct {
	connQuerier
	at func(statement string) error
}

func (w watchedQuerier) ExecContext(ctx context.Context, statement string, args ...any) (sql.Result, error) {
	if err := w.at(statement); err != nil {
		return nil, err
	}
	return w.connQuerier.ExecContext(ctx, statement, args...)
}

func (w watchedQuerier) QueryRowContext(ctx context.Context, statement string, args ...any) *sql.Row {
	if err := w.at(statement); err != nil {
		// Only the driver makes a row that carries an error.
		return w.connQuerier.QueryRowContext(ctx, `SELECT 1 FROM injected_failure`)
	}
	return w.connQuerier.QueryRowContext(ctx, statement, args...)
}

// watching shows AT every statement of a compaction.
func watching(at func(statement string) error) func(connQuerier) connQuerier {
	return func(q connQuerier) connQuerier { return watchedQuerier{connQuerier: q, at: at} }
}

// failingAt fails the compaction at the statement that begins with PREFIX.
func failingAt(prefix string, err error) func(connQuerier) connQuerier {
	return watching(func(statement string) error {
		if strings.HasPrefix(statement, prefix) {
			return err
		}
		return nil
	})
}

// grownStore is a store on a file as builds before the compaction left it: no
// incremental vacuuming, and hundreds of free pages. Its daemon is alone on it.
func grownStore(t *testing.T) (*store, *dlog.TestLogger) {
	t.Helper()
	s, log := fileStore(t)
	corrupt(t, s, `PRAGMA auto_vacuum = NONE; VACUUM`)
	fillFree(t, s, 600)
	if err := s.RecordAlone(context.Background(), lastdaemontest.Last(t, "self")); err != nil {
		t.Fatalf("RecordAlone: %v", err)
	}
	if space := spaceOf(t, s); space.Incremental || space.FreePages < 600 {
		t.Fatalf("the arranged file has %+v, want 600 free pages and no incremental vacuuming", space)
	}
	return s, log
}

// storedContents answers every object and row of S's file, by name: a rebuilt
// file lists its tables before its indexes.
func storedContents(t *testing.T, s *store) fileContents {
	t.Helper()
	contents, err := contentsOf(t.Context(), s.db())
	if err != nil {
		t.Fatalf("read the file: %v", err)
	}
	contents.Format = ""
	slices.SortFunc(contents.Objects, func(a, b schemaObject) int { return strings.Compare(a.Name, b.Name) })
	return contents
}

// requireWhole asserts that S's file passes SQLite's own check and holds WANT.
func requireWhole(t *testing.T, s *store, want fileContents) {
	t.Helper()
	if verdict := scalar[string](t, s, `PRAGMA integrity_check`); verdict != "ok" {
		t.Fatalf("integrity_check = %q, want ok", verdict)
	}
	if diff := contentsDiff(storedContents(t, s), want); diff != "" {
		t.Fatalf("the file no longer holds what it did: %s", diff)
	}
}

func requireNoError(t *testing.T, log *dlog.TestLogger) {
	t.Helper()
	if rec, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError}); ok {
		t.Fatalf("recorded %v at ERROR, want none", rec)
	}
}

func TestCompactGivesTheFreePagesBackAndTurnsIncrementalVacuumingOn(t *testing.T) {
	// Arrange
	s, log := grownStore(t)
	want, had := storedContents(t, s), spaceOf(t, s)

	// Act
	before, after, err := s.Compact(context.Background())

	// Assert
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	requireWhole(t, s, want)
	if before != had || after != spaceOf(t, s) {
		t.Fatalf("Compact answered %+v and %+v, want what the file had, %+v, and has, %+v", before, after, had, spaceOf(t, s))
	}
	if !after.Incremental || after.FreePages != 0 || after.LogBytes != 0 || after.Bytes() > before.LiveBytes()+after.PageSize*8 {
		t.Fatalf("the file has %+v after %+v, want its live pages alone, an empty log and incremental vacuuming", after, before)
	}
	if info, err := os.Stat(s.path); err != nil || info.Size() != after.Bytes() {
		t.Fatalf("the file is %v bytes, %v; want %d on the disk", info, err, after.Bytes())
	}
	rec, ok := recordFor(log, opCompact, "info", "compacted the state database")
	if !ok || rec.Context["file_bytes"] != before.Bytes() || rec.Context["free_bytes"] != before.FreeBytes() ||
		rec.Context["file_bytes_after"] != after.Bytes() || rec.Context["free_bytes_after"] != after.FreeBytes() || rec.Context["log_emptied"] != true {
		t.Fatalf("record = %v, want the file's space before and after", rec)
	}
	requireNoError(t, log)
}

func TestCompactWorksOnADatabaseInMemory(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	fillFree(t, s, 100)
	if err := s.RecordAlone(context.Background(), lastdaemontest.Last(t, "self")); err != nil {
		t.Fatalf("RecordAlone: %v", err)
	}
	want := storedContents(t, s)

	// Act
	_, after, err := s.Compact(context.Background())

	// Assert
	if err != nil || after.FreePages != 0 || !after.Incremental {
		t.Fatalf("Compact = %+v, %v; want no free page", after, err)
	}
	requireWhole(t, s, want)
}

func TestCompactIsRefusedUnlessThisDaemonWritesAlone(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T) (*store, *dlog.TestLogger)
		want    error
	}{
		{name: "it has not stated that it is alone", want: errNotAlone, arrange: fileStore},
		{name: "its handle is read-only", want: ErrReadOnly, arrange: func(t *testing.T) (*store, *dlog.TestLogger) {
			s, _ := fileStore(t)
			log := dlog.NewTestLogger()
			ro, err := OpenReadOnly(context.Background(), s.path, WithLogger(log))
			if err != nil {
				t.Fatalf("OpenReadOnly: %v", err)
			}
			t.Cleanup(func() { ro.Close() })
			return ro.(*store), log
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := tt.arrange(t)
			ran := false

			// Act
			_, _, err := s.compactThrough(context.Background(), watching(func(string) error { ran = true; return nil }))

			// Assert
			if !errors.Is(err, tt.want) || ran {
				t.Fatalf("Compact = %v, ran %v; want %v and nothing run", err, ran, tt.want)
			}
			if rec, ok := recordFor(log, opCompact, "error", "refused to compact the state database"); !ok || rec.Context["error"] != tt.want.Error() {
				t.Fatalf("records = %v, want the refusal at ERROR with its cause", log.Records())
			}
		})
	}
}

func TestACompactionThatFailsLeavesTheFileWhole(t *testing.T) {
	injected := errors.New("the disk gave up")
	tests := []struct{ name, at string }{
		{name: "as it asks for the mode", at: `PRAGMA auto_vacuum`},
		{name: "as it rebuilds the file", at: `VACUUM`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := grownStore(t)
			want, had := storedContents(t, s), spaceOf(t, s)

			// Act
			_, _, err := s.compactThrough(context.Background(), failingAt(tt.at, injected))

			// Assert
			if err == nil {
				t.Fatal("the compaction succeeded, want its failure")
			}
			if rec, ok := recordFor(log, opCompact, "error", "the compaction failed; the state database is whole"); !ok ||
				rec.Context["error"] == nil || rec.Context["path"] != s.path || rec.Context["file_bytes"] != had.Bytes() {
				t.Fatalf("records = %v, want the failure at ERROR with its cause and the file's space", log.Records())
			}
			requireWhole(t, s, want)
			if got := spaceOf(t, s); got.Incremental || got.FreePages != had.FreePages {
				t.Fatalf("the file has %+v after %+v, want it as it was", got, had)
			}
			requireNextWriteGoes(t, s)
		})
	}
}

// requireNextWriteGoes asserts that no turn to write was left taken.
func requireNextWriteGoes(t *testing.T, s *store) {
	t.Helper()
	if err := s.write(context.Background(), opTestFill, nil, func(context.Context, *sql.Tx) error { return nil }); err != nil {
		t.Fatalf("the next write = %v, want it free to go", err)
	}
}

func TestACompactionWhoseLogCannotBeEmptiedHasSucceeded(t *testing.T) {
	tests := []struct{ name, at string }{
		{name: "the wait for its readers cannot be set", at: `PRAGMA busy_timeout`},
		{name: "the copy fails", at: `PRAGMA wal_checkpoint`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := grownStore(t)
			want := storedContents(t, s)

			// Act
			_, after, err := s.compactThrough(context.Background(), failingAt(tt.at, errors.New("the disk gave up")))

			// Assert
			if err != nil || !after.Incremental || after.FreePages != 0 || after.LogBytes == 0 {
				t.Fatalf("Compact = %+v, %v; want it done, with its log left", after, err)
			}
			requireWhole(t, s, want)
			if rec, ok := recordFor(log, opCompact, "error", "compacted the state database but could not empty its write-ahead log; a later look empties it"); !ok || rec.Context["error"] == nil {
				t.Fatalf("records = %v, want the log's failure at ERROR with its cause", log.Records())
			}
			if rec, ok := recordFor(log, opCompact, "info", "compacted the state database"); !ok || rec.Context["log_emptied"] != false {
				t.Fatalf("record = %v, want the compaction said, its log not emptied", rec)
			}
			requireNextWriteGoes(t, s)
			if reset, err := s.resetLog(context.Background(), 0, unchanged); err != nil || !reset {
				t.Fatalf("resetLog = %v, %v; want the later look to empty the log", reset, err)
			}
		})
	}
}

// lateCut is a connection whose VACUUM commits and then answers CAUSE, as the
// driver does when the cut comes in SQLite's last phase.
type lateCut struct {
	connQuerier
	cut   func()
	cause error
}

func (l lateCut) ExecContext(ctx context.Context, statement string, args ...any) (sql.Result, error) {
	result, err := l.connQuerier.ExecContext(ctx, statement, args...)
	if err != nil || statement != `VACUUM` {
		return result, err
	}
	l.cut()
	return nil, l.cause
}

func TestACompactionCutAfterItsCommitHasSucceeded(t *testing.T) {
	tests := []struct {
		name string
		// ends says the daemon ends, rather than the compaction's own bound.
		ends        bool
		cause       error
		wantMessage string
	}{
		{name: "by its bound", cause: context.DeadlineExceeded, wantMessage: "compacted the state database"},
		{name: "by the daemon's end", ends: true, cause: context.Canceled,
			wantMessage: "the daemon ended once the compaction had committed; the write-ahead log still holds the new contents"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := grownStore(t)
			want := storedContents(t, s)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cut := func() {}
			if tt.ends {
				cut = cancel
			}

			// Act
			_, _, err := s.compactThrough(ctx, func(q connQuerier) connQuerier { return lateCut{q, cut, tt.cause} })

			// Assert
			if (err != nil) != tt.ends {
				t.Fatalf("Compact = %v, want a failure only of a daemon that ends", err)
			}
			space := spaceOf(t, s)
			if !space.Incremental || space.FreePages != 0 || (space.LogBytes == 0) == tt.ends {
				t.Fatalf("the file has %+v, want it compacted, and its log emptied unless the daemon ended", space)
			}
			rec, ok := recordFor(log, opCompact, "info", tt.wantMessage)
			if !ok || !strings.Contains(rec.Context["cut_after_commit"].(string), tt.cause.Error()) {
				t.Fatalf("records = %v, want %q with the cut", log.Records(), tt.wantMessage)
			}
			requireNoError(t, log)
			requireWhole(t, s, want)
			requireNextWriteGoes(t, s)
		})
	}
}

// cutDuring is a connection that ends its caller while VACUUM runs.
type cutDuring struct {
	connQuerier
	end func()
}

func (c cutDuring) ExecContext(ctx context.Context, statement string, args ...any) (sql.Result, error) {
	if statement == `VACUUM` {
		go c.end()
	}
	return c.connQuerier.ExecContext(ctx, statement, args...)
}

func TestARunningRebuildThatIsCutLeavesOneWholeFileOrTheOther(t *testing.T) {
	// Arrange: where the cut meets the rebuild is the scheduler's, and every place
	// must leave a whole file and records that say which.
	s, log := grownStore(t)
	want, had := storedContents(t, s), spaceOf(t, s)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Act
	_, _, err := s.compactThrough(ctx, func(q connQuerier) connQuerier { return cutDuring{q, cancel} })

	// Assert
	requireWhole(t, s, want)
	requireNoError(t, log)
	got := spaceOf(t, s)
	_, uncommitted := recordFor(log, opCompact, "info", "the daemon ended during the compaction; the state database is whole")
	if got.Incremental == uncommitted || err == nil && !got.Incremental {
		t.Fatalf("Compact = %v, the file has %+v, records %v; want records that say which file it is", err, got, log.Records())
	}
	if !got.Incremental && got.FreePages != had.FreePages || got.Incremental && got.FreePages != 0 {
		t.Fatalf("the file has %+v after %+v, want the one or the other", got, had)
	}
	requireNextWriteGoes(t, s)
}

// deadlined is a connection that notes the deadline each statement ran under.
type deadlined struct {
	connQuerier
	at map[string]time.Time
}

func (d deadlined) ExecContext(ctx context.Context, statement string, args ...any) (sql.Result, error) {
	d.at[statement], _ = ctx.Deadline()
	return d.connQuerier.ExecContext(ctx, statement, args...)
}

func TestTheRebuildLeavesTheLogsCopyItsTime(t *testing.T) {
	// Arrange
	s, _ := grownStore(t)
	at := map[string]time.Time{}

	// Act
	_, _, err := s.compactThrough(context.Background(), func(q connQuerier) connQuerier { return deadlined{q, at} })

	// Assert
	if left := at[`PRAGMA busy_timeout = 150`].Sub(at[`VACUUM`]); err != nil || at[`VACUUM`].IsZero() || left != emptyLogBound {
		t.Fatalf("Compact = %v, the log's copy may run %v longer than the rebuild; want %v", err, left, emptyLogBound)
	}
}

func TestResetLogFlushesItsCopyToTheDiskItself(t *testing.T) {
	// Arrange: a file just made has an empty log, and nothing to reset.
	db, err := Open(context.Background(), filepath.Join(t.TempDir(), "wsm.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	s := db.(*store)
	fillFree(t, s, 50)
	if spaceOf(t, s).LogBytes == 0 {
		t.Fatal("the arranged write-ahead log is empty, want one to reset")
	}
	full := 0

	// Act
	reset, err := s.resetLog(context.Background(), 0, func(q connQuerier) connQuerier {
		if err := q.QueryRowContext(context.Background(), `PRAGMA checkpoint_fullfsync`).Scan(&full); err != nil {
			t.Errorf("read checkpoint_fullfsync: %v", err)
		}
		return q
	})

	// Assert
	if err != nil || !reset || full != 1 {
		t.Fatalf("resetLog = %v, %v at checkpoint_fullfsync %d; want the log emptied at 1", reset, err, full)
	}
}

func TestACompactionThatMeetsAnUnreadablePageChangesNothing(t *testing.T) {
	// Arrange: the page the filler table begins at is overwritten, so the rebuild
	// fails once it has copied the tables before it.
	s, _ := grownStore(t)
	path := s.path
	root, size := scalar[int64](t, s, `SELECT rootpage FROM sqlite_master WHERE name = 'filler'`), spaceOf(t, s).PageSize
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	_, writeErr := file.WriteAt([]byte(strings.Repeat("\xff", int(size))), (root-1)*size)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		t.Fatalf("overwrite page %d: %v", root, err)
	}
	was, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	log := dlog.NewTestLogger()
	db, err := Open(context.Background(), path, WithLogger(log), WithUnsyncedWrites())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := db.RecordAlone(context.Background(), lastdaemontest.Last(t, "self")); err != nil {
		t.Fatalf("RecordAlone: %v", err)
	}

	// Act
	_, _, err = db.Compact(context.Background())

	// Assert
	if err == nil || !strings.Contains(err.Error(), "malformed") {
		t.Fatalf("Compact = %v, want the unreadable page's failure", err)
	}
	if !recordedError(log, opCompact) {
		t.Fatalf("records = %v, want the failure at ERROR", log.Records())
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if now, err := os.ReadFile(path); err != nil || !slices.Equal(now, was) {
		t.Fatalf("the file changed (%d bytes to %d, %v), want it as it was", len(was), len(now), err)
	}
}

func TestACompactionCutShortIsAFailureOnlyWhenTheDaemonLivesOn(t *testing.T) {
	tests := []struct {
		name string
		// ends says the daemon ends, rather than the compaction's own bound.
		ends           bool
		cause          error
		level, message string
	}{
		{name: "the daemon ended", ends: true, cause: context.Canceled, level: "info", message: "the daemon ended during the compaction; the state database is whole"},
		{name: "it ran past its bound", cause: context.DeadlineExceeded, level: "error", message: "the compaction failed; the state database is whole"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := grownStore(t)
			want := storedContents(t, s)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			// Act
			_, _, err := s.compactThrough(ctx, watching(func(statement string) error {
				if statement != `VACUUM` {
					return nil
				}
				if tt.ends {
					cancel()
				}
				return tt.cause
			}))

			// Assert
			if !errors.Is(err, tt.cause) {
				t.Fatalf("Compact = %v, want %v", err, tt.cause)
			}
			if _, ok := recordFor(log, opCompact, tt.level, tt.message); !ok {
				t.Fatalf("records = %v, want %q at %s", log.Records(), tt.message, tt.level)
			}
			if tt.ends {
				requireNoError(t, log)
			}
			requireWhole(t, s, want)
		})
	}
}

func TestACompactionThatLeavesTheModeOffIsAFailure(t *testing.T) {
	// Arrange: the mode's pragma goes to a connection that rebuilds nothing.
	s, log := grownStore(t)

	// Act
	_, after, err := s.compactThrough(context.Background(), func(q connQuerier) connQuerier { return modeless{q} })

	// Assert
	if err == nil || after.Incremental {
		t.Fatalf("Compact = %+v, %v; want the mode's failure", after, err)
	}
	if _, ok := recordFor(log, opCompact, "error", "the state database was compacted but will not give its free pages back"); !ok {
		t.Fatalf("records = %v, want the failure at ERROR", log.Records())
	}
}

// modeless is a connection that takes the vacuum mode's pragma for nothing.
type modeless struct{ connQuerier }

func (m modeless) ExecContext(ctx context.Context, statement string, args ...any) (sql.Result, error) {
	if strings.HasPrefix(statement, `PRAGMA auto_vacuum`) {
		statement = `SELECT 1`
	}
	return m.connQuerier.ExecContext(ctx, statement, args...)
}

func TestEveryWriteWaitsForACompactionAndNoReadDoes(t *testing.T) {
	// Arrange
	s, _ := grownStore(t)
	writes, reads := []bool{}, []error{}

	// Act
	_, _, err := s.compactThrough(context.Background(), watching(func(string) error {
		free := s.writeTurn.TryAcquire(sharedTurn)
		if free {
			s.writeTurn.Release(sharedTurn)
		}
		writes = append(writes, free)
		_, readErr := s.FileSpace(context.Background())
		reads = append(reads, readErr)
		return nil
	}))

	// Assert: at every statement, the log's copy included.
	if err != nil || len(writes) != 4 {
		t.Fatalf("Compact = %v after %d statements, want its four", err, len(writes))
	}
	if slices.Contains(writes, true) {
		t.Fatalf("a write could go at each statement: %v, want never", writes)
	}
	if err := errors.Join(reads...); err != nil {
		t.Fatalf("a read made meanwhile = %v, want it answered", err)
	}
}

func TestACompactionFlushesToTheDiskItself(t *testing.T) {
	tests := []struct {
		name                                   string
		opts                                   []Option
		wantSync, wantFull, wantCheckpointFull int
	}{
		{name: "a live daemon's", wantSync: 2, wantFull: 1, wantCheckpointFull: 1},
		{name: "a test run's, which flushes nothing", opts: []Option{WithUnsyncedWrites()}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db, err := Open(context.Background(), filepath.Join(t.TempDir(), "wsm.db"), tt.opts...)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			t.Cleanup(func() { db.Close() })
			if err := db.RecordAlone(context.Background(), lastdaemontest.Last(t, "self")); err != nil {
				t.Fatalf("RecordAlone: %v", err)
			}
			var sync, full, checkpointFull, copies int

			// Act
			_, _, err = db.(*store).compactThrough(context.Background(), func(q connQuerier) connQuerier {
				for pragma, into := range map[string]*int{"synchronous": &sync, "fullfsync": &full, "checkpoint_fullfsync": &checkpointFull, "wal_autocheckpoint": &copies} {
					if err := q.QueryRowContext(context.Background(), `PRAGMA `+pragma).Scan(into); err != nil {
						t.Errorf("read %s: %v", pragma, err)
					}
				}
				return q
			})

			// Assert
			if err != nil || sync != tt.wantSync || full != tt.wantFull || checkpointFull != tt.wantCheckpointFull || copies != 0 {
				t.Fatalf("Compact = %v at synchronous %d, fullfsync %d, checkpoint_fullfsync %d, wal_autocheckpoint %d; want %d, %d, %d and 0",
					err, sync, full, checkpointFull, copies, tt.wantSync, tt.wantFull, tt.wantCheckpointFull)
			}
		})
	}
}

// readerOn opens another process's kind of connection on S's file, read-only and
// held to one connection.
func readerOn(t *testing.T, name, dsn string) *sql.Conn {
	t.Helper()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	t.Cleanup(func() { db.Close() })
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatalf("connect %s: %v", name, err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func TestACompactionDisturbsNoOtherReader(t *testing.T) {
	const count = `SELECT count(*), coalesce(sum(length(body)), 0) FROM `
	tests := []struct {
		name string
		// open answers a connection and the name it reads the filler rows by.
		open func(t *testing.T, s *store) (*sql.Conn, string)
	}{
		{name: "a read-only connection", open: func(t *testing.T, s *store) (*sql.Conn, string) {
			return readerOn(t, "a read-only connection", "file:"+s.path+"?mode=ro"), "filler"
		}},
		{name: "the Watcher's attached file, through its views", open: func(t *testing.T, s *store) (*sql.Conn, string) {
			conn := readerOn(t, "the Watcher", filepath.Join(t.TempDir(), "watcher.db"))
			for _, statement := range []string{
				`ATTACH DATABASE 'file:` + s.path + `?mode=ro' AS daemon`,
				`CREATE TEMP VIEW standing AS SELECT * FROM daemon.filler`,
			} {
				if _, err := conn.ExecContext(context.Background(), statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			return conn, "standing"
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the reader stands inside a read of its own, with a statement
			// prepared before the compaction.
			ctx := context.Background()
			s, log := grownStore(t)
			conn, table := tt.open(t, s)
			prepared, err := conn.PrepareContext(ctx, count+table)
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			defer prepared.Close()
			read := func(row *sql.Row) (rows, bytes int) {
				t.Helper()
				if err := row.Scan(&rows, &bytes); err != nil {
					t.Fatalf("read: %v", err)
				}
				return rows, bytes
			}
			tx, err := conn.BeginTx(ctx, nil)
			if err != nil {
				t.Fatalf("BeginTx: %v", err)
			}
			wantRows, wantBytes := read(tx.StmtContext(ctx, prepared).QueryRowContext(ctx))

			// Act
			_, after, err := s.Compact(ctx)
			if err != nil {
				t.Fatalf("Compact: %v", err)
			}
			duringRows, duringBytes := read(tx.StmtContext(ctx, prepared).QueryRowContext(ctx))
			if err := tx.Commit(); err != nil {
				t.Fatalf("Commit: %v", err)
			}
			corrupt(t, s, `INSERT INTO filler (body) VALUES (randomblob(10))`)
			afterRows, afterBytes := read(prepared.QueryRowContext(ctx))

			// Assert
			if duringRows != wantRows || duringBytes != wantBytes {
				t.Fatalf("the standing read saw %d rows of %d bytes, want its own %d of %d", duringRows, duringBytes, wantRows, wantBytes)
			}
			if afterRows != wantRows+1 || afterBytes != wantBytes+10 {
				t.Fatalf("the next read saw %d rows of %d bytes, want %d of %d", afterRows, afterBytes, wantRows+1, wantBytes+10)
			}
			// Its old contents kept the log, which a later look empties.
			if rec, ok := recordFor(log, opCompact, "info", "compacted the state database"); !ok || rec.Context["log_emptied"] != false || after.LogBytes == 0 {
				t.Fatalf("record = %v with a log of %d bytes, want it kept by the reader", rec, after.LogBytes)
			}
			if reset, err := s.resetLog(ctx, 0, unchanged); err != nil || !reset || spaceOf(t, s).LogBytes != 0 {
				t.Fatalf("resetLog = %v, %v; want the log emptied once the reader left", reset, err)
			}
			requireNoError(t, log)
		})
	}
}

func TestAConnectionFromBeforeTheCompactionWritesTheNewFileSoundly(t *testing.T) {
	// Arrange: the store's own connection was opened on a file without
	// incremental vacuuming, which keeps no pointer pages.
	s, _ := grownStore(t)
	if _, _, err := s.Compact(context.Background()); err != nil {
		t.Fatalf("Compact: %v", err)
	}

	// Act
	fillFree(t, s, 1500)
	freed, err := s.returnFreePages(context.Background(), 0)

	// Assert
	if err != nil || freed < 1500 {
		t.Fatalf("returnFreePages = %d, %v; want the pages deleted since", freed, err)
	}
	if verdict := scalar[string](t, s, `PRAGMA integrity_check`); verdict != "ok" {
		t.Fatalf("integrity_check = %q, want ok", verdict)
	}
}

func TestAFreshDatabaseVacuumsIncrementally(t *testing.T) {
	tests := []struct {
		name string
		open func(t *testing.T) (*store, *dlog.TestLogger)
	}{
		{name: "a file", open: fileStore},
		{name: "a file that stood without a table", open: func(t *testing.T) (*store, *dlog.TestLogger) {
			path := filepath.Join(t.TempDir(), "wsm.db")
			// The handshake alone gives the file its first page.
			s, err := openStore(context.Background(), path, writingDSNFor(path, true), false, nil)
			if err != nil {
				t.Fatalf("openStore: %v", err)
			}
			if err := s.db().Close(); err != nil {
				t.Fatalf("close the file without a table: %v", err)
			}
			return fileStoreAt(t, path)
		}},
		{name: "one in memory", open: testStore},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			s, _ := tt.open(t)

			// Assert
			if mode := scalar[int](t, s, `PRAGMA auto_vacuum`); mode != autoVacuumIncremental {
				t.Fatalf("auto_vacuum = %d, want %d", mode, autoVacuumIncremental)
			}
			if verdict := scalar[string](t, s, `PRAGMA integrity_check`); verdict != "ok" {
				t.Fatalf("integrity_check = %q, want ok", verdict)
			}
		})
	}
}

func TestADatabaseThatCannotBeGivenTheModeIsNotCreated(t *testing.T) {
	// Arrange: a connection that must not write.
	path := filepath.Join(t.TempDir(), "wsm.db")
	s, err := openStore(context.Background(), path, path+"?_pragma=query_only(1)", false, nil)
	if err != nil {
		t.Fatalf("openStore: %v", err)
	}
	t.Cleanup(func() { s.db().Close() })
	tables := func() int { return scalar[int](t, s, `SELECT count(*) FROM sqlite_master`) }

	// Act
	err = s.vacuumIncrementally(context.Background(), s.db())

	// Assert
	if err == nil {
		t.Fatalf("vacuumIncrementally = %v, want the refusal", err)
	}
	if createErr := s.createSchema(context.Background(), s.db()); createErr == nil || tables() != 0 {
		t.Fatalf("createSchema = %v with %d objects, want it to end there", createErr, tables())
	}
}

func TestReturnFreePagesStopsAtWhatTheFileKeeps(t *testing.T) {
	const pageSize = 4096
	tests := []struct {
		name string
		// keep is how many pages may stay free.
		keep                 int64
		wantFreed, wantSteps int64
	}{
		{name: "in steps of at most 256 pages", keep: 100, wantFreed: 500, wantSteps: 2},
		{name: "in one step more than the whole steps take", keep: 0, wantFreed: 600, wantSteps: 3},
		{name: "one page over", keep: 599, wantFreed: 1, wantSteps: 1},
		{name: "none when no more than that is free", keep: 600},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: exactly 600 free pages.
			s, log := fileStore(t)
			fillFree(t, s, 700)
			if _, err := s.returnFreePages(context.Background(), 600*pageSize); err != nil {
				t.Fatalf("returnFreePages: %v", err)
			}
			log = dlog.NewTestLogger()
			s.log = log
			want, before := storedContents(t, s), spaceOf(t, s)
			if before.FreePages != 600 {
				t.Fatalf("%d pages are free, want the arranged 600", before.FreePages)
			}

			// Act
			freed, err := s.returnFreePages(context.Background(), tt.keep*pageSize)

			// Assert
			if err != nil || freed != tt.wantFreed {
				t.Fatalf("returnFreePages = %d, %v; want %d", freed, err, tt.wantFreed)
			}
			after := spaceOf(t, s)
			if after.FreePages != tt.keep && tt.wantFreed > 0 {
				t.Fatalf("%d pages are free, want %d", after.FreePages, tt.keep)
			}
			// THE FILE ITSELF IS THAT MUCH SMALLER, but for the pointer pages that
			// went with the pages they described.
			if shrunk := before.Pages - after.Pages; shrunk < tt.wantFreed || shrunk > tt.wantFreed+2 {
				t.Fatalf("the file is %d pages shorter, want the %d freed", shrunk, tt.wantFreed)
			}
			requireWhole(t, s, want)
			rec, ok := recordFor(log, opReturnFreePages, "info", "gave the state database's free pages back to the disk")
			if ok != (tt.wantFreed > 0) || ok && (rec.Context["steps"] != tt.wantSteps || rec.Context["freed_pages"] != tt.wantFreed) {
				t.Fatalf("record = %v, want %d pages in %d steps", rec, tt.wantFreed, tt.wantSteps)
			}
		})
	}
}

func TestReturnFreePagesKeepsSixteenMegabytes(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	fillFree(t, s, 100)

	// Act
	freed, err := s.ReturnFreePages(context.Background())

	// Assert
	if err != nil || freed != 0 {
		t.Fatalf("ReturnFreePages = %d, %v; want the few free pages kept", freed, err)
	}
	if FreeSpaceKept != 16<<20 {
		t.Fatalf("FreeSpaceKept = %d, want 16 MiB", FreeSpaceKept)
	}
}

func TestAStepCommitsOnceItsTimeIsSpent(t *testing.T) {
	// Arrange: every look at the clock is half a step's time after the last.
	s, log := fileStore(t)
	fillFree(t, s, 40)
	at := time.Unix(1, 0)
	s.now = func() time.Time {
		at = at.Add(freePagesStepBudget / 2)
		return at
	}

	// Act
	freed, err := s.returnFreePages(context.Background(), 0)

	// Assert: each step ends with its second page, and all of them add up.
	rec, ok := recordFor(log, opReturnFreePages, "info", "gave the state database's free pages back to the disk")
	if err != nil || !ok || freed < 40 || rec.Context["steps"] != (freed+1)/2 {
		t.Fatalf("returnFreePages = %d, %v, record %v; want two pages a step", freed, err, rec)
	}
	if verdict := scalar[string](t, s, `PRAGMA integrity_check`); verdict != "ok" {
		t.Fatalf("integrity_check = %q, want ok", verdict)
	}
}

func TestAStepThatGivesNothingBackEndsTheLoop(t *testing.T) {
	// Arrange: without incremental vacuuming the pragma frees nothing.
	s, log := grownStore(t)

	// Act
	freed, err := s.returnFreePages(context.Background(), 0)

	// Assert
	if err == nil || freed != 0 {
		t.Fatalf("returnFreePages = %d, %v; want the failure", freed, err)
	}
	if rec, ok := recordFor(log, opReturnFreePages, "error", "refused the write"); !ok || !strings.Contains(rec.Context["error"].(string), "got none back") {
		t.Fatalf("records = %v, want the failure at ERROR", log.Records())
	}
}

func TestReturningFreePagesEndsWithTheDaemon(t *testing.T) {
	// Arrange: the daemon ends during the first step.
	s, log := fileStore(t)
	fillFree(t, s, 600)
	before := spaceOf(t, s)
	ctx, cancel := context.WithCancel(context.Background())
	pass := passOver(t, s)

	// Act
	err := pass.write(ctx, opReturnFreePages, nil, func(ctx context.Context, tx *sql.Tx) error {
		_, err := vacuumPages(ctx, tx, 10, func() bool { cancel(); return true })
		return errors.Join(err, ctx.Err())
	})

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("the step = %v, want the daemon's end", err)
	}
	if after := spaceOf(t, s); after.Pages != before.Pages || after.FreePages != before.FreePages {
		t.Fatalf("the file has %+v after %+v, want the step undone", after, before)
	}
	requireNoError(t, log)
}

func TestAReadOnlyHandleReturnsNothingToTheDisk(t *testing.T) {
	tests := []struct {
		name, op, message string
		ask               func(s *store) error
	}{
		{name: "free pages", op: opReturnFreePages, message: "a read-only handle was asked to give free pages back",
			ask: func(s *store) error { _, err := s.ReturnFreePages(context.Background()); return err }},
		{name: "the log", op: opResetLog, message: "a read-only handle was asked to empty the write-ahead log",
			ask: func(s *store) error { _, err := s.ResetLog(context.Background()); return err }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := fileStore(t)
			log := dlog.NewTestLogger()
			ro, err := OpenReadOnly(context.Background(), s.path, WithLogger(log))
			if err != nil {
				t.Fatalf("OpenReadOnly: %v", err)
			}
			t.Cleanup(func() { ro.Close() })

			// Act
			err = tt.ask(ro.(*store))

			// Assert
			if !errors.Is(err, ErrReadOnly) {
				t.Fatalf("answered %v, want ErrReadOnly", err)
			}
			if _, ok := recordFor(log, tt.op, "error", tt.message); !ok {
				t.Fatalf("records = %v, want the refusal at ERROR", log.Records())
			}
		})
	}
}

func TestResetLogEmptiesOnlyAnOvergrownLog(t *testing.T) {
	tests := []struct {
		name string
		// over is how far past what may stay the log is.
		over      int64
		wantEmpty bool
	}{
		{name: "one byte over", over: 1, wantEmpty: true},
		{name: "at what may stay"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := fileStore(t)
			fillFree(t, s, 50)
			want, size := storedContents(t, s), spaceOf(t, s).LogBytes

			// Act
			reset, err := s.resetLog(context.Background(), size-tt.over, unchanged)

			// Assert
			if err != nil || !reset {
				t.Fatalf("resetLog = %v, %v; want the log within bounds", reset, err)
			}
			if got := spaceOf(t, s).LogBytes; (got == 0) != tt.wantEmpty || !tt.wantEmpty && got != size {
				t.Fatalf("the log has %d bytes of %d, want it emptied: %v", got, size, tt.wantEmpty)
			}
			requireWhole(t, s, want)
		})
	}
}

func TestResetLogLeavesALogAReaderStillUses(t *testing.T) {
	// Arrange
	s, log := fileStore(t)
	fillFree(t, s, 50)
	reader := readerOn(t, "a reader", "file:"+s.path+"?mode=ro")
	tx, err := reader.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	defer tx.Rollback()
	var rows int
	if err := tx.QueryRow(`SELECT count(*) FROM filler`).Scan(&rows); err != nil {
		t.Fatalf("read: %v", err)
	}

	// Act
	reset, err := s.resetLog(context.Background(), 0, unchanged)

	// Assert
	if err != nil || reset {
		t.Fatalf("resetLog = %v, %v; want the log left to its reader", reset, err)
	}
	if _, ok := recordFor(log, opResetLog, "info", "a reader still uses the write-ahead log; it is emptied at a later look"); !ok {
		t.Fatalf("records = %v, want why at INFO", log.Records())
	}
}

func TestAResetThatFailsIsRecorded(t *testing.T) {
	tests := []struct {
		name string
		// arrange makes the reset fail and answers what it is asked through.
		arrange        func(s *store, end func()) func(connQuerier) connQuerier
		level, message string
	}{
		{name: "the log's size cannot be read", level: "error", message: "could not tell how large the write-ahead log is",
			arrange: func(s *store, _ func()) func(connQuerier) connQuerier {
				s.path = filepath.Join(s.path, "wsm.db")
				return unchanged
			}},
		{name: "the cut fails", level: "error", message: "could not empty the write-ahead log",
			arrange: func(*store, func()) func(connQuerier) connQuerier {
				return failingAt(`PRAGMA wal_checkpoint`, errors.New("the disk gave up"))
			}},
		{name: "the daemon ends", level: "info", message: "the daemon ended before the write-ahead log was emptied",
			arrange: func(_ *store, end func()) func(connQuerier) connQuerier {
				return watching(func(string) error { end(); return context.Canceled })
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := fileStore(t)
			fillFree(t, s, 50)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			through := tt.arrange(s, cancel)

			// Act
			reset, err := s.resetLog(ctx, 0, through)

			// Assert
			if err == nil || reset {
				t.Fatalf("resetLog = %v, %v; want the failure", reset, err)
			}
			if rec, ok := recordFor(log, opResetLog, tt.level, tt.message); !ok || rec.Context["error"] == nil {
				t.Fatalf("records = %v, want %q at %s with its cause", log.Records(), tt.message, tt.level)
			}
		})
	}
}
