package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	sqlite3 "modernc.org/sqlite/lib"

	"zettel/logging/clock/clocktest"
)

// swapSteps are the steps of a swap in their order, each with whether the new
// file has the live name by then.
var swapSteps = []struct {
	name     string
	replaced bool
}{
	{swapStepLastPart, false},
	{swapStepFlush, false},
	{swapStepStopReads, false},
	{swapStepLeaveWAL, false},
	{swapStepKeepOld, false},
	{swapStepRename, false},
	{swapStepNamed, true},
	{swapStepOpen, true},
}

// reopen opens a store on a path as the next start of the process would.
func reopen(t *testing.T, path string) (*DB, *sink) {
	t.Helper()
	s, log := newSink(t)
	d, err := OpenWithOptions(path, log, Options{Now: func() int64 { return testNow }, unsynced: true})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	closeAtEnd(t, d)
	return d, s
}

// copyAsKilled copies a store's directory as a process killed now would leave
// it: every file with what is in it, and two names of one file still two names
// of one file.
func copyAsKilled(t *testing.T, from string) (path string) {
	t.Helper()
	to := t.TempDir()
	entries, err := os.ReadDir(filepath.Dir(from))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	type copied struct {
		info os.FileInfo
		path string
	}
	var done []copied
	for _, entry := range entries {
		source, target := filepath.Join(filepath.Dir(from), entry.Name()), filepath.Join(to, entry.Name())
		info, err := os.Lstat(source)
		if err != nil {
			t.Fatalf("Lstat: %v", err)
		}
		if at := slices.IndexFunc(done, func(c copied) bool { return os.SameFile(c.info, info) }); at >= 0 {
			if err := os.Link(done[at].path, target); err != nil {
				t.Fatalf("Link: %v", err)
			}
			continue
		}
		body, err := os.ReadFile(source)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if err := os.WriteFile(target, body, 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		done = append(done, copied{info: info, path: target})
	}
	return filepath.Join(to, filepath.Base(from))
}

// sameButForTheBloat fails unless a store holds what it held before, less the
// ledger rows a rewrite leaves behind when it has the new file.
func sameButForTheBloat(t *testing.T, d *DB, before map[string][]string, replaced bool) {
	t.Helper()
	want := maps.Clone(before)
	if replaced {
		want[ledgerTable] = neededLedger(before[ledgerTable])
	}
	got := storeDump(t, d)
	for table, rows := range want {
		if !slices.Equal(rows, got[table]) {
			t.Errorf("%s holds %d rows, want these %d: %v", table, len(got[table]), len(rows), rows)
		}
	}
	if verdict := scalar[string](t, d, `PRAGMA integrity_check`); verdict != "ok" {
		t.Errorf("integrity_check = %q", verdict)
	}
}

// stillServes fails unless a store writes, reads and checkpoints in WAL mode.
func stillServes(t *testing.T, d *DB) {
	t.Helper()
	if mode := scalar[string](t, d, `PRAGMA journal_mode`); mode != "wal" {
		t.Errorf("the store is in %s mode, want wal", mode)
	}
	writeOne(t, d, "still")
	if lines, err := d.LinesSince(ctx(), "agent-1", 0); err != nil || len(lines) == 0 {
		t.Errorf("a read = %d lines, %v", len(lines), err)
	}
	if result, err := d.Checkpoint(ctx(), TriggerIdle); err != nil || result.Skipped || result.Checkpointed != result.WALFrames {
		t.Errorf("a checkpoint = %+v, %v", result, err)
	}
}

func TestAStoreKilledAtAnyStepOfTheSwapComesBackWhole(t *testing.T) {
	for _, tt := range swapSteps {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the directory is copied as the step begins.
			d, _ := bloatedStore(t)
			before := storeDump(t, d)
			var killed string
			d.rewriteStep = func(step string) error {
				if step == tt.name {
					killed = copyAsKilled(t, d.path)
				}
				return nil
			}
			mustRewrite(t, d, testRewritePolicy())

			// Act
			back, _ := reopen(t, killed)

			// Assert
			sameButForTheBloat(t, back, before, tt.replaced)
			if exists(t, killed+rewriteSuffix) {
				t.Error("the second file is still there")
			}
			if kept := exists(t, killed+keptFileSuffix); kept != tt.replaced {
				t.Errorf("a file from before the rewrite is there: %t, want %t", kept, tt.replaced)
			}
			if !exists(t, killed+rewriteAttemptSuffix) {
				t.Error("the marker is gone, so a rewrite that kills the store would run again at once")
			}
			stillServes(t, back)
		})
	}
}

