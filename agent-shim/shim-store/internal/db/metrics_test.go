package db

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"zettel/logging/clock/clocktest"
	"zettel/shim-store/internal/metricstest"
	"zettel/shim-store/internal/testclose"
)

// writeSeriesOf is the queue and execution samples of one kind of write.
func writeSeriesOf(t *testing.T, d *DB, key writeKey) (queue, exec metricstest.Sample) {
	t.Helper()
	served := metricstest.Gather(t, d.Metrics())
	labels := fmt.Sprintf("{statement=%q,write_class=%q}", key.statement, key.class)
	return served[writeQueueSecondsName+labels], served[writeExecSecondsName+labels]
}

// recordedOf is every series of the named metrics that recorded something.
func recordedOf(t *testing.T, d *DB, names ...string) map[string]metricstest.Sample {
	t.Helper()
	recorded := metricstest.Recorded(t, d.Metrics())
	for key := range recorded {
		family, _, _ := strings.Cut(key, "{")
		wanted := false
		for _, name := range names {
			wanted = wanted || family == name
		}
		if !wanted {
			delete(recorded, key)
		}
	}
	return recorded
}

// ---- write transactions ----

func TestAWriteBatchIsTimedInItsClassesSeries(t *testing.T) {
	for _, class := range []WriteClass{WriteInteractive, WriteBulk} {
		t.Run(class.String(), func(t *testing.T) {
			// Arrange
			clock := clocktest.NewFake(t, time.Time{})
			d, _ := newBoundedStore(t, clock, 0, 0, 0)

			// Act
			queuedWrite(t, d, clock, class, "a", 40*time.Millisecond, 7*time.Millisecond)

			// Assert
			queue, exec := writeSeriesOf(t, d, writeKey{class.String(), StatementWriteBatch})
			if want := (metricstest.Sample{Count: 1, Sum: 0.04}); queue != want {
				t.Fatalf("queue = %+v, want %+v", queue, want)
			}
			if want := (metricstest.Sample{Count: 1, Sum: 0.007}); exec != want {
				t.Fatalf("exec = %+v, want %+v", exec, want)
			}
		})
	}
}

func TestEveryBulkUpkeepTransactionIsTimedInItsStatementsSeries(t *testing.T) {
	tests := []struct {
		statement string
		arrange   func(t *testing.T, d *DB)
		act       func(d *DB) error
	}{
		{
			statement: StatementLedgerSweep,
			arrange:   func(t *testing.T, d *DB) { seedCursorFiles(t, d, 1) },
			act:       func(d *DB) error { _, err := d.PruneWriteLedger(ctx()); return err },
		},
		{
			statement: StatementHookSweep,
			arrange:   func(t *testing.T, d *DB) { legacyHookLine(t, d, "h1", failedHook()) },
			act:       func(d *DB) error { _, err := d.SweepHookLines(ctx()); return err },
		},
		{
			statement: StatementOpenText,
			arrange: func(t *testing.T, d *DB) {
				writeOK(t, d, blockEntry("s", responseBlock.start("")))
				writeOK(t, d, blockEntry("f", responseBlock.fragment(0, "Hel")))
			},
			act: func(d *DB) error { return d.FlushOpenText(ctx()) },
		},
	}
	for _, tt := range tests {
		t.Run(tt.statement, func(t *testing.T) {
			// Arrange
			d, _ := newPruningStore(t, 1000)
			tt.arrange(t, d)

			// Act
			err := tt.act(d)

			// Assert
			if err != nil {
				t.Fatalf("%s: %v", tt.statement, err)
			}
			queue, exec := writeSeriesOf(t, d, writeKey{WriteBulk.String(), tt.statement})
			if queue.Count != 1 || exec.Count != 1 {
				t.Fatalf("queue count = %d, exec count = %d, want 1 of each", queue.Count, exec.Count)
			}
		})
	}
}

