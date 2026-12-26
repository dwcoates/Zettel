package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/logging/clock/clocktest"
	"zettel/shim-store/internal/logging"

	"google.golang.org/protobuf/proto"

	storev1 "zettel/proto/store/v1"
)

// bloatRows is how many ledger rows bloat puts in. A rewrite leaves behind those
// and no other row of a bloatedStore.
const bloatRows = 3000

// neededLedger is a bloatedStore's ledger less the bloat.
func neededLedger(rows []string) []string {
	return slices.DeleteFunc(slices.Clone(rows), func(row string) bool { return strings.Contains(row, "bloat-") })
}

// fullRunIndexDDL is entry_run_position as every database had it before it was
// cut to the rows of runs.
const fullRunIndexDDL = `CREATE INDEX entry_run_position ON entry(run_id, position)`

// withRetiredIndexes gives a store the indexes a database had before they were
// retired.
func withRetiredIndexes(t *testing.T, d *DB) {
	t.Helper()
	mustExec(t, d, `CREATE INDEX entry_run_write_seq ON entry(run_id, write_seq)`)
	mustExec(t, d, `CREATE INDEX write_ledger_upsert_key ON write_ledger(upsert_key)`)
}

func mustExec(t *testing.T, d *DB, statement string, args ...any) {
	t.Helper()
	if _, err := d.sql.Exec(statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// bloat fills the ledger with rows of one concluded response, all older than any
// resend, so a rewrite leaves every one of them behind.
func bloat(t *testing.T, d *DB) {
	t.Helper()
	writeNumbered(t, d, "writer-bloat", 1, pageEntry("w-bloat", "activity:bloat", "agent-1", frameItem(activityFrame("agent-1", "bloat", proseSaying("done")))))
	mustExec(t, d, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
 INSERT INTO write_ledger (write_id, upsert_key, write_seq, applied_at_ms) SELECT 'bloat-' || i || '-of-the-ledger', 'activity:bloat', i, ? FROM n`,
		bloatRows, testNow-2*lateResendAge.Milliseconds())
}

// bloatedStore is a store on a file worth rewriting, with a few rows of every
// kind the rules tell apart. A rewrite of it waits for nothing between its tries.
func bloatedStore(t *testing.T) (*DB, *sink) {
	t.Helper()
	d, s := newFileStore(t)
	withRetiredIndexes(t, d)
	bloat(t, d)
	writeNumbered(t, d, "writer-1", 1, unitWrite("w-1", ""), bashEntry("w-2", "bash:run-1", "run-1", bashStart()))
	writeNumbered(t, d, "writer-1", 2, unitWrite("w-3", "said"))
	writeOne(t, d, "unnumbered")
	writeFileBatch(t, d, "file-1", 100, "w-file", "u-file")
	d.jobClock = clocktest.NewElapsing(t, time.Unix(0, 0))
	return d, s
}

// testRewritePolicy copies and compares a few hundred rows per part, so every
// rewrite here takes many parts.
func testRewritePolicy() RewritePolicy {
	return RewritePolicy{PartTime: time.Nanosecond, chunkRows: 500, ReadDrain: testNeverBound, Reserve: 1}
}

// tableDump is every row of a table as text, in rowid order.
func tableDump(t *testing.T, d *DB, table string) []string {
	t.Helper()
	rows, err := d.sql.Query(`SELECT rowid AS the_rowid, * FROM ` + table + ` ORDER BY rowid`)
	if err != nil {
		t.Fatalf("reading %s: %v", table, err)
	}
	defer rows.Close() //nolint:errcheck // rows.Err is checked below
	columns, err := rows.Columns()
	if err != nil {
		t.Fatalf("columns of %s: %v", table, err)
	}
	var out []string
	for rows.Next() {
		values, into := make([]any, len(columns)), make([]any, len(columns))
		for i := range values {
			into[i] = &values[i]
		}
		if err := rows.Scan(into...); err != nil {
			t.Fatalf("scanning %s: %v", table, err)
		}
		out = append(out, fmt.Sprintf("%#v", values))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating %s: %v", table, err)
	}
	return out
}

// storeDump is every table of the store, and SQLite's own counters.
func storeDump(t *testing.T, d *DB) map[string][]string {
	t.Helper()
	dump := map[string][]string{}
	for _, table := range append([]string{"sqlite_sequence"}, schemaTables...) {
		dump[table] = tableDump(t, d, table)
	}
	return dump
}

func indexNamesOf(t *testing.T, d *DB) []string {
	t.Helper()
	names, err := d.indexNames(ctx())
	if err != nil {
		t.Fatalf("indexNames: %v", err)
	}
	return names
}

func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Lstat %s: %v", path, err)
	}
	return err == nil
}

func mustRewrite(t *testing.T, d *DB, policy RewritePolicy) RewriteReport {
	t.Helper()
	report, err := d.Rewrite(ctx(), policy)
	if err != nil {
		t.Fatalf("Rewrite: %v", err)
	}
	if report.Outcome != RewriteReplaced {
		t.Fatalf("the rewrite ended as %q, want %q", report.Outcome, RewriteReplaced)
	}
	return report
}

func TestARewriteKeepsEveryRowAndLeavesTheNeedlessOnesBehind(t *testing.T) {
	// Arrange
	d, s := bloatedStore(t)
	before, indexes := storeDump(t, d), indexNamesOf(t, d)
	oldFile, err := os.Stat(d.path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	oldBytes := scalar[int64](t, d, databaseBytes)

	// Act
	report := mustRewrite(t, d, testRewritePolicy())

	// Assert: every table but the ledger is what it was, rowids included.
	after := storeDump(t, d)
	for table, rows := range before {
		if table != ledgerTable && !slices.Equal(rows, after[table]) {
			t.Errorf("%s changed:\nbefore %v\nafter  %v", table, rows, after[table])
		}
	}
	// The ledger lost exactly what nothing needs.
	if kept := neededLedger(before[ledgerTable]); !slices.Equal(kept, after[ledgerTable]) {
		t.Errorf("the ledger holds %v, want %v", after[ledgerTable], neededLedger(before[ledgerTable]))
	}
	if want := slices.DeleteFunc(indexes, func(name string) bool { return contains(retiredIndexes, name) }); !slices.Equal(indexNamesOf(t, d), want) {
		t.Errorf("indexes = %v, want %v", indexNamesOf(t, d), want)
	}
	if verdict := scalar[string](t, d, `PRAGMA integrity_check`); verdict != "ok" {
		t.Errorf("integrity_check = %q", verdict)
	}
	if mode := scalar[string](t, d, `PRAGMA journal_mode`); mode != "wal" {
		t.Errorf("the new file is in %s mode, want wal", mode)
	}
	keptFile, err := os.Stat(d.path + keptFileSuffix)
	if err != nil || !os.SameFile(oldFile, keptFile) {
		t.Errorf("the old file is not kept: %v", err)
	}
	for _, gone := range []string{rewriteSuffix, rewriteAttemptSuffix} {
		if exists(t, d.path+gone) {
			t.Errorf("%s is still there", gone)
		}
	}
	if report.LeftBehind != bloatRows || report.NewBytes >= report.OldBytes || report.OldBytes != oldBytes || report.Parts < 5 {
		t.Errorf("report = %+v", report)
	}
	for _, said := range []string{"the rewrite of the database began", "copied every row", "built the indexes", "integrity_check passed", "compared every row", "the database file was replaced"} {
		s.assertLogged(t, "info", said)
	}

	// The store goes on: a write lands, is read back, and is checkpointed.
	writeNumbered(t, d, "writer-1", 3, unitWrite("w-after", "said after"))
	if _, err := d.LinesSince(ctx(), "agent-1", 0); err != nil {
		t.Errorf("a read after the rewrite: %v", err)
	}
	if result, err := d.Checkpoint(ctx(), TriggerIdle); err != nil || result.Checkpointed != result.WALFrames {
		t.Errorf("a checkpoint after the rewrite = %+v, %v", result, err)
	}
}

// The live file keeps the index it has, and the rewritten one gets this build's.
func TestARewriteBuildsAnIndexInItsNewForm(t *testing.T) {
	// Arrange
	d, _ := bloatedStore(t)
	mustExec(t, d, `DROP INDEX entry_run_position`)
	mustExec(t, d, fullRunIndexDDL)

	// Act
	mustRewrite(t, d, testRewritePolicy())

	// Assert
	if got := scalar[string](t, d, `SELECT sql FROM sqlite_schema WHERE name = 'entry_run_position'`); got != entryRunPositionDDL {
		t.Errorf("the index is made by %q, want %q", got, entryRunPositionDDL)
	}
	if replay, err := d.BashRun(ctx(), "run-1"); err != nil || len(replay.Rows) != 1 {
		t.Errorf("BashRun = %d rows, %v; want the one row of the run", len(replay.Rows), err)
	}
}

// A watch resumes by the mark it was given (writemark.go), and a rewrite changes
// neither a write's ordinal nor the database's first row.
func TestAWriteMarkResumesAcrossARewriteAndTheStartAfterIt(t *testing.T) {
	// Arrange
	d, _ := bloatedStore(t)
	at := scalar[uint64](t, d, newestWriteSQL)
	mark, err := d.WriteMark(ctx(), "agent-1", at)
	if err != nil {
		t.Fatalf("WriteMark: %v", err)
	}
	resumesThere := func(when string, d *DB) {
		t.Helper()
		if opened, err := d.OpenPage(ctx(), "agent-1", Resume(mark)); err != nil || opened.ReplayFrom != at {
			t.Errorf("%s the mark resumes from %d (%v), want %d", when, opened.ReplayFrom, err, at)
		}
	}

	// Act and assert, in the store that made the rewrite and in the next one.
	mustRewrite(t, d, testRewritePolicy())
	writeOne(t, d, "after")
	resumesThere("after the rewrite", d)
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	next, _ := reopen(t, d.path)
	resumesThere("after the next start", next)
}

func TestTheRewrittenFileOpensUnderTheBuildBefore(t *testing.T) {
	// Arrange
	d, _ := bloatedStore(t)
	mustRewrite(t, d, testRewritePolicy())
	entries := tableDump(t, d, "entry")
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	asTheBuildBefore(t)
	_, log := newSink(t)

	// Act
	before, err := OpenWithOptions(d.path, log, Options{Now: func() int64 { return testNow }, unsynced: true})

	// Assert
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	closeAtEnd(t, before)
	if got := tableDump(t, before, "entry"); !slices.Equal(got, entries) {
		t.Fatalf("the build before holds %d entries, want the %d of the rewritten file", len(got), len(entries))
	}
}

// Producers and readers go on through a whole rewrite, and nothing any of them
// was told is lost.
func TestWritesAndReadsGoOnThroughARewrite(t *testing.T) {
	// Arrange
	d, _ := bloatedStore(t)
	stop, writing := make(chan struct{}), make(chan struct{})
	type result struct {
		landed int
		err    error
	}
	written, read := make(chan result, 1), make(chan result, 1)
	go func() {
		var r result
		for n := uint64(1); ; n++ {
			unit := fmt.Sprintf("live-%d", n%7)
			entry := pageEntry(fmt.Sprintf("live-w%d", n), "activity:"+unit, "agent-live", frameItem(activityFrame("agent-live", unit, bashOutput())))
			if _, r.err = d.WriteNumberedBatch(ctx(), "test", writerNamed("writer-live", n), batch(entry), nil); r.err != nil {
				break
			}
			r.landed++
			if n == 1 {
				close(writing)
			}
			select {
			case <-stop:
				written <- r
				return
			default:
			}
		}
		written <- r
	}()
	go func() {
		var r result
		for {
			if _, r.err = d.LinesSince(ctx(), "agent-1", 0); r.err != nil {
				read <- r
				return
			}
			select {
			case <-stop:
				read <- r
				return
			default:
			}
		}
	}()
	<-writing
	policy := testRewritePolicy()
	policy.FewChanges, policy.SettleParts = 1000, 1000

	// Act
	_, err := d.Rewrite(ctx(), policy)
	close(stop)

	// Assert
	writes, reads := <-written, <-read
	if err := errors.Join(err, writes.err, reads.err); err != nil {
		t.Fatalf("a rewrite under load: %v", err)
	}
	if exists(t, d.path+rewriteAttemptSuffix) {
		t.Fatal("the rewrite did not finish")
	}
	// Every write is known: the entry names the last one of its row, and the
	// ledger holds each one another displaced.
	for n := 1; n <= writes.landed; n++ {
		known := scalar[int](t, d, `SELECT (SELECT count(*) FROM entry WHERE write_id = ?1) + (SELECT count(*) FROM write_ledger WHERE write_id = ?1)`, fmt.Sprintf("live-w%d", n))
		if known != 1 {
			t.Fatalf("write %d of %d is known %d times, want once", n, writes.landed, known)
		}
	}
	if verdict := scalar[string](t, d, `PRAGMA integrity_check`); verdict != "ok" {
		t.Fatalf("integrity_check = %q", verdict)
	}
}

func TestARewriteThatFailsLeavesTheStoreAndSaysWhy(t *testing.T) {
	// Arrange: a statement that writes the second file fails, as a full disk
	// would make it.
	d, s := bloatedStore(t)
	before := storeDump(t, d)
	policy := testRewritePolicy()
	policy.forms = map[string]columnForm{"entry.frame": {written: "no_such_function(%s)", read: "%s"}}

	// Act
	report, err := d.Rewrite(ctx(), policy)

	// Assert
	if err == nil || report.Outcome != RewriteFailed {
		t.Fatalf("Rewrite = %+v, %v; want a failure", report, err)
	}
	if exists(t, d.path+rewriteSuffix) {
		t.Fatal("the second file is still there")
	}
	if !exists(t, d.path+rewriteAttemptSuffix) {
		t.Fatal("the marker of the failed rewrite is gone, so the next one would not wait")
	}
	s.assertLogged(t, "error", "the rewrite of the database failed")
	s.assertLogged(t, "error", "no_such_function")
	writeOne(t, d, "after")
	mustExec(t, d, `DELETE FROM entry WHERE write_id = 'w-after'`)
	if got := tableDump(t, d, "write_ledger"); len(got) != len(before["write_ledger"])+1 {
		t.Fatalf("the ledger holds %d rows after one more write, want %d", len(got), len(before["write_ledger"])+1)
	}
}

func TestARewriteStoppedWithTheStoreLeavesNothingBehind(t *testing.T) {
	// Arrange
	d, s := bloatedStore(t)
	stopping, stop := context.WithCancel(ctx())
	defer stop()
	d.rewriteStep = func(step string) error {
		if step == swapStepLastPart {
			stop()
		}
		return nil
	}

	// Act
	report, err := d.Rewrite(stopping, testRewritePolicy())

	// Assert
	if err == nil || report.Outcome != RewriteStopped {
		t.Fatalf("Rewrite = %+v, %v; want it stopped", report, err)
	}
	for _, left := range []string{rewriteSuffix, rewriteAttemptSuffix, keptFileSuffix} {
		if exists(t, d.path+left) {
			t.Errorf("%s is still there", left)
		}
	}
	s.assertLogged(t, "info", "the rewrite was stopped with the store")
}

// A file that saved less than its look expected still goes in: deleting it would
// leave the look's reason standing, and the same rewrite would run every day.
func TestAFinishedFileGoesInHoweverLittleItSaves(t *testing.T) {
	// Arrange: a few free pages in a file of many times as many.
	d, _ := newFileStore(t)
	bloat(t, d)
	mustExec(t, d, `UPDATE write_ledger SET applied_at_ms = ?`, testNow)
	mustExec(t, d, `CREATE TABLE gone (what BLOB)`)
	mustExec(t, d, `INSERT INTO gone (what) VALUES (zeroblob(20000))`)
	mustExec(t, d, `DELETE FROM gone`)

	// Act
	report, err := d.Rewrite(ctx(), testRewritePolicy())

	// Assert
	if err != nil || report.Outcome != RewriteReplaced {
		t.Fatalf("Rewrite = %+v, %v; want the file replaced", report, err)
	}
	if report.NewBytes >= report.OldBytes || report.NewBytes*3 < report.OldBytes*2 {
		t.Fatalf("%d bytes became %d; the test wants a small saving", report.OldBytes, report.NewBytes)
	}
}

// The second file holds the rows that arrived during its copy, so what it saved
// is judged against a live file that holds them too.
func TestAFileThatGrewDuringItsCopyIsMeasuredAsItIsNow(t *testing.T) {
	// Arrange: more arrives after the copy than the rewrite takes off.
	d, _ := bloatedStore(t)
	began := scalar[int64](t, d, databaseBytes)
	s := openCopy(t, d, testRewritePolicy())
	copyAll(t, s)
	for key := range storePlain(t, d, 80, 8<<10) {
		setFrame(t, d, key, unshrinkable(8<<10))
	}

	// Act
	err := d.fillSecondFile(ctx(), s, logging.Fields{Operation: RewriteOperation})

	// Assert
	if err != nil {
		t.Fatalf("fillSecondFile: %v", err)
	}
	if s.report.NewBytes <= began {
		t.Fatalf("the second file is %d bytes and the live one began with %d: this proves nothing", s.report.NewBytes, began)
	}
	if live := scalar[int64](t, d, databaseBytes); s.report.OldBytes != live || s.report.NewBytes >= live {
		t.Fatalf("%d bytes became %d, want a saving on the %d the live file has now", s.report.OldBytes, s.report.NewBytes, live)
	}
}

func TestASecondFileThatSavesNothingIsDeletedAndIsAFailure(t *testing.T) {
	// Arrange: the file a rewrite has just made, which another makes no smaller.
	d, s := newFileStore(t)
	writeOne(t, d, "a")
	mustRewrite(t, d, testRewritePolicy())

	// Act
	report, err := d.Rewrite(ctx(), testRewritePolicy())

	// Assert: a failure, so none runs again for a day.
	if !errors.Is(err, errNothingSaved) || report.Outcome != RewriteFailed {
		t.Fatalf("Rewrite = %+v, %v; want errNothingSaved", report, err)
	}
	for suffix, want := range map[string]bool{rewriteSuffix: false, rewriteAttemptSuffix: true} {
		if exists(t, d.path+suffix) != want {
			t.Errorf("%s is there: %t, want %t", suffix, !want, want)
		}
	}
	s.assertLogged(t, "error", "no smaller than the live one")
	writeOne(t, d, "b")
}

// storePlain writes COUNT entries of about SIZE bytes in the form every frame had
// before frames were compressed, and answers what each says by its key.
func storePlain(t *testing.T, d *DB, count, size int) map[string]*storev1.StoreEntry {
	t.Helper()
	entries := map[string]*storev1.StoreEntry{}
	for i := range count {
		entry := settledProse(size + i)
		entry.WriteId, entry.UpsertKey = fmt.Sprint("w-plain-", i), fmt.Sprint("u-plain-", i)
		writeOK(t, d, entry)
		setFrame(t, d, entry.GetUpsertKey(), marshaled(t, entry))
		entries[entry.GetUpsertKey()] = entry
	}
	return entries
}

func TestARewriteCompressesTheRowsFromBeforeAndDoesItOnce(t *testing.T) {
	// Arrange: most rows are as an earlier build stored them, one is small, one is
	// compressed already, and one is replaced after its row was copied.
	d, _ := newFileStore(t)
	want := storePlain(t, d, 60, 8<<10)
	small, large := unitWrite("w-small", "short"), settledProse(8<<10)
	writeOK(t, d, small)
	writeOK(t, d, large)
	want[small.GetUpsertKey()], want[large.GetUpsertKey()] = small, large
	d.jobClock = clocktest.NewElapsing(t, time.Unix(0, 0))
	d.files.free = func(string) (int64, error) { return 1 << 40, nil }
	var seen []RewriteReport
	policy := testRewritePolicy()
	policy.Observed = func(report RewriteReport) { seen = append(seen, report) }

	// Act: a look, and the next one once the old file is gone.
	for range 2 {
		if _, err := d.lookAtFile(ctx(), policy.resolve()); err != nil {
			t.Fatalf("lookAtFile: %v", err)
		}
		if err := os.Remove(d.path + keptFileSuffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("Remove: %v", err)
		}
	}

	// Assert
	if len(seen) != 1 || seen[0].Outcome != RewriteReplaced || seen[0].NewBytes*2 > seen[0].OldBytes {
		t.Fatalf("rewrites = %+v, want one, to under half", seen)
	}
	for key, entry := range want {
		stored := scalar[[]byte](t, d, `SELECT frame FROM entry WHERE upsert_key = ?`, key)
		if compressed := stored[0] == compressedFrameLead; compressed != (key != small.GetUpsertKey()) {
			t.Errorf("row %s compressed = %t", key, compressed)
		}
		if !proto.Equal(storedEntry(t, d, key), entry) {
			t.Errorf("row %s no longer says what was written", key)
		}
	}
}

// aged makes a file beside the store that was last written AGE ago.
func aged(t *testing.T, d *DB, suffix string, age time.Duration) {
	t.Helper()
	at := time.UnixMilli(testNow).Add(-age)
	if err := os.WriteFile(d.path+suffix, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.Chtimes(d.path+suffix, at, at); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
}

func TestALookRewritesOnlyWhenNothingSpeaksAgainstIt(t *testing.T) {
	const hour = time.Hour
	for _, tt := range []struct {
		name      string
		arrange   func(t *testing.T, d *DB)
		rewritten bool
		next      time.Duration
		said      string
	}{
		{"a file worth it", func(*testing.T, *DB) {}, true, 24 * hour, "worth_rewriting=true"},
		{"the old file is kept one day", func(t *testing.T, d *DB) { aged(t, d, keptFileSuffix, 24*hour) }, false, 24 * hour, "is kept age=24h0m0s"},
		{"the old file is kept for its last hour", func(t *testing.T, d *DB) { aged(t, d, keptFileSuffix, 71*hour) }, false, hour, "is kept age=71h0m0s"},
		{"the old file was kept three days", func(t *testing.T, d *DB) { aged(t, d, keptFileSuffix, 72*hour) }, true, 24 * hour, "deleted the file kept"},
		{"a rewrite failed an hour ago", func(t *testing.T, d *DB) { aged(t, d, rewriteAttemptSuffix, hour) }, false, 23 * hour, "so soon after one that did not finish"},
		{"a rewrite failed a day ago", func(t *testing.T, d *DB) { aged(t, d, rewriteAttemptSuffix, 24*hour) }, true, 24 * hour, "worth_rewriting=true"},
		{"the disk is nearly full", func(t *testing.T, d *DB) { d.files.free = func(string) (int64, error) { return 1000, nil } }, false, 24 * hour, "too little space for it free_space=1000"},
		{"the disk is nearly full, with a database set aside", func(t *testing.T, d *DB) {
			d.files.free = func(string) (int64, error) { return 1000, nil }
			for _, suffix := range []string{"", "-wal"} {
				if err := os.WriteFile(d.path+asideAtTestNow+suffix, make([]byte, 300), 0o600); err != nil {
					t.Fatalf("WriteFile: %v", err)
				}
			}
		}, false, 24 * hour, "set_aside_bytes=600"},
		{"a database set aside", func(t *testing.T, d *DB) { writeFile(t, d.path+asideAtTestNow) }, true, 24 * hour, "worth_rewriting=true"},
		{"nothing to save", func(t *testing.T, d *DB) {
			mustExec(t, d, `DROP INDEX entry_run_write_seq`)
			mustExec(t, d, `DROP INDEX write_ledger_upsert_key`)
			mustExec(t, d, `VACUUM`)
		}, false, 24 * hour, "worth_rewriting=false"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, s := bloatedStore(t)
			d.files.free = func(string) (int64, error) { return 1 << 40, nil }
			tt.arrange(t, d)
			var seen []RewriteReport
			policy := testRewritePolicy()
			policy.Observed = func(report RewriteReport) { seen = append(seen, report) }

			// Act
			next, err := d.lookAtFile(ctx(), policy.resolve())

			// Assert
			if err != nil {
				t.Fatalf("lookAtFile: %v", err)
			}
			if next != tt.next {
				t.Errorf("the next look is in %v, want %v", next, tt.next)
			}
			if rewritten := len(seen) == 1 && seen[0].Outcome == RewriteReplaced; rewritten != tt.rewritten {
				t.Errorf("rewritten = %t (%+v), want %t", rewritten, seen, tt.rewritten)
			}
			s.assertLogged(t, "info", tt.said)
		})
	}
}

func TestALookThatFailsIsRecordedAndMadeAgainTheNextDay(t *testing.T) {
	broken := errors.New("the volume went away")
	for _, tt := range []struct {
		name    string
		arrange func(t *testing.T, d *DB)
	}{
		{"the free space cannot be read", func(_ *testing.T, d *DB) { d.files.free = func(string) (int64, error) { return 0, broken } }},
		{"the kept file cannot be deleted", func(t *testing.T, d *DB) {
			aged(t, d, keptFileSuffix, 100*time.Hour)
			d.files.remove = func(string) error { return broken }
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, s := bloatedStore(t)
			tt.arrange(t, d)

			// Act
			next, err := d.lookAtFile(ctx(), testRewritePolicy().resolve())

			// Assert
			if err != nil || next != 24*time.Hour {
				t.Fatalf("lookAtFile = %v, %v; want the next look in a day", next, err)
			}
			s.assertLogged(t, "error", broken.Error())
			if exists(t, d.path+rewriteAttemptSuffix) {
				t.Fatal("a rewrite began after a look that failed")
			}
		})
	}
}

func TestAFailedRewriteIsNotTriedAgainForADay(t *testing.T) {
	// Arrange
	d, s := bloatedStore(t)
	d.files.free = func(string) (int64, error) { return 1 << 40, nil }
	policy := testRewritePolicy()
	policy.forms = map[string]columnForm{"entry.frame": {written: "no_such_function(%s)", read: "%s"}}
	if next, err := d.lookAtFile(ctx(), policy.resolve()); err != nil || next != 24*time.Hour {
		t.Fatalf("the failing look = %v, %v; want the next one in a day", next, err)
	}
	began := 0
	policy.Observed = func(RewriteReport) { began++ }

	// Act: the store starts again at once and looks, though now it would work.
	policy.forms = nil
	next, err := d.lookAtFile(ctx(), policy.resolve())

	// Assert
	if err != nil || next != 24*time.Hour || began != 0 {
		t.Fatalf("the look after a failure = %v, %v with %d rewrites; want none for a day", next, err, began)
	}
	s.assertOnlyError(t, "the rewrite of the database failed", "no_such_function")
}

func TestTheRewriteJobLooksOnItsScheduleAndEndsWithTheStore(t *testing.T) {
	// Arrange
	d, _ := newFileStore(t)
	clock := clocktest.NewFake(t, time.Unix(0, 0))
	d.jobClock = clock
	running, stop := context.WithCancel(ctx())
	done := make(chan error, 1)

	// Act
	go func() { done <- d.RunRewrites(running, RewritePolicy{}) }()
	first := clock.NextAsked()
	clock.Advance(first)
	second := clock.NextAsked()
	stop()

	// Assert
	if err := <-done; err != nil {
		t.Fatalf("RunRewrites = %v, want nil when the store stops", err)
	}
	if first != 10*time.Minute || second != 24*time.Hour {
		t.Fatalf("it looked after %v and then %v, want 10m and then 24h", first, second)
	}
}

func TestTheRewriteJobEndsWithTheErrorOfAStoreThatCannotServe(t *testing.T) {
	// Arrange
	d, s := bloatedStore(t)
	d.files.free = func(string) (int64, error) { return 1 << 40, nil }
	d.rewriteStep = func(step string) error {
		if step == swapStepOpen {
			return errors.New("the new file cannot be opened")
		}
		return nil
	}

	// Act
	err := d.RunRewrites(ctx(), testRewritePolicy())

	// Assert
	if !errors.Is(err, errStoreUnusable) {
		t.Fatalf("RunRewrites = %v, want errStoreUnusable", err)
	}
	s.assertLogged(t, "error", "the new file cannot be opened")
}

func TestTheJudgementOfAFile(t *testing.T) {
	for _, tt := range []struct {
		name    string
		arrange func(t *testing.T, d *DB)
		worth   bool
		left    float64
	}{
		{"a bloated ledger with the retired indexes", func(t *testing.T, d *DB) { withRetiredIndexes(t, d); bloat(t, d) }, true, 0.999},
		{"a ledger still needed", func(t *testing.T, d *DB) {
			bloat(t, d)
			mustExec(t, d, `UPDATE write_ledger SET applied_at_ms = ?`, testNow)
			withRetiredIndexes(t, d)
			mustExec(t, d, `DROP INDEX write_ledger_upsert_key`)
		}, false, 0},
		{"free pages alone", func(t *testing.T, d *DB) { bloat(t, d); mustExec(t, d, `DELETE FROM write_ledger`) }, true, 0},
		{"nothing at all", func(*testing.T, *DB) {}, false, 0},
		{"retired indexes and an empty ledger", withRetiredIndexes, false, 0},
		{"long frames stored plain", func(t *testing.T, d *DB) { storePlain(t, d, 40, 8<<10) }, true, 0},
		{"long frames stored compressed", func(t *testing.T, d *DB) {
			for i := range 40 {
				entry := settledProse(8 << 10)
				entry.WriteId, entry.UpsertKey = fmt.Sprint("w-", i), fmt.Sprint("u-", i)
				writeOK(t, d, entry)
			}
		}, false, 0},
		{"long frames that do not shrink", func(t *testing.T, d *DB) {
			for key := range storePlain(t, d, 40, 8<<10) {
				setFrame(t, d, key, unshrinkable(8<<10))
			}
		}, false, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _ := newFileStore(t)
			tt.arrange(t, d)
			info := scalar[int64](t, d, databaseBytes)

			// Act
			judged, err := d.judgeFile(ctx())

			// Assert
			if err != nil {
				t.Fatalf("judgeFile: %v", err)
			}
			if judged.worth() != tt.worth || judged.leftBehind < tt.left || judged.bytes != info || judged.saving() > judged.bytes {
				t.Fatalf("judged = %+v (worth %t), want worth %t, at least %v of the ledger left behind, %d bytes", judged, judged.worth(), tt.worth, tt.left, info)
			}
		})
	}
}

// A third that may come back, or a fifth that will not.
func TestWhatMakesARewriteWorthIt(t *testing.T) {
	for _, tt := range []struct {
		name   string
		judged fileJudgement
		worth  bool
	}{
		{"an empty file", fileJudgement{}, false},
		{"a third in free pages", fileJudgement{bytes: 300, free: 100}, true},
		{"just under a third in free pages", fileJudgement{bytes: 300, free: 99}, false},
		{"a fifth for good", fileJudgement{bytes: 300, forGood: 60}, true},
		{"just under a fifth for good", fileJudgement{bytes: 300, forGood: 59}, false},
		{"a third of both kinds", fileJudgement{bytes: 300, free: 50, forGood: 50}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Act, Assert
			if got := tt.judged.worth(); got != tt.worth {
				t.Fatalf("worth() = %t, want %t", got, tt.worth)
			}
		})
	}
}

func TestAPolicyTakesItsDefaultsWhereItSaysNothing(t *testing.T) {
	// Arrange
	policy := RewritePolicy{Tries: 7}

	// Act
	got := policy.resolve()

	// Assert
	want := DefaultRewritePolicy
	want.Tries = 7
	if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Fatalf("resolve = %+v, want %+v", got, want)
	}
}

func TestNoNewDatabaseHoldsARetiredIndex(t *testing.T) {
	// Arrange
	d, _ := newStore(t)

	// Act
	names := indexNamesOf(t, d)

	// Assert
	for _, retired := range retiredIndexes {
		if contains(names, retired) {
			t.Errorf("a new database holds the retired index %s", retired)
		}
	}
}

// An index named in a statement is one the statement cannot run without, so a
// retired one must be named nowhere but in the list of them.
func TestNoStatementNamesARetiredIndex(t *testing.T) {
	// Arrange
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("Glob: %v", err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") || file == "rewriterules.go" {
			continue
		}
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("ReadFile %s: %v", file, err)
		}
		for _, retired := range retiredIndexes {
			// Act and Assert
			if strings.Contains(string(body), retired) {
				t.Errorf("%s names the retired index %s", file, retired)
			}
		}
	}
}

// A shutdown cuts a rewrite short in order. A fault that shows in the same
// moment is still a fault.
func TestAFaultWhileTheStoreStopsIsStillAFailure(t *testing.T) {
	// Arrange
	d, s := bloatedStore(t)
	broken := errors.New("the drive said no")
	stopping, stop := context.WithCancel(ctx())
	defer stop()
	d.rewriteStep = func(step string) error {
		if step == swapStepLastPart {
			stop()
			return broken
		}
		return nil
	}

	// Act
	report, err := d.Rewrite(stopping, testRewritePolicy())

	// Assert
	if !errors.Is(err, broken) || report.Outcome != RewriteFailed {
		t.Fatalf("Rewrite = %+v, %v; want it failed on %v", report, err, broken)
	}
	s.assertLogged(t, "error", broken.Error())
	if !exists(t, d.path+rewriteAttemptSuffix) {
		t.Error("the marker of the failed rewrite is gone, so the next one would not wait")
	}
}

func TestAStoppedRewriteThatCannotClearUpIsAFailure(t *testing.T) {
	// Arrange
	d, s := bloatedStore(t)
	refused := errors.New("not permitted")
	stopping, stop := context.WithCancel(ctx())
	defer stop()
	remove := d.files.remove
	d.files.remove = func(path string) error {
		if stopping.Err() != nil && path == d.path+rewriteSuffix {
			return refused
		}
		return remove(path)
	}
	d.rewriteStep = func(step string) error {
		if step == swapStepLastPart {
			stop()
		}
		return nil
	}

	// Act
	report, err := d.Rewrite(stopping, testRewritePolicy())

	// Assert
	if !errors.Is(err, refused) || !errors.Is(err, errNotCleared) || report.Outcome != RewriteFailed {
		t.Fatalf("Rewrite = %+v, %v; want it failed on %v", report, err, refused)
	}
	s.assertLogged(t, "error", refused.Error())
}

func TestOnlyWhatACancellationMadeIsACancellation(t *testing.T) {
	// Arrange: a statement that never ends by itself, cut short.
	d, _ := newStore(t)
	short, cancel := context.WithTimeout(ctx(), time.Millisecond)
	defer cancel()
	var rows int64
	cut := d.sql.QueryRowContext(short, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n) SELECT count(*) FROM n`).Scan(&rows)
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{"a statement cut short", storagef(cut, "reading"), true},
		{"a wait cut short", fmt.Errorf("waiting: %w", context.Canceled), true},
		{"one whose second file could not be deleted", errors.Join(context.Canceled, fmt.Errorf("%w: %w", errNotCleared, os.ErrPermission)), false},
		{"a full disk", storagef(realFailure(t, "a full disk"), "writing"), false},
		{"another error", errors.New("the drive said no"), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Act and Assert
			if got := wasCancelled(tt.err); got != tt.want {
				t.Errorf("wasCancelled(%v) = %t, want %t", tt.err, got, tt.want)
			}
		})
	}
}