func TestAStoreKilledDuringTheCopyComesBackWhole(t *testing.T) {
	// Arrange
	d, _ := bloatedStore(t)
	before := storeDump(t, d)
	s := openCopy(t, d, rowByRow())
	mustPart(t, s)
	killed := copyAsKilled(t, d.path)
	if !exists(t, killed+rewriteSuffix) {
		t.Fatal("there is no second file, so this proves nothing")
	}

	// Act
	back, log := reopen(t, killed)

	// Assert
	sameButForTheBloat(t, back, before, false)
	if exists(t, killed+rewriteSuffix) {
		t.Error("the second file is still there")
	}
	log.assertLogged(t, "info", "a rewrite of the database left unfinished")
}

// TestASwapThatFailsBeforeTheRenameLeavesTheOldFileServing fails every step and
// every file operation before the new file has the live name.
func TestASwapThatFailsBeforeTheRenameLeavesTheOldFileServing(t *testing.T) {
	broken := errors.New("the drive said no")
	failStep := func(name string) func(*testing.T, *DB) {
		return func(_ *testing.T, d *DB) {
			d.rewriteStep = func(step string) error {
				if step == name {
					return broken
				}
				return nil
			}
		}
	}
	// failFlush fails the nth flush: the second file after its last part but
	// one, the second file whole, the old file, then the directory with the kept
	// name.
	failFlush := func(nth int) func(*testing.T, *DB) {
		return func(_ *testing.T, d *DB) {
			flushes := 0
			d.files.flush = func(*os.File) error {
				if flushes++; flushes == nth {
					return broken
				}
				return nil
			}
		}
	}
	type failure struct {
		name string
		fail func(*testing.T, *DB)
	}
	cases := []failure{
		{"the first flush of the second file", failFlush(1)},
		{"the last flush of the second file", failFlush(2)},
		{"the flush of the old file", failFlush(3)},
		{"the flush of the kept name", failFlush(4)},
		{"the link", func(_ *testing.T, d *DB) { d.files.link = func(string, string) error { return broken } }},
		{"the rename", func(_ *testing.T, d *DB) { d.files.rename = func(string, string) error { return broken } }},
		{"the flush beside the writer", func(_ *testing.T, d *DB) { d.files.sync = func(*os.File) error { return broken } }},
	}
	for _, step := range swapSteps {
		if !step.replaced {
			cases = append(cases, failure{"step " + step.name, failStep(step.name)})
		}
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, s := bloatedStore(t)
			before := storeDump(t, d)
			tt.fail(t, d)

			// Act
			report, err := d.Rewrite(ctx(), testRewritePolicy())

			// Assert
			if !errors.Is(err, broken) || errors.Is(err, errStoreUnusable) || report.Outcome != RewriteFailed {
				t.Fatalf("Rewrite = %+v, %v; want it failed on %v with the store usable", report, err, broken)
			}
			s.assertLogged(t, "error", broken.Error())
			sameButForTheBloat(t, d, before, false)
			for _, left := range []string{rewriteSuffix, keptFileSuffix} {
				if exists(t, d.path+left) {
					t.Errorf("%s is still there", left)
				}
			}
			stillServes(t, d)
		})
	}
}

// servesNothing checks that a store that said it is unusable answers a read and a
// write with an error at once, and expects the records those leave.
func servesNothing(t *testing.T, d *DB, s *sink) {
	t.Helper()
	if _, err := d.LinesSince(ctx(), "agent-1", 0); err == nil {
		t.Error("a read was answered by a store that cannot serve")
	}
	if _, err := d.WriteNumberedBatch(ctx(), "test", writerNamed("writer-late", 1), batch(unitWrite("w-late", "")), nil); err == nil {
		t.Error("a write was answered by a store that cannot serve")
	}
	s.assertLogged(t, "error", "replaying lines of book")
	s.assertLogged(t, "error", "begin write transaction")
	s.assertLogged(t, "error", "reading the WAL-index header failed")
}