func TestASchemaBuildIsTimedAsTheDatabaseOpens(t *testing.T) {
	// Every case is a FILE, since an in-memory store is copied from a built one.
	tests := []struct {
		name string
		// lost is what the reopened database is missing; empty opens a fresh one.
		lost string
	}{
		{name: "a fresh schema"},
		{name: "a missing index", lost: `DROP INDEX ` + lineageIndexes[0].name},
		{name: "a missing in-place table", lost: `DROP TABLE cursor_conversion`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "store.db")
			_, log := newSink(t)
			if tt.lost != "" {
				built, err := OpenWithOptions(path, log, Options{unsynced: true})
				if err != nil {
					t.Fatalf("OpenWithOptions: %v", err)
				}
				if _, err := built.sql.Exec(tt.lost); err != nil {
					t.Fatalf("%s: %v", tt.lost, err)
				}
				testclose.OrFail(t, built)
			}

			// Act
			d, err := OpenWithOptions(path, log, Options{unsynced: true})
			if err != nil {
				t.Fatalf("OpenWithOptions: %v", err)
			}
			defer testclose.OrFail(t, d)

			// Assert
			if queue, exec := writeSeriesOf(t, d, writeKey{"bulk", StatementSchemaBuild}); queue.Count != 1 || exec.Count != 1 {
				t.Fatalf("queue = %+v, exec = %+v, want the one transaction timed", queue, exec)
			}
		})
	}
}

// TestTakingABlockBackIsTimedInItsClassesSeries: its wait for the writer is a wait
// of streamed text, and is no part of the read's budget.
func TestTakingABlockBackIsTimedInItsClassesSeries(t *testing.T) {
	// Arrange: the slot is held for a second, and nobody holds the block.
	clock := clocktest.NewFake(t, time.Unix(1, 0))
	d, s := newReportingStore(t, clock)
	writeOK(t, d, blockEntry("s", responseBlock.start("")))
	forgetMemory(d)
	if err := d.acquireSlot(ctx(), WriteBulk); err != nil {
		t.Fatalf("acquireSlot: %v", err)
	}
	d.queuedForWrite = func(WriteClass) {
		clock.Advance(time.Second)
		d.writes.release()
	}
	d.blockRowsRead = func() { clock.Advance(7 * time.Millisecond) }

	// Act
	writeOK(t, d, blockEntry("f-1", responseBlock.fragment(0, "Hel")))

	// Assert
	if queue, exec := writeSeriesOf(t, d, writeKey{"interactive", StatementOpenBlock}); queue.Count != 1 || exec.Count != 1 {
		t.Fatalf("queue = %+v, exec = %+v, want the one turn with the writer timed", queue, exec)
	}
	if timing, _ := recordFor(t, s, WriteTimingOperation, StatementOpenBlock); timing["lock_wait_ms"] != float64(1000) || timing["exec_ms"] != float64(7) {
		t.Fatalf("timing record = %+v, want 1000 ms queued and 7 ms run", timing)
	}
	if slow, _ := recordFor(t, s, SlowQueryOperation, StatementOpenBlock); slow["duration_ms"] != float64(7) {
		t.Fatalf("budget record = %+v, want the reads' 7 ms without the wait", slow)
	}
}

func TestAWriteWhoseCallerHadLeftIsTimed(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	canceled, cancel := context.WithCancel(ctx())
	cancel()

	// Act
	_, err := d.WriteBatch(canceled, "producer", WriteInteractive, batch(entriesOf(1)...), nil)

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("WriteBatch = %v, want the caller's cancellation", err)
	}
	if queue, exec := writeSeriesOf(t, d, writeKey{"interactive", StatementWriteBatch}); queue.Count != 1 || exec.Count != 1 {
		t.Fatalf("queue = %+v, exec = %+v, want the abandoned write timed as its record is", queue, exec)
	}
}