func TestTheLockOnTheOldFileGoesWithTheFile(t *testing.T) {
	for _, tt := range []struct {
		name string
		gone func(t *testing.T, d *DB)
	}{
		{"the look deletes it after three days", func(t *testing.T, d *DB) {
			at := time.UnixMilli(testNow).Add(-72 * time.Hour)
			if err := os.Chtimes(d.path+keptFileSuffix, at, at); err != nil {
				t.Fatalf("Chtimes: %v", err)
			}
		}},
		{"a person deleted it", func(t *testing.T, d *DB) {
			if err := os.Remove(d.path + keptFileSuffix); err != nil {
				t.Fatalf("Remove: %v", err)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _ := bloatedStore(t)
			d.files.free = func(string) (int64, error) { return 1 << 40, nil }
			mustRewrite(t, d, testRewritePolicy())
			if d.replaced == nil {
				t.Fatal("the store holds no lock on the old file, so this proves nothing")
			}
			tt.gone(t, d)

			// Act
			_, err := d.lookAtFile(ctx(), testRewritePolicy().resolve())

			// Assert
			if err != nil {
				t.Fatalf("lookAtFile: %v", err)
			}
			if d.replaced != nil || exists(t, d.path+keptFileSuffix) {
				t.Error("the old file, or the store's hold on it, is still there")
			}
			stillServes(t, d)
		})
	}
}