func TestASwapThatFailsAfterTheRenameEndsTheStoreAndTheNextStartHasTheNewFile(t *testing.T) {
	broken := errors.New("the drive said no")
	failFlush := func(nth int) func(*DB) {
		return func(d *DB) {
			flushes := 0
			d.files.flush = func(*os.File) error {
				if flushes++; flushes == nth {
					return broken
				}
				return nil
			}
		}
	}
	for _, tt := range []struct {
		name string
		fail func(d *DB)
	}{
		{"step " + swapStepNamed, func(d *DB) {
			d.rewriteStep = func(step string) error {
				if step == swapStepNamed {
					return broken
				}
				return nil
			}
		}},
		{"step " + swapStepOpen, func(d *DB) {
			d.rewriteStep = func(step string) error {
				if step == swapStepOpen {
					return broken
				}
				return nil
			}
		}},
		{"the flush of the new name", failFlush(5)},
		{"the flush of the new file's mode", failFlush(6)},
		{"the flush of the names beside it", failFlush(7)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, s := bloatedStore(t)
			before := storeDump(t, d)
			tt.fail(d)

			// Act
			report, err := d.Rewrite(ctx(), testRewritePolicy())

			// Assert: the store says it is unusable, and answers reads with an
			// error rather than letting them wait.
			if !errors.Is(err, errStoreUnusable) || !errors.Is(err, broken) || report.Outcome != RewriteFailed {
				t.Fatalf("Rewrite = %+v, %v; want errStoreUnusable for %v", report, err, broken)
			}
			s.assertLogged(t, "error", broken.Error())
			servesNothing(t, d, s)
			if err := d.Close(); err != nil {
				t.Errorf("Close: %v", err)
			}
			back, _ := reopen(t, d.path)
			sameButForTheBloat(t, back, before, true)
			if !exists(t, d.path+keptFileSuffix) {
				t.Error("the old file is gone")
			}
			stillServes(t, back)
		})
	}
}

// TestTheSwapFlushesEachThingBeforeWhatDependsOnIt pins the order that a power
// cut relies on.
func TestTheSwapFlushesEachThingBeforeWhatDependsOnIt(t *testing.T) {
	// Arrange
	d, _ := bloatedStore(t)
	real := d.files
	var order []string
	renamed := false
	base := filepath.Base(d.path)
	say := func(format string, paths ...string) {
		var names []any
		for _, path := range paths {
			name := strings.TrimPrefix(filepath.Base(path), base)
			if path == filepath.Dir(d.path) {
				name = "the directory"
			}
			names = append(names, name)
		}
		order = append(order, fmt.Sprintf(format, names...))
	}
	d.files.flush = func(f *os.File) error {
		if f.Name() == d.path && renamed {
			say("flush the live file%s", f.Name())
			if left, err := leftWALMode(d.path); left || err != nil {
				t.Errorf("the new file is flushed before it is in WAL mode: %v", err)
			}
			if frames := walFrames(t, d.path); frames {
				t.Error("the new file's log holds frames before its mode is on the drive")
			}
		} else if f.Name() == d.path {
			say("flush the old file with its WAL%s", f.Name())
			if !exists(t, d.path+"-wal") {
				t.Error("the old file is flushed when its WAL is gone already")
			}
		} else {
			say("flush %s", f.Name())
		}
		return real.flush(f)
	}
	d.files.link = func(from, to string) error { say("name the live file %[2]s", from, to); return real.link(from, to) }
	d.files.rename = func(from, to string) error {
		say("rename %s to the live name%s", from, to)
		renamed = true
		return real.rename(from, to)
	}

	// Act
	mustRewrite(t, d, testRewritePolicy())

	// Assert
	want := []string{
		"flush .rewrite", // beside the writer, so that the next one is short
		"flush .rewrite",
		"flush the old file with its WAL",
		"name the live file .before-rewrite",
		"flush the directory",
		"rename .rewrite to the live name",
		"flush the directory",
		"flush the live file", // in WAL mode, before its log has a frame
		"flush the directory",
	}
	if !slices.Equal(order, want) {
		t.Fatalf("order = %q, want %q", order, want)
	}
}

// slotHeld reports whether anybody holds the write slot.
func slotHeld(d *DB) bool {
	d.writes.mu.Lock()
	defer d.writes.mu.Unlock()
	return d.writes.held
}