func TestATakeBackWhoseCallerLeftWhileQueuedIsTimed(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	writeOK(t, d, blockEntry("s", responseBlock.start("")))
	forgetMemory(d)
	if err := d.acquireSlot(ctx(), WriteBulk); err != nil {
		t.Fatalf("acquireSlot: %v", err)
	}
	defer d.writes.release()
	waiting, cancel := context.WithCancel(ctx())
	defer cancel()
	d.queuedForWrite = func(WriteClass) { cancel() }

	// Act
	_, err := d.WriteBatch(waiting, "test-producer", WriteInteractive, batch(blockEntry("f-1", responseBlock.fragment(0, "Hel"))), nil)

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("WriteBatch = %v, want the caller's cancellation", err)
	}
	if queue, _ := writeSeriesOf(t, d, writeKey{"interactive", StatementOpenBlock}); queue.Count != 1 {
		t.Fatalf("queue = %+v, want the abandoned wait timed", queue)
	}
}

func TestAKindOfWorkWithNoDeclaredSeriesPanics(t *testing.T) {
	// Arrange
	m := newStoreMetrics(newOpenBlocks())
	defer func() {
		// Assert
		if got := fmt.Sprint(recover()); !strings.Contains(got, "no metric series is declared for {class:bulk statement:vacuum}") {
			t.Fatalf("panic = %q, want the undeclared kind named", got)
		}
	}()

	// Act
	m.observeWrite("bulk", "vacuum", 0, 0)
}

// ---- rows ----

func TestEachRowIsCountedByWhatTheStoreDidWithIt(t *testing.T) {
	// Arrange
	d, _ := newStore(t)

	// Act
	d.metrics.countRows(WriteResult{
		Written: 1, Absorbed: 2, Restamped: 3, Retired: 4,
		Skipped: make([]SkippedEntry, 5), Unplaced: make([]UnplacedEntry, 6),
	})

	// Assert
	want := map[string]metricstest.Sample{
		`zettel_store_rows_total{outcome="written"}`:   {Value: 1},
		`zettel_store_rows_total{outcome="absorbed"}`:  {Value: 2},
		`zettel_store_rows_total{outcome="restamped"}`: {Value: 3},
		`zettel_store_rows_total{outcome="retired"}`:   {Value: 4},
		`zettel_store_rows_total{outcome="skipped"}`:   {Value: 5},
		`zettel_store_rows_total{outcome="unplaced"}`:  {Value: 6},
	}
	if got := recordedOf(t, d, rowsTotalName); !reflect.DeepEqual(got, want) {
		t.Fatalf("rows = %v, want %v", got, want)
	}
}

func TestOnlyCommittedRowsAreCounted(t *testing.T) {
	tests := []struct {
		name    string
		class   WriteClass
		entries int
		// refused adds an entry the store refuses inside the transaction.
		refused bool
		want    map[string]metricstest.Sample
	}{
		{name: "one transaction", class: WriteInteractive, entries: 3, want: map[string]metricstest.Sample{`zettel_store_rows_total{outcome="written"}`: {Value: 3}}},
		{name: "a bulk batch split over several transactions counts each row once", class: WriteBulk, entries: 5, want: map[string]metricstest.Sample{`zettel_store_rows_total{outcome="written"}`: {Value: 5}}},
		{name: "a batch refused inside its transaction counts none", class: WriteInteractive, entries: 3, refused: true, want: map[string]metricstest.Sample{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _ := newBoundedStore(t, clocktest.NewFake(t, time.Time{}), 2, 0, 0)
			entries := entriesOf(tt.entries)
			if tt.refused {
				entries = append(entries, pageEntry("w-bad", "u-ea", "agent-1", frameItem(activityFrame("", "act-bad", prose()))))
			}

			// Act
			_, err := d.WriteBatch(ctx(), "producer", tt.class, batch(entries...), nil)

			// Assert
			if tt.refused != (err != nil) {
				t.Fatalf("WriteBatch = %v, want refused = %v", err, tt.refused)
			}
			if got := recordedOf(t, d, rowsTotalName); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("rows = %v, want %v", got, tt.want)
			}
		})
	}
}

// ---- open blocks ----

func TestTheOpenBlocksSeriesFollowTheHeldText(t *testing.T) {
	// Arrange: a start with 3 bytes of text, a fragment delivered twice and one
	// that is misplaced.
	d, _ := newStore(t)
	writeOK(t, d, blockEntry("s", responseBlock.start("né")))
	writeOK(t, d, blockEntry("f-1", responseBlock.fragment(3, "e")))
	writeOK(t, d, blockEntry("f-1", responseBlock.fragment(3, "e")))
	writeOK(t, d, blockEntry("f-9", responseBlock.fragment(9, "x")))

	// Act
	got := recordedOf(t, d, fragmentsDeliveredName, openTextBytesName)

	// Assert
	want := map[string]metricstest.Sample{fragmentsDeliveredName: {Value: 1}, openTextBytesName: {Value: 4}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("series = %v, want 1 fragment delivered and 4 bytes held", got)
	}
}

// ---- WAL frames ----

func TestFramesAppended(t *testing.T) {
	first, second := [2]uint32{1, 2}, [2]uint32{3, 4}
	tests := []struct {
		name          string
		before, after walIndex
		want          uint32
	}{
		{name: "the log grew", before: walIndex{salt: first, frames: 10}, after: walIndex{salt: first, frames: 14}, want: 4},
		{name: "nothing was committed", before: walIndex{salt: first, frames: 10}, after: walIndex{salt: first, frames: 10}, want: 0},
		{name: "the log restarted and is still shorter", before: walIndex{salt: first, frames: 10}, after: walIndex{salt: second, frames: 3}, want: 3},
		{name: "the log restarted and is already longer", before: walIndex{salt: first, frames: 10}, after: walIndex{salt: second, frames: 12}, want: 12},
		{name: "the count fell with the salt unmoved", before: walIndex{salt: first, frames: 10}, after: walIndex{salt: first, frames: 2}, want: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := framesAppended(tt.before, tt.after)

			// Assert
			if got != tt.want {
				t.Fatalf("framesAppended = %d, want %d", got, tt.want)
			}
		})
	}
}

// framesCounted is the count of WAL frames served so far.
func framesCounted(t *testing.T, d *DB) uint32 {
	t.Helper()
	return uint32(metricstest.Gather(t, d.Metrics())[walFramesTotalName].Value)
}

func TestCommittedFramesAreCountedFromTheOpen(t *testing.T) {
	// Arrange: the schema's own frames were in the log before the count began.
	d, _ := newFileStore(t)
	atOpen := d.wal.last.frames

	// Act
	writeOne(t, d, "a")
	writeOne(t, d, "b")

	// Assert
	want := d.wal.last.frames - atOpen
	if got := framesCounted(t, d); atOpen == 0 || want == 0 || got != want {
		t.Fatalf("frames = %d with %d in the log at open, want the %d committed since", got, atOpen, want)
	}
}

func TestFramesAreCountedAcrossALogRestart(t *testing.T) {
	// Arrange: a checkpoint of the whole log, so the next commit restarts it.
	d, _ := newFileStore(t)
	writeOne(t, d, "a")
	counted, salt := framesCounted(t, d), d.wal.last.salt
	if _, err := d.Checkpoint(ctx(), TriggerIdle); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}

	// Act
	writeOne(t, d, "b")

	// Assert
	if d.wal.last.salt == salt {
		t.Fatal("the log did not restart, so the case tests nothing")
	}
	if got, want := framesCounted(t, d), counted+d.wal.last.frames; got != want {
		t.Fatalf("frames = %d, want %d: the first log's and all of the second's", got, want)
	}
}

// breakWAL makes every WAL-index reading fail until the returned function
// restores them.
func breakWAL(t *testing.T, d *DB) (restore func()) {
	t.Helper()
	healthy := d.wal.shm
	broken := openBytes(t, walIndexBytes(walIndexVersion, 1, 1, 0))
	broken.Close() //nolint:errcheck // closed on purpose: every read now fails
	d.wal.shm = broken
	restore = func() { d.wal.shm = healthy }
	t.Cleanup(restore)
	return restore
}