// A checkpoint that starts while a log restarts can corrupt a database under
// SQLite 3.51.2. No log restarts while frames wait, or while the writer is held,
// and no two checkpoints run at once (copyWaiting).
func TestEveryCheckpointOfARewriteFindsFramesWaitingOrHoldsTheWriter(t *testing.T) {
	// Arrange: a write lands before every other part, so some parts find
	// frames waiting and some find none.
	d, _ := bloatedStore(t)
	ran, beside, parts := 0, 0, 0
	d.runCheckpoint = func(c context.Context) (busy int, frames, checkpointed int64, err error) {
		ran++
		if d.ckptMu.TryLock() {
			d.ckptMu.Unlock()
			t.Error("a checkpoint ran without the checkpoints' lock")
		}
		if !slotHeld(d) {
			beside++
			// Nothing else writes in this test, so the reading is exact.
			if index, err := d.readWAL(); err != nil || index.pending() <= 0 {
				t.Errorf("a checkpoint began beside the writer with nothing waiting: %+v, %v", index, err)
			}
		}
		return d.passiveCheckpoint(c)
	}
	d.files.sync = func(*os.File) error {
		if parts++; parts%2 == 0 {
			writeOne(t, d, fmt.Sprintf("part-%d", parts))
		}
		return nil
	}

	// Act
	report := mustRewrite(t, d, testRewritePolicy())

	// Assert
	if beside == 0 || beside >= report.Parts || ran == beside {
		t.Fatalf("%d checkpoints ran, %d of them beside the writer, in %d parts: want some of each kind and some parts with none", ran, beside, report.Parts)
	}
}

func TestTheDatabaseFileIsFlushedBesideTheWriterBeforeEachHold(t *testing.T) {
	// Arrange
	d, _ := bloatedStore(t)
	flushed, held := 0, 0
	var names []string
	d.files.sync = func(f *os.File) error {
		flushed++
		if slotHeld(d) {
			held++
		}
		if !contains(names, f.Name()) {
			names = append(names, f.Name())
		}
		return nil
	}

	// Act
	report := mustRewrite(t, d, testRewritePolicy())

	// Assert: once per part and once per swap, never with the writer held.
	if flushed != report.Parts+report.Tries || held != 0 {
		t.Fatalf("%d flushes, %d with the writer held, in %d parts and %d swaps", flushed, held, report.Parts, report.Tries)
	}
	if !slices.Equal(names, []string{d.path}) {
		t.Fatalf("flushed %q, want the database file", names)
	}
}

func TestTheStoresDescriptorsMoveToTheNewFile(t *testing.T) {
	// Arrange
	d, _ := bloatedStore(t)
	inode := func(f *os.File) os.FileInfo {
		info, err := f.Stat()
		if err != nil {
			t.Fatalf("Stat: %v", err)
		}
		return info
	}

	// Act
	mustRewrite(t, d, testRewritePolicy())
	writeOne(t, d, "after")
	if err := d.syncDatabaseFile(); err != nil {
		t.Fatalf("syncDatabaseFile: %v", err)
	}

	// Assert
	for path, held := range map[string]*os.File{d.path: d.dbFile, d.path + "-shm": d.wal.shm} {
		named, err := os.Stat(path)
		if err != nil {
			t.Fatalf("Stat: %v", err)
		}
		if held == nil || !os.SameFile(named, inode(held)) {
			t.Errorf("the store's descriptor for %s is on another file", path)
		}
	}
	// The one on the old file stays open with the lock its close would drop.
	kept, err := os.Stat(d.path + keptFileSuffix)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if d.replaced == nil || !os.SameFile(kept, inode(d.replaced.file)) {
		t.Error("the store's descriptor on the old file is not kept with its lock")
	}
}

// unreadConnection is another process's connection that has the file open and has
// read nothing. openPool's Ping is a read, which leaves SQLite's lock on a file in
// WAL mode and is refused by a locked one.
func unreadConnection(t *testing.T, path string) *sql.Conn {
	t.Helper()
	pool, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { pool.Close() }) //nolint:errcheck // test teardown
	conn, err := pool.Conn(ctx())
	if err != nil {
		t.Fatalf("Conn: %v", err)
	}
	t.Cleanup(func() { conn.Close() }) //nolint:errcheck // test teardown
	return conn
}

// A process that opened the old file before the swap looks for its log by name,
// and the log there is the new file's.
func TestAReaderWithTheOldFileOpenIsRefusedAfterTheSwap(t *testing.T) {
	// Arrange: it has the file open and has not read it yet, so nothing says that
	// it is there.
	d, _ := bloatedStore(t)
	outside := unreadConnection(t, d.path)
	mustRewrite(t, d, testRewritePolicy())

	// Act
	var rows int
	readErr := outside.QueryRowContext(ctx(), `SELECT count(*) FROM entry`).Scan(&rows)
	_, writeErr := outside.ExecContext(ctx(), `DELETE FROM entry`)

	// Assert
	for what, err := range map[string]error{"read": readErr, "write": writeErr} {
		if code, _ := sqliteCode(err); code != sqlite3.SQLITE_BUSY {
			t.Errorf("a %s of the old file = %v, want it locked", what, err)
		}
	}
	outsider(t, d) // One that opens the name now reads the new file.
	stillServes(t, d)
}

func TestLettingGoOfTheOldFileFailsLoudly(t *testing.T) {
	// Arrange: its descriptor is closed already.
	d, s := bloatedStore(t)
	mustRewrite(t, d, testRewritePolicy())
	d.replaced.file.Close() //nolint:errcheck // closed on purpose

	// Act
	err := d.Close()

	// Assert
	if !errors.Is(err, os.ErrClosed) || d.replaced != nil {
		t.Fatalf("Close = %v, want the descriptor's error and nothing held", err)
	}
	s.assertOnlyError(t, "letting go of the file from before the last rewrite failed")
}

// The connections of one process share SQLite's own table of locks, so only
// another process says whether the lock of the system is there.
func TestAnotherProcessReadsTheOldFileOnlyOnceTheStoreHasClosed(t *testing.T) {
	// Arrange: the store has moved on to the new file, its descriptors included.
	d, _ := bloatedStore(t)
	mustRewrite(t, d, testRewritePolicy())
	stillServes(t, d)
	kept := d.path + keptFileSuffix

	// Act
	keptCode, liveCode := readByAnotherProcess(t, kept), readByAnotherProcess(t, d.path)
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	closedCode := readByAnotherProcess(t, kept)

	// Assert
	if keptCode != sqlite3.SQLITE_BUSY {
		t.Errorf("a read of the old file answered SQLite's code %d while the store runs, want it locked", keptCode)
	}
	if liveCode != sqlite3.SQLITE_OK || closedCode != sqlite3.SQLITE_OK {
		t.Errorf("a read of the new file answered SQLite's code %d, and one of the old file after the close %d; want both to work", liveCode, closedCode)
	}
}

// readDatabaseStandIn makes this test binary, run with a path in it, another
// process that reads the database there (TestMain, runReadDatabaseStandIn).
const readDatabaseStandIn = "ZETTEL_TEST_READ_DATABASE"