func TestAReleaseThatCouldNotReadTheLogLeavesItsFramesToTheNext(t *testing.T) {
	// Arrange
	d, s := newFileStore(t)
	atOpen := d.wal.last.frames
	restore := breakWAL(t, d)
	writeOne(t, d, "unread")
	missed := framesCounted(t, d)
	restore()

	// Act
	writeOne(t, d, "read")

	// Assert
	s.assertLogged(t, "error", "reading the WAL-index header failed")
	if got, want := framesCounted(t, d), d.wal.last.frames-atOpen; missed != 0 || got != want {
		t.Fatalf("frames = %d then %d, want 0 then both commits' %d", missed, got, want)
	}
}

func TestACountWhoseFirstReadingFailedBeginsAtTheFirstReleaseThatReads(t *testing.T) {
	// Arrange
	d, s := newFileStore(t)
	d.wal.seen = false
	restore := breakWAL(t, d)

	// Act
	d.beginWALCount()
	restore()
	writeOne(t, d, "the first reading")
	first, frames := framesCounted(t, d), d.wal.last.frames
	writeOne(t, d, "counted")

	// Assert
	s.assertLogged(t, "error", "reading the WAL-index header failed")
	if got, want := framesCounted(t, d), d.wal.last.frames-frames; first != 0 || got != want {
		t.Fatalf("frames = %d then %d, want 0 then the second commit's %d", first, got, want)
	}
}

// ---- checkpoints ----