// runReadDatabaseStandIn prints SQLite's result code for one read.
func runReadDatabaseStandIn(path string) int {
	pool, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err == nil {
		var rows int
		err = pool.QueryRow(`SELECT count(*) FROM entry`).Scan(&rows)
	}
	code, failed := sqliteCode(err)
	if err != nil && !failed {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(code)
	return 0
}

// readByAnotherProcess answers SQLite's result code for a read of the database
// at path by a process of its own.
func readByAnotherProcess(t *testing.T, path string) (code int) {
	t.Helper()
	bounded, cancel := context.WithTimeout(ctx(), testNeverBound)
	defer cancel()
	cmd := exec.CommandContext(bounded, os.Args[0])
	cmd.Env = append(os.Environ(), readDatabaseStandIn+"="+path)
	cmd.Stderr = os.Stderr
	said, err := cmd.Output()
	if err != nil {
		t.Fatalf("the other process: %v", err)
	}
	if _, err := fmt.Sscan(string(said), &code); err != nil {
		t.Fatalf("the other process said %q: %v", said, err)
	}
	return code
}

// outsider holds the live file open as another process would.
func outsider(t *testing.T, d *DB) *sql.DB {
	t.Helper()
	pool, err := openPool("file:"+d.path+"?mode=ro", 1, "an outside reader")
	if err != nil {
		t.Fatalf("openPool: %v", err)
	}
	t.Cleanup(func() { pool.Close() }) //nolint:errcheck // often closed by the test
	var rows int
	if err := pool.QueryRow(`SELECT count(*) FROM entry`).Scan(&rows); err != nil {
		t.Fatalf("the outside reader: %v", err)
	}
	return pool
}

// inTheWay are the things that pass and that a swap tries again after.
var inTheWay = []struct {
	name string
	// begin puts it there and answers what takes it away.
	begin  func(t *testing.T, d *DB) (end func())
	policy func(*RewritePolicy)
	says   string
}{
	{"a read that goes on", func(t *testing.T, d *DB) func() {
		_, release, err := d.read.lease(ctx())
		if err != nil {
			t.Fatalf("lease: %v", err)
		}
		t.Cleanup(release)
		return release
	}, func(p *RewritePolicy) { p.ReadDrain = time.Millisecond }, "reads"},
	{"another process with the file open", func(t *testing.T, d *DB) func() {
		pool := outsider(t, d)
		return func() {
			if err := pool.Close(); err != nil {
				t.Errorf("closing the outside reader: %v", err)
			}
		}
	}, func(*RewritePolicy) {}, "locked"},
}

func TestASwapThatKeepsMeetingSomethingFailsAfterThreeTries(t *testing.T) {
	for _, tt := range inTheWay {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, s := bloatedStore(t)
			before := storeDump(t, d)
			clock := clocktest.NewElapsing(t, time.Unix(0, 0))
			d.jobClock = clock
			policy := testRewritePolicy()
			tt.policy(&policy)
			end := tt.begin(t, d)

			// Act
			report, err := d.Rewrite(ctx(), policy)

			// Assert
			var passes *notNow
			if !errors.As(err, &passes) || errors.Is(err, errStoreUnusable) || report.Outcome != RewriteFailed || report.Tries != 3 {
				t.Fatalf("Rewrite = %+v, %v; want a failure after three tries", report, err)
			}
			if want := []time.Duration{time.Minute, time.Minute}; !slices.Equal(clock.Asked(), want) {
				t.Errorf("it waited %v between the tries, want %v", clock.Asked(), want)
			}
			for _, try := range []string{"try 1 of 3", "try 2 of 3"} {
				s.assertLogged(t, "info", try+" to swap the files did not happen")
			}
			s.assertOnlyError(t, "try 3 of 3", tt.says)
			end()
			sameButForTheBloat(t, d, before, false)
			for pragma, want := range map[string]string{"locking_mode": "normal", "checkpoint_fullfsync": "0", "busy_timeout": fmt.Sprint(busyTimeoutMs)} {
				if got := scalar[string](t, d, "PRAGMA "+pragma); got != want {
					t.Errorf("the write connection has %s=%s after the refused tries, want %s", pragma, got, want)
				}
			}
			stillServes(t, d)
		})
	}
}

func TestASwapThatMeetsSomethingOnceIsMadeAMinuteLater(t *testing.T) {
	for _, tt := range inTheWay {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: it goes away while the rewrite waits, and a write lands in
			// that time.
			d, s := bloatedStore(t)
			policy := testRewritePolicy()
			tt.policy(&policy)
			end := tt.begin(t, d)
			clock := clocktest.NewFake(t, time.Unix(0, 0))
			clock.ElapseWhen(func(time.Duration) bool {
				end()
				policy.ReadDrain = testNeverBound
				writeOne(t, d, "between")
				return true
			})
			d.jobClock = clock

			// Act
			report := mustRewrite(t, d, policy)

			// Assert
			if report.Tries != 2 {
				t.Errorf("tries = %d, want 2", report.Tries)
			}
			if held := scalar[int](t, d, `SELECT count(*) FROM entry WHERE write_id = 'w-between'`); held != 1 {
				t.Error("the write that landed between the tries is lost")
			}
			if said := recordsAtLevel(t, s, "error"); len(said) != 0 {
				t.Errorf("error records = %q, want none", said)
			}
			stillServes(t, d)
		})
	}
}