func TestACheckpointIsRecordedByTriggerAndOutcome(t *testing.T) {
	const took = 250 * time.Millisecond
	timed := metricstest.Sample{Count: 1, Sum: 0.25}
	tests := []struct {
		name   string
		result CheckpointResult
		err    error
		want   map[string]metricstest.Sample
	}{
		{name: "copied, on growth", result: CheckpointResult{Trigger: TriggerGrowth, Copied: 9}, want: map[string]metricstest.Sample{
			`zettel_store_checkpoint_seconds{outcome="copied",trigger="growth"}`: timed,
			`zettel_store_checkpoint_frames_total{trigger="growth"}`:             {Value: 9},
		}},
		{name: "copied, on idle", result: CheckpointResult{Trigger: TriggerIdle, Copied: 9}, want: map[string]metricstest.Sample{
			`zettel_store_checkpoint_seconds{outcome="copied",trigger="idle"}`: timed,
			`zettel_store_checkpoint_frames_total{trigger="idle"}`:             {Value: 9},
		}},
		{name: "pinned by a reader", result: CheckpointResult{Trigger: TriggerIdle}, want: map[string]metricstest.Sample{
			`zettel_store_checkpoint_seconds{outcome="pinned",trigger="idle"}`: timed,
		}},
		{name: "failed", result: CheckpointResult{Trigger: TriggerIdle}, err: storagef(errors.New("disk I/O error"), "checkpoint"), want: map[string]metricstest.Sample{
			`zettel_store_checkpoint_seconds{outcome="failed",trigger="idle"}`: timed,
		}},
		{name: "canceled", result: CheckpointResult{Trigger: TriggerIdle}, err: context.Canceled, want: map[string]metricstest.Sample{
			`zettel_store_checkpoint_seconds{outcome="canceled",trigger="idle"}`: timed,
		}},
		{name: "a run SQLite could not make is no checkpoint", result: CheckpointResult{Trigger: TriggerGrowth, Collided: true}, want: map[string]metricstest.Sample{}},
		{name: "a skip is no checkpoint", result: CheckpointResult{Trigger: TriggerIdle, Skipped: true}, want: map[string]metricstest.Sample{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			m := newStoreMetrics(newOpenBlocks())

			// Act
			m.observeCheckpoint(tt.result, tt.err, took)

			// Assert
			if got := metricstest.Recorded(t, m); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("recorded = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestACheckpointIsTimedWithoutItsWaitForTheWriter(t *testing.T) {
	tests := []struct {
		name    string
		outcome string
		// answer is what the pass itself ends with; nil runs it for real.
		answer error
	}{
		{name: "a pass that copied", outcome: checkpointCopied},
		{name: "a pass that failed", outcome: checkpointFailed, answer: errors.New("disk I/O error (10)")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: 40ms queued behind a writer, then 30ms of pass.
			clock := clocktest.NewFake(t, time.Time{})
			d, s := newClockedFileStore(t, clock)
			writeOne(t, d, "a")
			d.runCheckpoint = func(c context.Context) (int, int64, int64, error) {
				clock.Advance(30 * time.Millisecond)
				if tt.answer != nil {
					return 0, 0, 0, tt.answer
				}
				return d.passiveCheckpoint(c)
			}
			queued := make(chan struct{})
			d.queuedForWrite = func(WriteClass) {
				clock.Advance(40 * time.Millisecond)
				close(queued)
			}
			release, err := d.acquireWrite(ctx(), WriteInteractive)
			if err != nil {
				t.Fatalf("acquireWrite: %v", err)
			}
			type ended struct {
				result CheckpointResult
				err    error
			}
			done := make(chan ended, 1)

			// Act
			go func() {
				result, err := d.Checkpoint(ctx(), TriggerGrowth)
				done <- ended{result, err}
			}()
			<-queued
			release()
			got := <-done

			// Assert
			if (got.err != nil) != (tt.answer != nil) {
				t.Fatalf("Checkpoint = %v, want failure = %v", got.err, tt.answer != nil)
			}
			if tt.answer != nil {
				s.assertLogged(t, "error", "running the growth-triggered checkpoint: "+tt.answer.Error())
			}
			want := map[string]metricstest.Sample{
				fmt.Sprintf("%s{outcome=%q,trigger=%q}", checkpointSecondsName, tt.outcome, TriggerGrowth): {Count: 1, Sum: 0.03},
			}
			if tt.answer == nil {
				want[fmt.Sprintf("%s{trigger=%q}", checkpointFramesTotalName, TriggerGrowth)] = metricstest.Sample{Value: float64(got.result.WALFrames)}
			}
			if recorded := recordedOf(t, d, checkpointSecondsName, checkpointFramesTotalName); !reflect.DeepEqual(recorded, want) {
				t.Fatalf("recorded = %v, want %v", recorded, want)
			}
		})
	}
}

// ---- page counts ----

func TestPageCountsReadsTheFreeAndUsedPages(t *testing.T) {
	// Arrange: a dropped table leaves its pages on the freelist.
	d, _ := newStore(t)
	for _, statement := range []string{`CREATE TABLE scratch AS SELECT randomblob(200000) AS filler`, `DROP TABLE scratch`} {
		if _, err := d.sql.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	free, total := scalar[int64](t, d, `PRAGMA freelist_count`), scalar[int64](t, d, `PRAGMA page_count`)

	// Act
	got, err := d.PageCounts(ctx())

	// Assert
	if err != nil {
		t.Fatalf("PageCounts: %v", err)
	}
	if want := (PageCounts{Free: free, Used: total - free}); free == 0 || got != want {
		t.Fatalf("PageCounts = %+v, want %+v with pages free", got, want)
	}
}

func TestPageCountsFailsAsAStorageFailureItsCallerRecords(t *testing.T) {
	// Arrange
	d, s := newStore(t)
	done, cancel := context.WithCancel(ctx())
	cancel()

	// Act
	got, err := d.PageCounts(done)

	// Assert
	if !errors.Is(err, ErrStorage) || got != (PageCounts{}) {
		t.Fatalf("PageCounts = %+v, %v, want no counts and a storage failure", got, err)
	}
	if logged := recordsAtLevel(t, s, "error"); len(logged) != 0 {
		t.Fatalf("error records = %v, want the failure left to the scrape that owns its record", logged)
	}
}