func TestAChangeInEveryPartPutsTheSwapOff(t *testing.T) {
	// Arrange: no part can find as few changes as this asks for.
	d, s := bloatedStore(t)
	policy := testRewritePolicy()
	policy.FewChanges, policy.SettleParts = -1, 4

	// Act
	report, err := d.Rewrite(ctx(), policy)

	// Assert
	if !errors.Is(err, errChangesKeptComing) || report.Tries != 3 || report.WritesHeld != 0 {
		t.Fatalf("Rewrite = %+v, %v; want errChangesKeptComing with the writer never held for a swap", report, err)
	}
	s.assertLogged(t, "info", errChangesKeptComing.Error())
	s.assertOnlyError(t, "try 3 of 3", errChangesKeptComing.Error())
	stillServes(t, d)
}

func TestTheOldFilesJournalGoesOnlyWhenItsWriteFinished(t *testing.T) {
	refused := errors.New("not permitted")
	magic := "\xd9\xd5\x05\xf9\x20\xa1\x63\xd7"
	for _, tt := range []struct {
		name   string
		body   string
		remove func(string) error
		want   error
		left   bool
	}{
		{"a zeroed header", strings.Repeat("\x00", 28) + "pages", os.Remove, nil, false},
		{"an emptied file", "", os.Remove, nil, false},
		{"a write that did not finish", magic + "pages", os.Remove, errSiblingLeft, true},
		{"a finished one that cannot be deleted", strings.Repeat("\x00", 28), func(string) error { return refused }, refused, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _ := newFileStore(t)
			journal := d.path + "-journal"
			if err := os.WriteFile(journal, []byte(tt.body), 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
			d.files.remove = tt.remove

			// Act
			err := d.removeFinishedJournal()

			// Assert
			if !errors.Is(err, tt.want) {
				t.Errorf("removeFinishedJournal = %v, want %v", err, tt.want)
			}
			if left := exists(t, journal); left != tt.left {
				t.Errorf("the journal is there: %t, want %t", left, tt.left)
			}
		})
	}
}

func TestAFileInTheWayOfTheSwapEndsIt(t *testing.T) {
	// Arrange: a journal SQLite did not make here, which it would replay into
	// whatever has the live name.
	d, s := bloatedStore(t)
	before := storeDump(t, d)
	d.rewriteStep = func(step string) error {
		if step == swapStepKeepOld {
			return os.WriteFile(d.path+rewriteSuffix+"-journal", []byte("x"), 0o600)
		}
		return nil
	}

	// Act
	_, err := d.Rewrite(ctx(), testRewritePolicy())

	// Assert
	if !errors.Is(err, errSiblingLeft) || errors.Is(err, errStoreUnusable) {
		t.Fatalf("Rewrite = %v, want errSiblingLeft", err)
	}
	s.assertOnlyError(t, "the rewrite of the database failed", errSiblingLeft.Error())
	sameButForTheBloat(t, d, before, false)
	stillServes(t, d)
}

// heldForTheSwap brings a store to where the swap takes the old file out of WAL
// mode: no read, no other connection, and the write connection in hand.
func heldForTheSwap(t *testing.T, d *DB) *oldFile {
	t.Helper()
	if err := d.read.stop(ctx(), testNeverBound); err != nil {
		t.Fatalf("stopping reads: %v", err)
	}
	if err := errors.Join(d.read.current().Close(), d.ckpt.Close()); err != nil {
		t.Fatalf("closing the pools: %v", err)
	}
	conn, err := d.sql.Conn(ctx())
	if err != nil {
		t.Fatalf("Conn: %v", err)
	}
	return &oldFile{conn: conn}
}

func TestTheOldFileServesAgainWhereverLeavingItsWALStopped(t *testing.T) {
	for _, tt := range []struct {
		name string
		ran  []string
	}{
		{"before anything", nil},
		{"after the locking mode", []string{`PRAGMA busy_timeout=0`, `PRAGMA locking_mode=EXCLUSIVE`}},
		{"after the WAL is gone", []string{`PRAGMA locking_mode=EXCLUSIVE`, `PRAGMA journal_mode=DELETE`}},
		{"with the file locked", []string{`PRAGMA locking_mode=EXCLUSIVE`, `PRAGMA journal_mode=DELETE`, `BEGIN EXCLUSIVE`}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _ := bloatedStore(t)
			before := storeDump(t, d)
			old := heldForTheSwap(t, d)
			for _, statement := range tt.ran {
				if err := old.exec(ctx(), statement); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			err := d.serveOldFile(ctx(), old)

			// Assert
			if err != nil {
				t.Fatalf("serveOldFile: %v", err)
			}
			sameButForTheBloat(t, d, before, false)
			stillServes(t, d)
		})
	}
}

func TestLeavingTheWALKeepsTheFileLocked(t *testing.T) {
	// Arrange
	d, _ := bloatedStore(t)
	old := heldForTheSwap(t, d)

	// Act
	err := old.leaveWAL(ctx())

	// Assert
	if err != nil {
		t.Fatalf("leaveWAL: %v", err)
	}
	for pragma, want := range map[string]string{"journal_mode": "delete", "locking_mode": "exclusive", "checkpoint_fullfsync": "1"} {
		var got string
		if err := old.conn.QueryRowContext(ctx(), "PRAGMA "+pragma).Scan(&got); err != nil || got != want {
			t.Errorf("%s = %q, %v; want %q", pragma, got, err, want)
		}
	}
	if exists(t, d.path+"-wal") {
		t.Error("the WAL is still there")
	}
	_, readErr := unreadConnection(t, d.path).ExecContext(ctx(), `SELECT count(*) FROM entry`)
	if code, _ := sqliteCode(readErr); code != sqlite3.SQLITE_BUSY {
		t.Errorf("an outside read = %v, want the file locked", readErr)
	}
	if err := d.serveOldFile(ctx(), old); err != nil {
		t.Fatalf("serveOldFile: %v", err)
	}
}

func TestAFileInAnotherModeThanTheSwapExpectsIsAnError(t *testing.T) {
	connected := func(t *testing.T, dsn string) *oldFile {
		pool, err := openPool(dsn, 1, "a database")
		if err != nil {
			t.Fatalf("openPool: %v", err)
		}
		t.Cleanup(func() { pool.Close() }) //nolint:errcheck // test teardown
		conn, err := pool.Conn(ctx())
		if err != nil {
			t.Fatalf("Conn: %v", err)
		}
		t.Cleanup(func() { conn.Close() }) //nolint:errcheck // test teardown
		return &oldFile{conn: conn}
	}
	t.Run("one that does not leave WAL mode", func(t *testing.T) {
		// Arrange: a database in memory has no journal mode to change.
		old := connected(t, "file::memory:")

		// Act
		err := old.leaveWAL(ctx())

		// Assert: trying again would not help, so it is no notNow.
		var passes *notNow
		if !errors.Is(err, errStillWAL) || errors.As(err, &passes) || old.refused {
			t.Fatalf("leaveWAL = %v (refused %t), want errStillWAL", err, old.refused)
		}
	})
	t.Run("one that left it though the change was refused", func(t *testing.T) {
		// Arrange
		old := connected(t, "file:"+filepath.Join(t.TempDir(), "other.db"))

		// Act
		err := old.resume(ctx())

		// Assert
		if !errors.Is(err, errNotWAL) {
			t.Fatalf("resume = %v, want errNotWAL", err)
		}
	})
}

func TestAStoreThatCannotOpenItsOldFileAgainSaysSo(t *testing.T) {
	// Arrange: the swap fails before the rename, and then the old file cannot be
	// opened either.
	d, s := bloatedStore(t)
	before := storeDump(t, d)
	broken := errors.New("the drive said no")
	d.rewriteStep = func(step string) error {
		if step != swapStepRename {
			return nil
		}
		d.dsns.write = "file:" + filepath.Join(t.TempDir(), "missing", "store.db")
		return broken
	}

	// Act
	report, err := d.Rewrite(ctx(), testRewritePolicy())

	// Assert: both causes are named, and nothing waits for an answer.
	if code, _ := sqliteCode(err); !errors.Is(err, errStoreUnusable) || !errors.Is(err, broken) || code != sqlite3.SQLITE_CANTOPEN || report.Outcome != RewriteFailed {
		t.Fatalf("Rewrite = %+v, %v; want errStoreUnusable with both causes", report, err)
	}
	s.assertLogged(t, "error", broken.Error())
	servesNothing(t, d, s)
	if err := d.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	back, _ := reopen(t, d.path)
	sameButForTheBloat(t, back, before, false)
	stillServes(t, back)
}
