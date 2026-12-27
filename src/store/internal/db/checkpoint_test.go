package db

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/logging/clock/clocktest"
	"zettel/shim-store/internal/logging"
)

// ---- harness ----

// checkpointRun is one checkpoint the job reported.
type checkpointRun struct {
	result CheckpointResult
	err    error
}

// startCheckpoints runs the job on d with its idle timer on a clock the test
// drives, reporting every checkpoint it runs, and stops it at cleanup.
func startCheckpoints(t *testing.T, d *DB, policy CheckpointPolicy) (*clocktest.Fake, <-chan checkpointRun) {
	t.Helper()
	idle := clocktest.NewFake(t, time.Unix(0, 0))
	runs := make(chan checkpointRun, 64)
	d.jobClock = idle
	d.checkpointDone = func(result CheckpointResult, err error) { runs <- checkpointRun{result, err} }
	jobCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.RunCheckpoints(jobCtx, policy)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return idle, runs
}

// writeOne commits one interactive page line.
func writeOne(t *testing.T, d *DB, id string) {
	t.Helper()
	entry := pageEntry("w-"+id, "u-"+id, "agent-1", frameItem(activityFrame("agent-1", "act-"+id, prose())))
	if _, err := d.WriteBatch(ctx(), "test-producer", WriteInteractive, batch(entry), nil); err != nil {
		t.Fatalf("WriteBatch: %v", err)
	}
}

// checkpointRecords returns every normal-verbosity checkpoint record.
func checkpointRecords(t *testing.T, s *sink) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, record := range s.records(t) {
		if record["operation"] == CheckpointOperation && record["verbosity"] != "verbose" {
			out = append(out, record)
		}
	}
	return out
}

// failOnce makes the next checkpoint fail and every later one run for real.
func failOnce(d *DB) {
	var once sync.Once
	d.runCheckpoint = func(c context.Context) (int, int64, int64, error) {
		var err error
		once.Do(func() { err = errors.New("disk I/O error (10)") })
		if err != nil {
			return 0, 0, 0, err
		}
		return d.passiveCheckpoint(c)
	}
}

// walIndexBytes is a WAL-index header as SQLite lays it out.
func walIndexBytes(version uint32, isInit byte, frames, backfilled uint32) []byte {
	buf := make([]byte, walIndexReadSize)
	for _, at := range []int{0, walIndexHeaderSize} {
		binary.NativeEndian.PutUint32(buf[at:], version)
		buf[at+walIndexIsInitOffset] = isInit
		binary.NativeEndian.PutUint32(buf[at+walIndexMxFrame:], frames)
	}
	binary.NativeEndian.PutUint32(buf[walIndexBackfill:], backfilled)
	return buf
}

// saltedWALIndexBytes is a healthy WAL-index header of the log SALT names.
func saltedWALIndexBytes(frames, backfilled uint32, salt [2]uint32) []byte {
	content := walIndexBytes(walIndexVersion, 1, frames, backfilled)
	for _, at := range []int{0, walIndexHeaderSize} {
		binary.NativeEndian.PutUint32(content[at+walIndexSalt:], salt[0])
		binary.NativeEndian.PutUint32(content[at+walIndexSalt+4:], salt[1])
	}
	return content
}

func openBytes(t *testing.T, content []byte) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "index-shm")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { f.Close() }) //nolint:errcheck // best-effort test teardown
	return f
}

// ---- the WAL-index reading ----

func TestReadWALIndexReadsTheFrameCountAndTheBackfillMark(t *testing.T) {
	// Arrange
	f := openBytes(t, walIndexBytes(walIndexVersion, 1, 1200, 700))

	// Act
	index, err := readWALIndex(f)

	// Assert
	if err != nil {
		t.Fatalf("readWALIndex: %v", err)
	}
	if index.frames != 1200 || index.backfilled != 700 || index.pending() != 500 {
		t.Fatalf("index = %+v pending=%d, want frames=1200 backfilled=700 pending=500", index, index.pending())
	}
}

func TestReadWALIndexReadsTheLogsSalt(t *testing.T) {
	// Arrange: both header copies carry the same salt, as SQLite writes them.
	f := openBytes(t, saltedWALIndexBytes(10, 0, [2]uint32{0xdeadbeef, 7}))

	// Act
	index, err := readWALIndex(f)

	// Assert
	if err != nil {
		t.Fatalf("readWALIndex: %v", err)
	}
	if index.salt != [2]uint32{0xdeadbeef, 7} {
		t.Fatalf("salt = %v, want [0xdeadbeef 7]", index.salt)
	}
}

func TestReadWALIndexRefusesAHeaderThatCannotBeTrusted(t *testing.T) {
	torn := walIndexBytes(walIndexVersion, 1, 10, 0)
	binary.NativeEndian.PutUint32(torn[walIndexHeaderSize+walIndexMxFrame:], 11)
	tests := []struct {
		name    string
		content []byte
		want    string
	}{
		{"the two header copies disagree", torn, "two copies disagree"},
		{"an unknown format version", walIndexBytes(1, 1, 10, 0), "version 1"},
		{"a header SQLite has not initialized", walIndexBytes(walIndexVersion, 0, 10, 0), "not initialized"},
		{"a file shorter than the header", []byte{1, 2, 3}, "reading the WAL-index header"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			f := openBytes(t, test.content)

			// Act
			_, err := readWALIndex(f)

			// Assert
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("readWALIndex = %v, want an error mentioning %q", err, test.want)
			}
		})
	}
}

func TestAWritersReleaseHandsTheWALReadingToTheCheckpointJob(t *testing.T) {
	// Arrange
	d, _ := newFileStore(t)

	// Act
	writeOne(t, d, "a")

	// Assert
	index, seen, err := d.walReading()
	if err != nil || !seen || index.pending() <= 0 {
		t.Fatalf("walReading = %+v seen=%v err=%v, want a reading with frames waiting", index, seen, err)
	}
	select {
	case <-d.wal.kick:
	default:
		t.Fatal("the release did not wake the checkpoint job")
	}
}

func TestAFailedWALReadingIsLoggedAtErrorAndStillWakesTheJob(t *testing.T) {
	// Arrange: a descriptor that can no longer be read.
	d, s := newFileStore(t)
	broken := openBytes(t, walIndexBytes(walIndexVersion, 1, 1, 0))
	broken.Close() //nolint:errcheck // closed on purpose: every read now fails
	d.wal.shm = broken
	t.Cleanup(func() { d.wal.shm = nil })

	// Act
	d.observeWAL()

	// Assert
	s.assertLogged(t, "error", "reading the WAL-index header failed")
	if _, _, err := d.walReading(); err == nil {
		t.Fatal("walReading carried no error after a failed read")
	}
	select {
	case <-d.wal.kick:
	default:
		t.Fatal("a failed reading did not wake the checkpoint job")
	}
}

// ---- one checkpoint ----

func TestCheckpointCopiesEveryWaitingFrame(t *testing.T) {
	// Arrange
	d, _ := newFileStore(t)
	writeOne(t, d, "a")

	// Act
	result, err := d.Checkpoint(ctx(), TriggerGrowth)

	// Assert
	if err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	if result.Skipped || result.WALFrames == 0 || result.Checkpointed != result.WALFrames {
		t.Fatalf("result = %+v, want every frame checkpointed", result)
	}
}

func TestCheckpointIsLoggedWithItsPagesDurationAndClass(t *testing.T) {
	// Arrange
	d, s := newFileStore(t)
	writeOne(t, d, "a")

	// Act
	result, err := d.Checkpoint(ctx(), TriggerIdle)

	// Assert
	if err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	records := checkpointRecords(t, s)
	if len(records) != 1 {
		t.Fatalf("got %d checkpoint records, want 1; log was:\n%s", len(records), s.file.String())
	}
	record := records[0]
	context, _ := record["context"].(map[string]any)
	if record["level"] != "info" || context["write_class"] != "bulk" || context["statement"] != StatementWALCheckpoint {
		t.Fatalf("record = %v, want an info record naming the bulk class and the wal_checkpoint family", record)
	}
	if rows, _ := context["rows"].(float64); int64(rows) != result.Checkpointed || rows == 0 {
		t.Fatalf("record rows = %v, want the %d pages copied", context["rows"], result.Checkpointed)
	}
	for _, key := range []string{"duration_ms", "lock_wait_ms", "exec_ms"} {
		if _, ok := context[key]; !ok {
			t.Fatalf("record has no %s: %v", key, record)
		}
	}
	if message, _ := record["message"].(string); !strings.Contains(message, "trigger=idle") || !strings.Contains(message, "mode=PASSIVE") {
		t.Fatalf("message = %q, want the trigger and the mode named", message)
	}
}

func TestCheckpointSkipsWhenNoFrameIsWaiting(t *testing.T) {
	// Arrange
	d, s := newFileStore(t)
	writeOne(t, d, "a")
	if _, err := d.Checkpoint(ctx(), TriggerGrowth); err != nil {
		t.Fatalf("first Checkpoint: %v", err)
	}
	ran := false
	d.runCheckpoint = func(context.Context) (int, int64, int64, error) {
		ran = true
		return 0, 0, 0, nil
	}

	// Act
	result, err := d.Checkpoint(ctx(), TriggerIdle)

	// Assert
	if err != nil || !result.Skipped || ran {
		t.Fatalf("second Checkpoint = %+v err=%v ran=%v, want a skip that runs no checkpoint", result, err, ran)
	}
	if n := len(checkpointRecords(t, s)); n != 1 {
		t.Fatalf("got %d normal checkpoint records, want only the first checkpoint's", n)
	}
}

func TestCheckpointQueuesInTheBulkTierWhileAnInteractiveWriterHoldsTheWriter(t *testing.T) {
	// Arrange: an interactive writer holds the one writer.
	d, _ := newFileStore(t)
	writeOne(t, d, "a")
	queued := make(chan WriteClass, 1)
	d.queuedForWrite = func(class WriteClass) { queued <- class }
	ran := make(chan struct{}, 1)
	d.runCheckpoint = func(c context.Context) (int, int64, int64, error) {
		ran <- struct{}{}
		return d.passiveCheckpoint(c)
	}
	release, err := d.acquireWrite(ctx(), WriteInteractive)
	if err != nil {
		t.Fatalf("acquireWrite: %v", err)
	}

	// Act
	done := make(chan error, 1)
	go func() {
		_, err := d.Checkpoint(ctx(), TriggerGrowth)
		done <- err
	}()
	class := <-queued

	// Assert: it queued as bulk, and had not run when it did.
	if class != WriteBulk {
		t.Fatalf("the checkpoint queued as %v, want bulk", class)
	}
	select {
	case <-ran:
		t.Fatal("the checkpoint ran while an interactive writer held the writer")
	default:
	}
	release()
	if err := <-done; err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
}

func TestAQueuedInteractiveWriterIsHandedTheWriterBeforeAQueuedCheckpoint(t *testing.T) {
	// Arrange: hold the writer, queue a checkpoint, then queue an interactive
	// write behind it.
	d, _ := newFileStore(t)
	writeOne(t, d, "a")
	queued := make(chan WriteClass, 2)
	d.queuedForWrite = func(class WriteClass) { queued <- class }
	var mu sync.Mutex
	var order []string
	d.runCheckpoint = func(c context.Context) (int, int64, int64, error) {
		mu.Lock()
		order = append(order, "checkpoint")
		mu.Unlock()
		return d.passiveCheckpoint(c)
	}
	d.transactionCommitted = func(class WriteClass) {
		mu.Lock()
		order = append(order, class.String())
		mu.Unlock()
	}
	release, err := d.acquireWrite(ctx(), WriteInteractive)
	if err != nil {
		t.Fatalf("acquireWrite: %v", err)
	}
	checkpointed := make(chan error, 1)
	go func() {
		_, err := d.Checkpoint(ctx(), TriggerGrowth)
		checkpointed <- err
	}()
	<-queued
	wrote := make(chan error, 1)
	go func() {
		entry := pageEntry("w-b", "u-b", "agent-1", frameItem(activityFrame("agent-1", "act-b", prose())))
		_, err := d.WriteBatch(ctx(), "test-producer", WriteInteractive, batch(entry), nil)
		wrote <- err
	}()
	<-queued

	// Act
	release()
	if err := <-wrote; err != nil {
		t.Fatalf("WriteBatch: %v", err)
	}
	if err := <-checkpointed; err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}

	// Assert
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 2 || order[0] != "interactive" || order[1] != "checkpoint" {
		t.Fatalf("the writer was handed out in order %v, want [interactive checkpoint]", order)
	}
}

func TestAFailedCheckpointIsLoggedAtErrorAndReturned(t *testing.T) {
	// Arrange
	d, s := newFileStore(t)
	writeOne(t, d, "a")
	failOnce(d)

	// Act
	_, err := d.Checkpoint(ctx(), TriggerGrowth)

	// Assert
	if !errors.Is(err, ErrStorage) {
		t.Fatalf("Checkpoint = %v, want a storage failure", err)
	}
	s.assertLogged(t, "error", "running the growth-triggered checkpoint")
	records := checkpointRecords(t, s)
	if len(records) != 1 || records[0]["level"] != "error" {
		t.Fatalf("records = %v, want exactly one error record", records)
	}
	context, _ := records[0]["context"].(map[string]any)
	if cause, _ := context["error"].(string); !strings.Contains(cause, "disk I/O error") {
		t.Fatalf("context error = %q, want the checkpoint's own failure", cause)
	}
}

func TestCheckpointFailsLoudlyWhenTheWALIndexCannotBeRead(t *testing.T) {
	// Arrange
	d, s := newFileStore(t)
	broken := openBytes(t, walIndexBytes(walIndexVersion, 1, 1, 0))
	broken.Close() //nolint:errcheck // closed on purpose: every read now fails
	d.wal.shm = broken
	t.Cleanup(func() { d.wal.shm = nil })

	// Act
	_, err := d.Checkpoint(ctx(), TriggerIdle)

	// Assert
	if !errors.Is(err, ErrStorage) {
		t.Fatalf("Checkpoint = %v, want a storage failure", err)
	}
	s.assertLogged(t, "error", "reading the WAL-index for the idle-triggered checkpoint")
}

func TestACheckpointThatCopiedNothingIsNarratedRatherThanRecorded(t *testing.T) {
	// Arrange: a reader pins every waiting frame, so the pass copies none.
	d, s := newFileStore(t)
	writeOne(t, d, "a")
	d.runCheckpoint = func(context.Context) (int, int64, int64, error) { return 0, 5, 0, nil }

	// Act
	result, err := d.Checkpoint(ctx(), TriggerGrowth)

	// Assert
	if err != nil || result.Checkpointed != 0 {
		t.Fatalf("Checkpoint = %+v err=%v, want a pass that copied nothing", result, err)
	}
	if records := checkpointRecords(t, s); len(records) != 0 {
		t.Fatalf("a pass that copied nothing wrote normal records: %v", records)
	}
	narrated := false
	for _, record := range s.records(t) {
		if record["operation"] == CheckpointOperation && record["verbosity"] == "verbose" {
			narrated = true
		}
	}
	if !narrated {
		t.Fatalf("a pass that copied nothing left no verbose record; log was:\n%s", s.file.String())
	}
}

func TestACheckpointWhoseCallerHungUpIsRecordedAsAbandoned(t *testing.T) {
	// Arrange
	d, s := newFileStore(t)
	canceled, cancel := context.WithCancel(ctx())
	cancel()

	// Act
	_, err := d.Checkpoint(canceled, TriggerIdle)

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Checkpoint = %v, want the caller's cancellation", err)
	}
	s.assertLogged(t, "info", "abandoned")
	if errorsLogged := recordsAtLevel(t, s, "error"); len(errorsLogged) != 0 {
		t.Fatalf("a hung-up caller logged errors: %v", errorsLogged)
	}
}

// ---- the job's triggers ----

func TestTheJobCheckpointsOnceTheWALGrowsPastThePolicy(t *testing.T) {
	// Arrange
	d, _ := newFileStore(t)
	_, runs := startCheckpoints(t, d, CheckpointPolicy{Pages: 1})

	// Act
	writeOne(t, d, "a")

	// Assert
	run := <-runs
	if run.err != nil || run.result.Trigger != TriggerGrowth || run.result.Checkpointed == 0 {
		t.Fatalf("run = %+v, want a growth checkpoint that copied frames", run)
	}
}

func TestTheJobWaitsBelowTheGrowthThresholdAndArmsTheIdleTrigger(t *testing.T) {
	// Arrange
	d, _ := newFileStore(t)
	idle, runs := startCheckpoints(t, d, CheckpointPolicy{Pages: 1 << 30, Idle: 3 * time.Second})
	idle.NextAsked() // armed at start

	// Act
	writeOne(t, d, "a")

	// Assert: the write re-armed the idle timer at the policy's interval, and
	// ran nothing.
	if after := idle.NextAsked(); after != 3*time.Second {
		t.Fatalf("idle timer armed for %v, want the policy's 3s", after)
	}
	select {
	case run := <-runs:
		t.Fatalf("a checkpoint ran below the growth threshold: %+v", run)
	default:
	}
}

func TestTheJobCheckpointsWhenTheWriterGoesIdle(t *testing.T) {
	// Arrange
	d, _ := newFileStore(t)
	idle, runs := startCheckpoints(t, d, CheckpointPolicy{Pages: 1 << 30})
	idle.NextAsked()
	writeOne(t, d, "a")

	// Act
	idle.EndNext()

	// Assert
	run := <-runs
	if run.err != nil || run.result.Trigger != TriggerIdle || run.result.Checkpointed == 0 {
		t.Fatalf("run = %+v, want an idle checkpoint that copied frames", run)
	}
}

func TestTheJobRetriesAFailedGrowthCheckpointAtTheNextWrite(t *testing.T) {
	// Arrange
	d, s := newFileStore(t)
	failOnce(d)
	_, runs := startCheckpoints(t, d, CheckpointPolicy{Pages: 1})
	writeOne(t, d, "a")
	if first := <-runs; first.err == nil {
		t.Fatalf("first run = %+v, want the injected failure", first)
	}

	// Act
	writeOne(t, d, "b")

	// Assert
	retry := <-runs
	if retry.err != nil || retry.result.Trigger != TriggerGrowth || retry.result.Checkpointed == 0 {
		t.Fatalf("retry = %+v, want the growth checkpoint to succeed", retry)
	}
	s.assertLogged(t, "error", "running the growth-triggered checkpoint")
}

func TestTheJobRetriesAFailedIdleCheckpointAtTheNextIdle(t *testing.T) {
	// Arrange
	d, s := newFileStore(t)
	failOnce(d)
	idle, runs := startCheckpoints(t, d, CheckpointPolicy{Pages: 1 << 30})
	idle.NextAsked()
	writeOne(t, d, "a")
	idle.EndNext()
	if first := <-runs; first.err == nil {
		t.Fatalf("first run = %+v, want the injected failure", first)
	}

	// Act: the failure re-armed the idle trigger.
	idle.EndNext()

	// Assert
	retry := <-runs
	if retry.err != nil || retry.result.Trigger != TriggerIdle || retry.result.Checkpointed == 0 {
		t.Fatalf("retry = %+v, want the idle checkpoint to succeed", retry)
	}
	s.assertLogged(t, "error", "running the idle-triggered checkpoint")
}

func TestTheJobArmsTheIdleTriggerWhenTheWALCannotBeRead(t *testing.T) {
	// Arrange
	d, s := newFileStore(t)
	idle, runs := startCheckpoints(t, d, CheckpointPolicy{Pages: 1})
	idle.NextAsked()
	broken := openBytes(t, walIndexBytes(walIndexVersion, 1, 1, 0))
	broken.Close() //nolint:errcheck // closed on purpose: every read now fails
	d.wal.shm = broken
	t.Cleanup(func() { d.wal.shm = nil })

	// Act
	writeOne(t, d, "a")

	// Assert: growth cannot be told, so the idle trigger is what retries.
	idle.NextAsked()
	select {
	case run := <-runs:
		t.Fatalf("a checkpoint ran on a reading that failed: %+v", run)
	default:
	}
	s.assertLogged(t, "error", "reading the WAL-index header failed")
}

func TestTheJobRearmsTheIdleTriggerWhenAReaderCutACheckpointShort(t *testing.T) {
	// Arrange: the pass leaves half the frames behind a reader.
	d, _ := newFileStore(t)
	d.runCheckpoint = func(context.Context) (int, int64, int64, error) { return 0, 10, 5, nil }
	idle, runs := startCheckpoints(t, d, CheckpointPolicy{Pages: 1})
	idle.NextAsked()

	// Act
	writeOne(t, d, "a")

	// Assert
	if run := <-runs; run.err != nil || run.result.Checkpointed != 5 {
		t.Fatalf("run = %+v, want the short pass", run)
	}
	idle.NextAsked()
}

func TestTheRealIdleTimerIsATimeTimer(t *testing.T) {
	// Arrange
	d, _ := newFileStore(t)
	timer := d.jobWaits().NewTimer(time.Hour)

	// Act
	stopped := timer.Stop()

	// Assert
	if !stopped || timer.C == nil {
		t.Fatalf("Stop = %v C = %v, want a live timer stopped before it fired", stopped, timer.C)
	}
}

func TestTheJobStopsWhenItsContextEnds(t *testing.T) {
	// Arrange
	d, _ := newFileStore(t)
	d.jobClock = clocktest.NewFake(t, time.Unix(0, 0))
	jobCtx, cancel := context.WithCancel(ctx())
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.RunCheckpoints(jobCtx, CheckpointPolicy{})
	}()

	// Act
	cancel()

	// Assert
	<-done
}

func TestCheckpointPolicyTakesTheDefaultsForZeroValues(t *testing.T) {
	// Arrange
	var policy CheckpointPolicy

	// Act
	resolved := policy.resolve()

	// Assert
	if resolved.Pages != DefaultCheckpointPages || resolved.Idle != DefaultCheckpointIdle || resolved.PinWarnAfter != DefaultPinWarnAfter {
		t.Fatalf("resolved = %+v, want the shipped defaults", resolved)
	}
}

// ---- the WAL pin ----

func TestReadWALIndexReadsEveryReaderMark(t *testing.T) {
	// Arrange
	content := walIndexBytes(walIndexVersion, 1, 1200, 700)
	for i, mark := range []uint32{0, 47481, 900, 0xffffffff, 12} {
		binary.NativeEndian.PutUint32(content[walIndexReadMark+4*i:], mark)
	}
	f := openBytes(t, content)

	// Act
	index, err := readWALIndex(f)

	// Assert
	if err != nil {
		t.Fatalf("readWALIndex: %v", err)
	}
	if index.readMarks != [walReadMarks]uint32{0, 47481, 900, 0xffffffff, 12} {
		t.Fatalf("readMarks = %v", index.readMarks)
	}
}

// holdReadSnapshot opens a read transaction and reads through it, so its
// snapshot is held until the returned function ends it.
func holdReadSnapshot(t *testing.T, d *DB) func() {
	t.Helper()
	tx, release, err := d.beginRead(ctx())
	if err != nil {
		t.Fatalf("beginRead: %v", err)
	}
	var n int
	if err := tx.QueryRowContext(ctx(), `SELECT COUNT(*) FROM entry`).Scan(&n); err != nil {
		t.Fatalf("SELECT: %v", err)
	}
	var once sync.Once
	end := func() {
		once.Do(func() {
			d.endTx(tx, logging.Fields{Operation: "store.db.test"})
			release()
		})
	}
	t.Cleanup(end)
	return end
}

// newClockedFileStore is newFileStore on the caller's monotonic clock.
func newClockedFileStore(t *testing.T, clock *clocktest.Fake) (*DB, *sink) {
	t.Helper()
	s, log := newSink(t)
	d, err := OpenWithOptions(filepath.Join(t.TempDir(), "store.db"), log, Options{Now: func() int64 { return testNow }, Clock: clock.Now, unsynced: true})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	t.Cleanup(func() { d.Close() }) //nolint:errcheck // best-effort test teardown
	return d, s
}

// pinnedStore is a store whose WAL holds frames a reader's snapshot pins: the
// WAL was folded, a reader took its snapshot, and one more write followed.
func pinnedStore(t *testing.T, clock *clocktest.Fake) (*DB, *sink, func()) {
	t.Helper()
	d, s := newClockedFileStore(t, clock)
	writeOne(t, d, "a")
	if _, err := d.Checkpoint(ctx(), TriggerIdle); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	end := holdReadSnapshot(t, d)
	writeOne(t, d, "b")
	return d, s, end
}

func TestACheckpointAReaderPinsCopiesNothingAndReportsTheReadMarks(t *testing.T) {
	// Arrange
	d, _, _ := pinnedStore(t, clocktest.NewFake(t, time.Time{}))

	// Act
	result, err := d.Checkpoint(ctx(), TriggerIdle)

	// Assert
	if err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	if result.Copied != 0 || result.Checkpointed >= result.WALFrames {
		t.Fatalf("result = %+v, want nothing copied with frames waiting", result)
	}
	if len(result.ReadMarks) != walReadMarks {
		t.Fatalf("ReadMarks = %v, want all %d reader slots", result.ReadMarks, walReadMarks)
	}
}

func TestACheckpointThatCopiesReportsWhatItCopied(t *testing.T) {
	// Arrange
	d, _ := newFileStore(t)
	writeOne(t, d, "a")

	// Act
	result, err := d.Checkpoint(ctx(), TriggerIdle)

	// Assert
	if err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	if result.Copied == 0 || result.Copied != result.Checkpointed || result.ReadMarks != nil {
		t.Fatalf("result = %+v, want every frame copied and no read marks taken", result)
	}
}

func TestTheWALPinWatch(t *testing.T) {
	pinned := CheckpointResult{WALFrames: 100, Checkpointed: 40, Copied: 0}
	copied := CheckpointResult{WALFrames: 100, Checkpointed: 100, Copied: 60}
	shortPass := CheckpointResult{WALFrames: 100, Checkpointed: 70, Copied: 30}
	skipped := CheckpointResult{WALFrames: 100, Checkpointed: 100, Skipped: true}
	restarted := CheckpointResult{WALFrames: 100, Checkpointed: 40, before: walIndex{salt: [2]uint32{1, 1}}}
	further := CheckpointResult{WALFrames: 100, Checkpointed: 60}
	start := time.Unix(1_700_000_000, 0)
	type step struct {
		result CheckpointResult
		at     time.Duration
		want   walPinEvent
		held   time.Duration
	}
	tests := []struct {
		name  string
		steps []step
	}{
		{"a checkpoint that copies is quiet", []step{{copied, 0, walPinQuiet, 0}}},
		{"the first pinned checkpoint opens a pin silently", []step{{pinned, 0, walPinQuiet, 0}}},
		{"a pin is reported once it outlasts the policy", []step{
			{pinned, 0, walPinQuiet, 0}, {pinned, time.Minute, walPinOutlasted, time.Minute}}},
		{"a pin short of the policy is not reported", []step{
			{pinned, 0, walPinQuiet, 0}, {pinned, time.Minute - time.Second, walPinQuiet, time.Minute - time.Second}}},
		{"a reported pin is reported only once", []step{
			{pinned, 0, walPinQuiet, 0}, {pinned, time.Minute, walPinOutlasted, time.Minute}, {pinned, 2 * time.Minute, walPinQuiet, 2 * time.Minute}}},
		{"a reported pin that copies again is released", []step{
			{pinned, 0, walPinQuiet, 0}, {pinned, time.Minute, walPinOutlasted, time.Minute}, {copied, 90 * time.Second, walPinReleased, 90 * time.Second}}},
		{"a partial copy ends the pin", []step{
			{pinned, 0, walPinQuiet, 0}, {pinned, time.Minute, walPinOutlasted, time.Minute}, {shortPass, 2 * time.Minute, walPinReleased, 2 * time.Minute}}},
		{"nothing left to copy ends the pin", []step{
			{pinned, 0, walPinQuiet, 0}, {pinned, time.Minute, walPinOutlasted, time.Minute}, {skipped, 2 * time.Minute, walPinReleased, 2 * time.Minute}}},
		{"an unreported pin ends silently", []step{
			{pinned, 0, walPinQuiet, 0}, {copied, time.Second, walPinQuiet, time.Second}}},
		{"another log is another pin", []step{
			{pinned, 0, walPinQuiet, 0}, {restarted, time.Minute, walPinQuiet, 0}, {restarted, 2 * time.Minute, walPinOutlasted, time.Minute}}},
		{"a log somebody else copied more of is another pin", []step{
			{pinned, 0, walPinQuiet, 0}, {further, time.Minute, walPinQuiet, 0}, {further, 2 * time.Minute, walPinOutlasted, time.Minute}}},
		{"a reported pin ends with its log", []step{
			{pinned, 0, walPinQuiet, 0}, {pinned, time.Minute, walPinOutlasted, time.Minute},
			{restarted, 2 * time.Minute, walPinReleased, 2 * time.Minute}, {restarted, 3 * time.Minute, walPinOutlasted, time.Minute}}},
		{"a released pin starts over", []step{
			{pinned, 0, walPinQuiet, 0}, {copied, time.Second, walPinQuiet, time.Second},
			{pinned, time.Hour, walPinQuiet, 0}, {pinned, time.Hour + time.Minute, walPinOutlasted, time.Minute}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			var watch walPinWatch
			for i, s := range test.steps {
				// Act
				event, held := watch.observe(s.result, start.Add(s.at), time.Minute)

				// Assert
				if event != s.want || held != s.held {
					t.Fatalf("step %d: observe = (%v, %v), want (%v, %v)", i, event, held, s.want, s.held)
				}
			}
		})
	}
}

func walPinRecords(t *testing.T, s *sink) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, record := range s.records(t) {
		if record["operation"] == WALPinOperation {
			out = append(out, record)
		}
	}
	return out
}

// runPinnedJob starts the job on a pinned store and runs its first idle
// checkpoint, which opens the pin. The store's pending write kicked the job
// before it started, so the job arms twice: at start, then for that kick.
func runPinnedJob(t *testing.T, clock *clocktest.Fake) (*DB, *sink, func(), *clocktest.Fake, <-chan checkpointRun) {
	t.Helper()
	d, s, end := pinnedStore(t, clock)
	idle, runs := startCheckpoints(t, d, CheckpointPolicy{Pages: 1 << 30, PinWarnAfter: time.Minute})
	idle.NextAsked()
	idle.EndNext()
	if run := <-runs; run.err != nil || run.result.Copied != 0 {
		t.Fatalf("first run = %+v, want a pinned checkpoint", run)
	}
	return d, s, end, idle, runs
}

func TestTheJobWarnsOnceAPinOutlastsThePolicy(t *testing.T) {
	// Arrange
	clock := clocktest.NewFake(t, time.Time{})
	_, s, _, idle, runs := runPinnedJob(t, clock)
	clock.Advance(time.Minute)

	// Act
	idle.EndNext()
	<-runs

	// Assert
	records := walPinRecords(t, s)
	if len(records) != 1 || records[0]["level"] != "warn" {
		t.Fatalf("pin records = %v, want one warning; log was:\n%s", records, s.file.String())
	}
	s.assertLogged(t, "warn", "a reader has pinned the WAL for at least 1m0s")
}

func TestTheJobsPinWarningCarriesTheWALAndReadPoolState(t *testing.T) {
	// Arrange
	clock := clocktest.NewFake(t, time.Time{})
	_, s, _, idle, runs := runPinnedJob(t, clock)
	clock.Advance(time.Minute)

	// Act
	idle.EndNext()
	<-runs

	// Assert
	records := walPinRecords(t, s)
	if len(records) != 1 {
		t.Fatalf("pin records = %v, want one", records)
	}
	context, _ := records[0]["context"].(map[string]any)
	for _, key := range []string{"wal_frames", "wal_backfilled", "wal_read_marks", "read_pool_open", "read_pool_in_use", "read_pool_idle", "db"} {
		if _, ok := context[key]; !ok {
			t.Fatalf("pin warning has no %s: %v", key, context)
		}
	}
	if context["wal_pinned_for_ms"] != float64(time.Minute.Milliseconds()) {
		t.Fatalf("wal_pinned_for_ms = %v, want %d", context["wal_pinned_for_ms"], time.Minute.Milliseconds())
	}
	if context["read_pool_in_use"] != float64(1) {
		t.Fatalf("read_pool_in_use = %v, want the one connection the held read occupies", context["read_pool_in_use"])
	}
}

func TestTheJobRecordsTheEndOfAReportedPin(t *testing.T) {
	// Arrange
	clock := clocktest.NewFake(t, time.Time{})
	_, s, end, idle, runs := runPinnedJob(t, clock)
	clock.Advance(time.Minute)
	idle.EndNext()
	<-runs
	end()
	clock.Advance(time.Second)

	// Act
	idle.EndNext()
	<-runs

	// Assert
	records := walPinRecords(t, s)
	if len(records) != 2 || records[1]["level"] != "info" {
		t.Fatalf("pin records = %v, want the warning then an info release; log was:\n%s", records, s.file.String())
	}
	s.assertLogged(t, "info", "the WAL pin ended after at least 1m1s")
}

func TestTheJobIsSilentAboutAPinThatEndsInsideThePolicy(t *testing.T) {
	// Arrange
	clock := clocktest.NewFake(t, time.Time{})
	_, s, end, idle, runs := runPinnedJob(t, clock)
	end()
	clock.Advance(time.Second)

	// Act
	idle.EndNext()
	<-runs

	// Assert
	if records := walPinRecords(t, s); len(records) != 0 {
		t.Fatalf("pin records = %v, want none for a pin shorter than the policy", records)
	}
}

// Two readers that each hold the log for a moment are no pin, when a rewrite copied
// the log between the job's two looks.
func TestARewritesCopyBetweenTwoChecksEndsAPin(t *testing.T) {
	// Arrange
	d, _, end := pinnedStore(t, clocktest.NewFake(t, time.Time{}))
	first, err := d.Checkpoint(ctx(), TriggerIdle)
	if err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	end()
	defer holdReadSnapshot(t, d)()
	if err := d.copyWaiting(ctx()); err != nil {
		t.Fatalf("copyWaiting: %v", err)
	}
	writeOne(t, d, "c")
	second, err := d.Checkpoint(ctx(), TriggerIdle)
	if err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	if first.Copied != 0 || second.Copied != 0 || second.Checkpointed >= second.WALFrames {
		t.Fatalf("the checkpoints = %+v and %+v, want both pinned", first, second)
	}
	var watch walPinWatch
	watch.observe(first, time.Time{}, time.Minute)

	// Act
	event, held := watch.observe(second, time.Time{}.Add(time.Hour), time.Minute)

	// Assert
	if event != walPinQuiet || held != 0 {
		t.Fatalf("observe = (%v, %v), want a new pin", event, held)
	}
}

func TestTheWALPinWatchTracksAPinOpenedAtTheClocksZeroInstant(t *testing.T) {
	// Arrange
	var watch walPinWatch
	pinned := CheckpointResult{WALFrames: 100, Checkpointed: 40}
	watch.observe(pinned, time.Time{}, time.Minute)

	// Act
	event, held := watch.observe(pinned, time.Time{}.Add(time.Minute), time.Minute)

	// Assert
	if event != walPinOutlasted || held != time.Minute {
		t.Fatalf("observe = (%v, %v), want the pin reported after 1m", event, held)
	}
}

// ---- a checkpoint holds the writer only at the bound ----

// stallCheckpoints makes every checkpoint stop inside its pass, after its
// first WAL-index reading, until the returned release is called. stalled
// receives once per checkpoint that reached the pass.
func stallCheckpoints(t *testing.T, d *DB) (stalled <-chan struct{}, release func()) {
	t.Helper()
	reached := make(chan struct{}, 1)
	hold := make(chan struct{})
	d.runCheckpoint = func(c context.Context) (int, int64, int64, error) {
		reached <- struct{}{}
		<-hold
		return d.passiveCheckpoint(c)
	}
	var once sync.Once
	release = func() { once.Do(func() { close(hold) }) }
	t.Cleanup(release)
	return reached, release
}

// TestAReadAndAWriteCompleteWhileACheckpointIsStalled is the structural
// assertion behind the checkpoint connection. Each operation runs
// SYNCHRONOUSLY while a checkpoint is held inside its pass: if the pass ever
// holds the writer again, a write does not fail slowly, it never returns, and
// the package timeout says so.
func TestAReadAndAWriteCompleteWhileACheckpointIsStalled(t *testing.T) {
	tests := []struct {
		name string
		op   func(t *testing.T, d *DB)
	}{
		{
			name: "the sidecar's cursor read",
			op: func(t *testing.T, d *DB) {
				if _, err := d.Cursors(ctx(), nil); err != nil {
					t.Fatalf("Cursors while a checkpoint was stalled: %v", err)
				}
			},
		},
		{
			name: "an interactive write",
			op: func(t *testing.T, d *DB) {
				entry := pageEntry("w-i", "u-i", "agent-1", frameItem(activityFrame("agent-1", "act-i", prose())))
				if _, err := d.WriteBatch(ctx(), "test-producer", WriteInteractive, batch(entry), nil); err != nil {
					t.Fatalf("interactive WriteBatch while a checkpoint was stalled: %v", err)
				}
			},
		},
		{
			name: "a bulk write",
			op: func(t *testing.T, d *DB) {
				entry := pageEntry("w-b", "u-b", "agent-1", frameItem(activityFrame("agent-1", "act-b", prose())))
				if _, err := d.WriteBatch(ctx(), "test-producer", WriteBulk, batch(entry), nil); err != nil {
					t.Fatalf("bulk WriteBatch while a checkpoint was stalled: %v", err)
				}
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange: a checkpoint stalled inside its pass.
			d, _ := newFileStore(t)
			writeOne(t, d, "a")
			stalled, release := stallCheckpoints(t, d)
			done := make(chan error, 1)
			go func() {
				_, err := d.Checkpoint(ctx(), TriggerIdle)
				done <- err
			}()
			<-stalled

			// Act
			test.op(t, d)

			// Assert: the checkpoint was still inside its pass throughout,
			// and finishes once let go.
			select {
			case err := <-done:
				t.Fatalf("the checkpoint returned (%v) before it was released", err)
			default:
			}
			release()
			if err := <-done; err != nil {
				t.Fatalf("Checkpoint: %v", err)
			}
		})
	}
}

// TestTheCheckpointConnectionCheckpointsBesideAnOpenWriteTransaction pins the
// SQLite behavior the design rests on: the real PASSIVE checkpoint, on the
// checkpoint connection, completes while a write transaction holds the WAL
// write lock with its own uncommitted change.
func TestTheCheckpointConnectionCheckpointsBesideAnOpenWriteTransaction(t *testing.T) {
	// Arrange
	d, _ := newFileStore(t)
	writeOne(t, d, "a")
	tx, release, err := d.beginWrite(ctx(), WriteInteractive)
	if err != nil {
		t.Fatalf("beginWrite: %v", err)
	}
	defer release()
	defer tx.Rollback() //nolint:errcheck // the fixture write is never committed
	if _, err := tx.ExecContext(ctx(), `DELETE FROM cursor`); err != nil {
		t.Fatalf("the fixture write did not take the write lock: %v", err)
	}

	// Act
	busy, frames, checkpointed, err := d.passiveCheckpoint(ctx())

	// Assert
	if err != nil {
		t.Fatalf("passiveCheckpoint beside an open write: %v", err)
	}
	if busy != 0 || frames == 0 || checkpointed != frames {
		t.Fatalf("passiveCheckpoint = busy=%d frames=%d checkpointed=%d, want every committed frame copied", busy, frames, checkpointed)
	}
}

// TestACheckpointWhoseLogRestartedBeforeItsResultWasReadCountsTheWholeLog
// reproduces the one race a checkpoint off the writer meets: its pass copies
// every frame, a producer's commit restarts the log, and the pass then reads
// the backfill mark of the NEW log.
func TestACheckpointWhoseLogRestartedBeforeItsResultWasReadCountsTheWholeLog(t *testing.T) {
	// Arrange
	d, s := newFileStore(t)
	writeOne(t, d, "a")
	d.runCheckpoint = func(c context.Context) (int, int64, int64, error) {
		busy, frames, _, err := d.passiveCheckpoint(c)
		if err != nil {
			return 0, 0, 0, err
		}
		writeOne(t, d, "restarts-the-log")
		// The new log's backfill mark, as the racing pass would read it.
		return busy, frames, 0, nil
	}

	// Act
	result, err := d.Checkpoint(ctx(), TriggerGrowth)

	// Assert
	if err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	if result.WALFrames == 0 || result.Checkpointed != result.WALFrames || result.Copied != result.WALFrames {
		t.Fatalf("result = %+v, want the whole log counted as copied", result)
	}
	if records := checkpointRecords(t, s); len(records) != 1 || records[0]["level"] != "info" {
		t.Fatalf("records = %v, want the one info record of a checkpoint that copied", records)
	}
}

// TestTheSecondWALReadingNoticesARestart pins the premise of the test above:
// the commit after a whole-log checkpoint really does restart the log, which
// is what the salt says.
func TestTheSecondWALReadingNoticesARestart(t *testing.T) {
	// Arrange
	d, _ := newFileStore(t)
	writeOne(t, d, "a")
	before, _, err := d.readWALUnderWriter(ctx())
	if err != nil {
		t.Fatalf("first reading: %v", err)
	}
	if _, _, _, err := d.passiveCheckpoint(ctx()); err != nil {
		t.Fatalf("passiveCheckpoint: %v", err)
	}
	writeOne(t, d, "b")

	// Act
	after, _, err := d.readWALUnderWriter(ctx())

	// Assert
	if err != nil {
		t.Fatalf("second reading: %v", err)
	}
	if after.salt == before.salt {
		t.Fatalf("salt %v did not change across a restart", after.salt)
	}
}

func TestCheckpointFailsLoudlyWhenTheSecondWALReadingFails(t *testing.T) {
	// Arrange: the pass itself breaks the descriptor every reading uses.
	d, s := newFileStore(t)
	writeOne(t, d, "a")
	d.runCheckpoint = func(c context.Context) (int, int64, int64, error) {
		busy, frames, checkpointed, err := d.passiveCheckpoint(c)
		d.wal.shm.Close() //nolint:errcheck // closed on purpose: the next read fails
		return busy, frames, checkpointed, err
	}
	t.Cleanup(func() { d.wal.shm = nil })

	// Act
	_, err := d.Checkpoint(ctx(), TriggerGrowth)

	// Assert
	if !errors.Is(err, ErrStorage) {
		t.Fatalf("Checkpoint = %v, want a storage failure", err)
	}
	s.assertLogged(t, "error", "reading the WAL-index after the growth-triggered checkpoint")
}

func TestACheckpointWhoseCallerHungUpDuringThePassIsRecordedAsAbandoned(t *testing.T) {
	// Arrange: the caller hangs up while the pass runs, before the second
	// reading queues.
	d, s := newFileStore(t)
	writeOne(t, d, "a")
	hungUp, cancel := context.WithCancel(ctx())
	defer cancel()
	d.runCheckpoint = func(c context.Context) (int, int64, int64, error) {
		busy, frames, checkpointed, err := d.passiveCheckpoint(c)
		cancel()
		return busy, frames, checkpointed, err
	}

	// Act
	_, err := d.Checkpoint(hungUp, TriggerIdle)

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Checkpoint = %v, want the caller's cancellation", err)
	}
	s.assertLogged(t, "info", "abandoned")
	if errorsLogged := recordsAtLevel(t, s, "error"); len(errorsLogged) != 0 {
		t.Fatalf("a hung-up caller logged errors: %v", errorsLogged)
	}
}

func TestAWALReadingTakesTheWriterInTheBulkTierAndReportsItsWait(t *testing.T) {
	// Arrange: an interactive writer holds the writer, and the clock advances
	// while the reading waits.
	clock := clocktest.NewFake(t, time.Time{})
	_, log := newSink(t)
	d, err := OpenWithOptions(filepath.Join(t.TempDir(), "store.db"), log, Options{Now: func() int64 { return testNow }, Clock: clock.Now, unsynced: true})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	t.Cleanup(func() { d.Close() }) //nolint:errcheck // best-effort test teardown
	writeOne(t, d, "a")
	queued := make(chan WriteClass, 1)
	d.queuedForWrite = func(class WriteClass) { queued <- class }
	release, err := d.acquireWrite(ctx(), WriteInteractive)
	if err != nil {
		t.Fatalf("acquireWrite: %v", err)
	}
	type reading struct {
		index  walIndex
		waited time.Duration
		err    error
	}
	done := make(chan reading, 1)
	go func() {
		index, waited, err := d.readWALUnderWriter(ctx())
		done <- reading{index, waited, err}
	}()
	class := <-queued

	// Act
	clock.Advance(40 * time.Millisecond)
	release()
	got := <-done

	// Assert
	if class != WriteBulk {
		t.Fatalf("the reading queued as %v, want bulk", class)
	}
	if got.err != nil || got.index.frames == 0 {
		t.Fatalf("readWALUnderWriter = %+v, want a reading of the written WAL", got)
	}
	if got.waited != 40*time.Millisecond {
		t.Fatalf("waited = %v, want the 40ms it queued", got.waited)
	}
}

func TestCopyWaitingSaysWhatFailed(t *testing.T) {
	broken := errors.New("disk I/O error (10)")
	for _, tt := range []struct {
		name    string
		arrange func(t *testing.T, d *DB)
		want    error
		says    string
	}{
		{"nothing", func(*testing.T, *DB) {}, nil, ""},
		{"the copy", func(_ *testing.T, d *DB) {
			d.runCheckpoint = func(context.Context) (int, int64, int64, error) { return 0, 0, 0, broken }
		}, broken, "running the rewrite-triggered checkpoint"},
		{"the flush", func(_ *testing.T, d *DB) { d.files.sync = func(*os.File) error { return broken } }, broken, "syncing the database file for a rewrite"},
		{"opening the file to flush it", func(t *testing.T, d *DB) {
			opened := d.dbFile
			d.dbFile, d.path = nil, d.path+"-missing"
			t.Cleanup(func() { d.dbFile = opened })
		}, os.ErrNotExist, "opening the database file"},
		{"the reading", func(t *testing.T, d *DB) {
			d.wal.shm.Close() //nolint:errcheck // closed on purpose: the next read fails
			t.Cleanup(func() { d.wal.shm = nil })
		}, os.ErrClosed, "reading the WAL-index for the rewrite-triggered checkpoint"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _ := newFileStore(t)
			writeOne(t, d, "a")
			tt.arrange(t, d)

			// Act
			err := d.copyWaiting(ctx())

			// Assert
			if tt.want == nil {
				index, _, readErr := d.readWALUnderWriter(ctx())
				if err != nil || readErr != nil || index.pending() != 0 {
					t.Fatalf("copyWaiting = %v and left %d frames waiting (%v), want everything copied", err, index.pending(), readErr)
				}
				return
			}
			if !errors.Is(err, tt.want) || !strings.Contains(err.Error(), tt.says) {
				t.Fatalf("copyWaiting = %v, want %q for %v", err, tt.says, tt.want)
			}
		})
	}
}

// ---- the log restarts, and is bounded ----

// logState is a log as its WAL-index header describes it. Two states of one
// salt are the same log.
type logState struct{ frames, backfilled, salt uint32 }

func (s logState) bytes() []byte {
	return saltedWALIndexBytes(s.frames, s.backfilled, [2]uint32{s.salt, s.salt})
}

// scriptedPass is one checkpoint of a scripted log: what SQLite answers for it,
// and the log it leaves.
type scriptedPass struct {
	frames, checkpointed int64
	leaves               logState
}

// scriptedLog puts a store's WAL-index and its checkpoints under a script, so a
// test states exactly which commits land during which pass.
type scriptedLog struct {
	t      *testing.T
	d      *DB
	path   string
	passes []scriptedPass
	// held says, for each pass that ran, whether the writer was held during it.
	held []bool
	// during runs inside every pass, given its index. Nil does nothing.
	during func(pass int)
}

func newScriptedLog(t *testing.T, d *DB, first logState, passes ...scriptedPass) *scriptedLog {
	t.Helper()
	l := &scriptedLog{t: t, d: d, passes: passes}
	f := openBytes(t, first.bytes())
	l.path = f.Name()
	healthy := d.wal.shm
	d.wal.shm = f
	t.Cleanup(func() { d.wal.shm = healthy })
	d.runCheckpoint = l.run
	d.observeWAL()
	return l
}

// set makes the log STATE. Only one goroutine at a time touches the script: the
// job inside a pass, or the test while the job waits.
func (l *scriptedLog) set(state logState) error { return os.WriteFile(l.path, state.bytes(), 0o600) }

func (l *scriptedLog) run(context.Context) (int, int64, int64, error) {
	pass := len(l.held)
	l.d.writes.mu.Lock()
	l.held = append(l.held, l.d.writes.held)
	l.d.writes.mu.Unlock()
	if pass >= len(l.passes) {
		return 0, 0, 0, errors.New("the script has no such pass")
	}
	if l.during != nil {
		l.during(pass)
	}
	p := l.passes[pass]
	return 0, p.frames, p.checkpointed, l.set(p.leaves)
}

// settle reads the log as the last pass left it, as a commit's release would,
// and waits until the job has finished with that reading.
func (l *scriptedLog) settle() {
	l.d.observeWAL()
	awaitJob(l.d)
}

// awaitJob returns once the job has handled every wake sent before. The job
// takes a wake only when it has finished with the one before, and the signal
// holds one, so the second of these is accepted after all of them.
func awaitJob(d *DB) {
	d.wal.kick <- struct{}{}
	d.wal.kick <- struct{}{}
}

func TestAGrowthCheckpointIsFollowedByShortOnes(t *testing.T) {
	tests := []struct {
		name   string
		first  logState
		passes []scriptedPass
		held   []bool
	}{
		{
			name:   "none, when nothing arrived during it",
			first:  logState{100, 0, 1},
			passes: []scriptedPass{{100, 100, logState{100, 100, 1}}},
			held:   []bool{false},
		},
		{
			name:  "until one ends between two commits",
			first: logState{100, 0, 1},
			passes: []scriptedPass{
				{100, 100, logState{120, 100, 1}},
				{120, 120, logState{125, 120, 1}},
				{125, 125, logState{125, 125, 1}},
			},
			held: []bool{false, false, false},
		},
		{
			name:  "three at most, when commits land during every one",
			first: logState{100, 0, 1},
			passes: []scriptedPass{
				{100, 100, logState{120, 100, 1}},
				{120, 120, logState{130, 120, 1}},
				{130, 130, logState{135, 130, 1}},
				{135, 135, logState{138, 135, 1}},
			},
			held: []bool{false, false, false, false},
		},
		{
			name:   "none, when a commit restarted the log during it",
			first:  logState{100, 0, 1},
			passes: []scriptedPass{{100, 0, logState{8, 0, 2}}},
			held:   []bool{false},
		},
		{
			name:   "none, when a reader pinned everything it saw",
			first:  logState{100, 0, 1},
			passes: []scriptedPass{{100, 0, logState{120, 0, 1}}},
			held:   []bool{false},
		},
		{
			name:  "until one copies nothing",
			first: logState{100, 0, 1},
			passes: []scriptedPass{
				{100, 100, logState{120, 100, 1}},
				{120, 100, logState{130, 100, 1}},
			},
			held: []bool{false, false},
		},
		{
			name:  "which copy what a reader cut it short of",
			first: logState{100, 0, 1},
			passes: []scriptedPass{
				{100, 60, logState{110, 60, 1}},
				{110, 110, logState{110, 110, 1}},
			},
			held: []bool{false, false},
		},
		{
			name:  "the last of which holds the writer at the bound",
			first: logState{390, 0, 1},
			passes: []scriptedPass{
				{390, 390, logState{395, 390, 1}},
				{395, 395, logState{398, 395, 1}},
				{398, 398, logState{400, 398, 1}},
				{400, 400, logState{400, 400, 1}},
			},
			held: []bool{false, false, false, true},
		},
		{
			name:  "none of which holds the writer a frame below the bound",
			first: logState{390, 0, 1},
			passes: []scriptedPass{
				{390, 390, logState{395, 390, 1}},
				{395, 395, logState{398, 395, 1}},
				{398, 398, logState{399, 398, 1}},
				{399, 399, logState{399, 399, 1}},
			},
			held: []bool{false, false, false, false},
		},
		{
			name:  "none of which holds the writer for a backlog a reader left",
			first: logState{500, 0, 1},
			passes: []scriptedPass{
				{500, 500, logState{520, 500, 1}},
				{520, 520, logState{530, 520, 1}},
				{530, 525, logState{540, 525, 1}},
				{540, 540, logState{545, 540, 1}},
			},
			held: []bool{false, false, false, false},
		},
		{
			name:  "none of which holds the writer at the bound when an earlier one caught up",
			first: logState{500, 0, 1},
			passes: []scriptedPass{
				{500, 500, logState{520, 500, 1}},
				{520, 520, logState{520, 520, 1}},
			},
			held: []bool{false, false},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			d, _ := newFileStore(t)
			log := newScriptedLog(t, d, test.first, test.passes...)
			syncs := 0
			d.syncDatabase = func() error { syncs++; return nil }

			// Act
			_, runs := startCheckpoints(t, d, CheckpointPolicy{Pages: 100})
			for i := range test.passes {
				if run := <-runs; run.err != nil || run.result.Trigger != TriggerGrowth {
					t.Fatalf("run %d = %+v, want a growth checkpoint", i, run)
				}
			}
			log.settle()

			// Assert
			if !slices.Equal(log.held, test.held) {
				t.Fatalf("the writer was held during the passes %v, want %v", log.held, test.held)
			}
			want := 0
			if slices.Contains(test.held, true) {
				want = 1
			}
			if syncs != want {
				t.Fatalf("the database file was synced %d times, want %d: only before a copy that holds the writer", syncs, want)
			}
		})
	}
}

func TestAFailedShortCopyIsNotFollowedByAnother(t *testing.T) {
	// Arrange: the script ends after the growth checkpoint, so the short copy
	// that follows it fails.
	d, s := newFileStore(t)
	log := newScriptedLog(t, d, logState{100, 0, 1}, scriptedPass{100, 100, logState{120, 100, 1}})

	// Act
	idle, runs := startCheckpoints(t, d, CheckpointPolicy{Pages: 100})
	<-runs
	failed := <-runs
	idle.NextAsked() // at start
	idle.NextAsked() // for the failure, which the idle trigger retries
	log.settle()

	// Assert
	if failed.err == nil || len(log.held) != 2 {
		t.Fatalf("run = %+v after %d passes, want the second and last to fail", failed, len(log.held))
	}
	s.assertLogged(t, "error", "running the growth-triggered checkpoint")
}

func TestAnIdleCheckpointIsNotFollowedByAnother(t *testing.T) {
	// Arrange: a commit lands during the idle checkpoint.
	d, _ := newFileStore(t)
	log := newScriptedLog(t, d, logState{50, 0, 1}, scriptedPass{50, 50, logState{60, 50, 1}})
	idle, runs := startCheckpoints(t, d, CheckpointPolicy{Pages: 100})
	idle.NextAsked()

	// Act
	idle.EndNext()
	run := <-runs
	idle.NextAsked() // re-armed for the frames that arrived

	// Assert
	if run.err != nil || run.result.Trigger != TriggerIdle || len(log.held) != 1 {
		t.Fatalf("run = %+v after %d passes, want one idle checkpoint", run, len(log.held))
	}
}

func TestTheGrowthTriggerIsSixteenThousandFramesByDefault(t *testing.T) {
	for _, test := range []struct {
		name   string
		frames uint32
		want   CheckpointTrigger
	}{
		{"at the trigger", 16000, TriggerGrowth},
		{"a frame below it", 15999, TriggerIdle},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			d, _ := newFileStore(t)
			newScriptedLog(t, d, logState{test.frames, 0, 1}, scriptedPass{int64(test.frames), int64(test.frames), logState{test.frames, test.frames, 1}})

			// Act: below the trigger the job arms the idle timer instead.
			idle, runs := startCheckpoints(t, d, CheckpointPolicy{})
			idle.NextAsked()
			if test.want == TriggerIdle {
				idle.NextAsked() // re-armed by the wake of the frames
				idle.Advance(time.Minute)
			} else if awaitJob(d); len(runs) == 0 {
				t.Fatalf("the job ran no checkpoint at the trigger")
			}
			run := <-runs

			// Assert
			if run.err != nil || run.result.Trigger != test.want {
				t.Fatalf("run = %+v, want a checkpoint by %s", run, test.want)
			}
		})
	}
}

func TestTheIdleTriggerWaitsAMinuteByDefault(t *testing.T) {
	// Arrange
	d, _ := newFileStore(t)

	// Act
	idle, _ := startCheckpoints(t, d, CheckpointPolicy{})

	// Assert
	if after := idle.NextAsked(); after != time.Minute {
		t.Fatalf("idle timer armed for %v, want a minute", after)
	}
}

// TestGrowthIsCountedAfreshInALogThatRestarted: the new log has already grown
// past the frames the old one held at its checkpoint, so only the salt says
// that all of it is new.
func TestGrowthIsCountedAfreshInALogThatRestarted(t *testing.T) {
	// Arrange
	d, _ := newFileStore(t)
	log := newScriptedLog(t, d, logState{100, 0, 1},
		scriptedPass{100, 100, logState{100, 100, 1}},
		scriptedPass{110, 110, logState{110, 110, 2}})
	_, runs := startCheckpoints(t, d, CheckpointPolicy{Pages: 100})
	<-runs

	// Act
	if err := log.set(logState{110, 0, 2}); err != nil {
		t.Fatalf("restarting the log: %v", err)
	}
	d.observeWAL()

	// Assert
	if run := <-runs; run.err != nil || run.result.Trigger != TriggerGrowth || run.result.Copied != 110 {
		t.Fatalf("run = %+v, want a growth checkpoint of the new log", run)
	}
}

// arrivesDuringPass runs a real checkpoint that one commit lands during, and
// answers what the pass that began before that commit would: a read snapshot
// taken first keeps the pass from copying the commit.
func arrivesDuringPass(c context.Context, d *DB, id string) (busy int, frames, checkpointed int64, err error) {
	tx, release, err := d.beginRead(c)
	if err != nil {
		return 0, 0, 0, err
	}
	defer release()
	defer d.endTx(tx, logging.Fields{Operation: "store.db.test"})
	var n int
	if err := tx.QueryRowContext(c, `SELECT COUNT(*) FROM entry`).Scan(&n); err != nil {
		return 0, 0, 0, err
	}
	entry := pageEntry("w-"+id, "u-"+id, "agent-1", frameItem(activityFrame("agent-1", "act-"+id, prose())))
	if _, err := d.WriteBatch(c, "test-producer", WriteInteractive, batch(entry), nil); err != nil {
		return 0, 0, 0, err
	}
	busy, _, checkpointed, err = d.passiveCheckpoint(c)
	return busy, checkpointed, checkpointed, err
}

func TestTheLogRestartsUnderWritesThatNeverPause(t *testing.T) {
	// Arrange: commits land during the growth checkpoint and the first short
	// copy, and the second ends between two commits.
	d, _ := newFileStore(t)
	for i := range 10 {
		writeOne(t, d, fmt.Sprint("before-", i))
	}
	first := d.wal.last
	pass := 0
	d.runCheckpoint = func(c context.Context) (int, int64, int64, error) {
		pass++
		if pass <= 2 {
			return arrivesDuringPass(c, d, fmt.Sprint("during-", pass))
		}
		return d.passiveCheckpoint(c)
	}
	_, runs := startCheckpoints(t, d, CheckpointPolicy{Pages: int64(first.frames)})
	for i := range 3 {
		if run := <-runs; run.err != nil || run.result.Copied == 0 || run.result.restarted() {
			t.Fatalf("run %d = %+v, want a copy of the one log", i, run)
		}
	}

	// Act
	writeOne(t, d, "after")

	// Assert
	index, _, err := d.walReading()
	if err != nil || index.salt == first.salt || index.frames >= first.frames {
		t.Fatalf("the log after the next write = %+v err=%v, want it restarted from %+v", index, err, first)
	}
}

func TestAWriteWaitsForTheCopyAtTheBoundAndThenRestartsTheLog(t *testing.T) {
	// Arrange: the log is at its bound, commits land during every copy that
	// does not hold the writer and during the sync, and one queues during the
	// copy that does.
	d, s := newFileStore(t)
	for i := range 40 {
		writeOne(t, d, fmt.Sprint("before-", i))
	}
	first := d.wal.last
	queued := make(chan WriteClass, 8)
	d.queuedForWrite = func(class WriteClass) { queued <- class }
	wrote := make(chan error, 1)
	pass, wroteDuringHold := 0, false
	d.syncDatabase = func() error {
		entry := pageEntry("w-syncs", "u-syncs", "agent-1", frameItem(activityFrame("agent-1", "act-syncs", prose())))
		_, err := d.WriteBatch(ctx(), "test-producer", WriteInteractive, batch(entry), nil)
		return err
	}
	d.runCheckpoint = func(c context.Context) (int, int64, int64, error) {
		pass++
		if pass <= ShortCopies {
			return arrivesDuringPass(c, d, fmt.Sprint("during-", pass))
		}
		go func() {
			entry := pageEntry("w-waits", "u-waits", "agent-1", frameItem(activityFrame("agent-1", "act-waits", prose())))
			_, err := d.WriteBatch(c, "test-producer", WriteInteractive, batch(entry), nil)
			wrote <- err
		}()
		<-queued
		busy, frames, checkpointed, err := d.passiveCheckpoint(c)
		wroteDuringHold = len(wrote) > 0
		return busy, frames, checkpointed, err
	}

	// Act
	_, runs := startCheckpoints(t, d, CheckpointPolicy{Pages: int64(first.frames) / CheckpointBoundFactor})
	var last checkpointRun
	for range 1 + ShortCopies {
		last = <-runs
	}
	if err := <-wrote; err != nil {
		t.Fatalf("the write that waited: %v", err)
	}

	// Assert
	if last.err != nil || last.result.waiting() != 0 || wroteDuringHold {
		t.Fatalf("last run = %+v, a write landed during it = %v; want every frame copied and no write", last, wroteDuringHold)
	}
	if index, _, err := d.walReading(); err != nil || index.salt == first.salt {
		t.Fatalf("the log after the write that waited = %+v err=%v, want it restarted from %+v", index, err, first)
	}
	if records := writerHeldRecords(t, s); len(records) != 1 {
		t.Fatalf("got %d records of the writer being held, want one: %v", len(records), records)
	}
}

// logAtItsBound scripts a log of a growth trigger of 100 whose last short copy
// is due to hold the writer.
func logAtItsBound(t *testing.T, d *DB) *scriptedLog {
	t.Helper()
	return newScriptedLog(t, d, logState{390, 0, 1},
		scriptedPass{390, 390, logState{395, 390, 1}},
		scriptedPass{395, 395, logState{398, 395, 1}},
		scriptedPass{398, 398, logState{400, 398, 1}},
		scriptedPass{400, 400, logState{400, 400, 1}})
}

func TestTheDatabaseFileIsSyncedBesideTheWriterBeforeTheCopyAtTheBound(t *testing.T) {
	// Arrange
	d, s := newFileStore(t)
	log := logAtItsBound(t, d)
	passesBefore, heldDuringSync := -1, true
	d.syncDatabase = func() error {
		passesBefore = len(log.held)
		d.writes.mu.Lock()
		defer d.writes.mu.Unlock()
		heldDuringSync = d.writes.held
		return nil
	}

	// Act
	_, runs := startCheckpoints(t, d, CheckpointPolicy{Pages: 100})
	for range log.passes {
		<-runs
	}
	log.settle()

	// Assert
	if passesBefore != ShortCopies || heldDuringSync {
		t.Fatalf("the file was synced after %d passes with the writer held=%v, want after %d and not held", passesBefore, heldDuringSync, ShortCopies)
	}
	if !slices.Equal(log.held, []bool{false, false, false, true}) {
		t.Fatalf("the writer was held during the passes %v, want the last alone", log.held)
	}
	s.assertLogged(t, "info", "database file synced beside the writer before the checkpoint at the log's bound duration_ms=")
}

func TestTheWriterIsNotTakenWhenTheDatabaseFileCannotBeSynced(t *testing.T) {
	// Arrange
	d, s := newFileStore(t)
	log := logAtItsBound(t, d)
	d.syncDatabase = func() error { return errors.New("the disk refused") }
	idle, runs := startCheckpoints(t, d, CheckpointPolicy{Pages: 100})
	idle.NextAsked()

	// Act: the job tries again at the next trigger, which holds no writer.
	for range ShortCopies {
		<-runs
	}
	idle.EndNext()
	next := <-runs
	log.settle()

	// Assert
	if next.err != nil || next.result.Trigger != TriggerIdle {
		t.Fatalf("the run after the failed sync = %+v, want an idle checkpoint", next)
	}
	if !slices.Equal(log.held, []bool{false, false, false, false}) {
		t.Fatalf("the writer was held during the passes %v, want never", log.held)
	}
	var failures []string
	for _, record := range checkpointRecords(t, s) {
		if record["level"] == "error" {
			failures = append(failures, fmt.Sprint(record["message"]))
		}
	}
	if len(failures) != 1 || !strings.Contains(failures[0], "syncing the database file before the checkpoint at the log's bound") || !strings.Contains(failures[0], "the disk refused") {
		t.Fatalf("error records = %q, want one naming the sync and its cause", failures)
	}
	s.expectError("syncing the database file before the checkpoint at the log's bound")
}

func TestTheDatabaseFileIsSyncedThroughOneDescriptorThatCloseReleases(t *testing.T) {
	// Arrange
	_, log := newSink(t)
	d, err := OpenWithOptions(filepath.Join(t.TempDir(), "store.db"), log, Options{unsynced: true, Now: func() int64 { return testNow }})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}

	writeOne(t, d, "a")
	shm := d.wal.shm

	// Act
	first := d.syncDatabaseFile()
	opened := d.dbFile
	second := d.syncDatabaseFile()
	reused := d.dbFile == opened
	handles, closedEarly := 0, false
	d.closeHandle = func(pool *sql.DB) error {
		handles++
		for _, own := range []*os.File{opened, shm} {
			if _, err := own.Stat(); err != nil {
				closedEarly = true
			}
		}
		return pool.Close()
	}
	closed := d.Close()

	// Assert
	if handles != 3 || closedEarly {
		t.Fatalf("a descriptor closed before SQLite's %d handles had = %v, want 3 handles closed first", handles, closedEarly)
	}
	if first != nil || second != nil || closed != nil {
		t.Fatalf("syncs = %v, %v and Close = %v, want all to succeed", first, second, closed)
	}
	if opened == nil || !reused {
		t.Fatalf("the second sync used another descriptor, whose close would drop SQLite's locks")
	}
	if _, err := opened.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("the descriptor is still open after Close: %v", err)
	}
}

func TestASyncReportsADatabaseFileItCannotOpen(t *testing.T) {
	// Arrange
	d := &DB{path: filepath.Join(t.TempDir(), "missing.db")}

	// Act
	err := d.syncDatabaseFile()

	// Assert
	if !errors.Is(err, os.ErrNotExist) || d.dbFile != nil {
		t.Fatalf("syncDatabaseFile = %v with descriptor %v, want the open's failure and none kept", err, d.dbFile)
	}
}

// TestACommitBetweenTheReadingAndThePassDoesNotRestartTheLog pins what keeps
// SQLite's WAL-reset bug out once a reading has found frames waiting: a commit in
// the gap where the bug needs a restart is added to the same log, and the pass
// copies it with the rest.
func TestACommitBetweenTheReadingAndThePassDoesNotRestartTheLog(t *testing.T) {
	// Arrange
	d, _ := newFileStore(t)
	writeOne(t, d, "waiting")
	d.runCheckpoint = func(c context.Context) (int, int64, int64, error) {
		writeOne(t, d, "in-the-gap")
		return d.passiveCheckpoint(c)
	}

	// Act
	result, err := d.Checkpoint(ctx(), TriggerGrowth)

	// Assert
	if err != nil || result.restarted() || result.after.frames <= result.before.frames {
		t.Fatalf("Checkpoint = %+v err=%v, want the commit added to the log the reading found", result, err)
	}
	if result.after.pending() != 0 || result.Checkpointed != int64(result.after.frames) {
		t.Fatalf("the pass copied %d of %d frames, want every one", result.Checkpointed, result.after.frames)
	}
	var verdict string
	if err := d.read.queryRow(ctx(), []any{&verdict}, `PRAGMA integrity_check`); err != nil || verdict != "ok" {
		t.Fatalf("integrity_check = %q err=%v, want ok", verdict, err)
	}
}

// A second path that checkpoints would let the log restart under a pass, which
// is SQLite's WAL-reset bug (see the top of checkpoint.go).
func TestOnlyTheCheckpointJobsStatementCheckpoints(t *testing.T) {
	// Arrange
	want := map[string]int{"internal/db/checkpoint.go": 1}

	// Act
	got := map[string]int{}
	eachProductionFile(t, func(rel string, file *ast.File) {
		ast.Inspect(file, func(node ast.Node) bool {
			if text, ok := node.(*ast.BasicLit); ok && text.Kind == token.STRING {
				if statement := strings.ToLower(text.Value); strings.Contains(statement, "pragma") && strings.Contains(statement, "wal_checkpoint") {
					got[rel]++
				}
			}
			return true
		})
	})

	// Assert
	if !maps.Equal(got, want) {
		t.Fatalf("the checkpoint statement is written in %v, want %v", got, want)
	}
}

// Each caller holds the checkpoints' lock or is called with it held (copyWAL,
// copyWaiting), and either found frames waiting under the writer (copyWAL) or holds
// the writer (beginPart). Another one has to as well.
func TestOnlyTheTwoSafePathsRunTheCheckpointStatement(t *testing.T) {
	// Arrange
	want := map[string]int{
		"checkpoint: copyWAL": 1, "copyWaiting: copyWAL": 1, "copyWAL: runPass": 1,
		"beginPart: copyWaiting": 1, "beginPart: runPass": 1, "swap: copyWaiting": 1,
		"runPass: passiveCheckpoint": 1,
	}
	reaches := []string{"copyWAL", "copyWaiting", "runPass", "passiveCheckpoint"}

	// Act
	got := map[string]int{}
	eachProductionFile(t, func(_ string, file *ast.File) {
		for _, declaration := range file.Decls {
			name := "a package-level declaration"
			if fn, ok := declaration.(*ast.FuncDecl); ok {
				name = fn.Name.Name
			}
			ast.Inspect(declaration, func(node ast.Node) bool {
				if used, ok := node.(*ast.SelectorExpr); ok && slices.Contains(reaches, used.Sel.Name) {
					got[name+": "+used.Sel.Name]++
				}
				return true
			})
		}
	})

	// Assert
	if !maps.Equal(got, want) {
		t.Fatalf("the checkpoint statement is reached by %v, want %v", got, want)
	}
}

func TestAPinnedLogPastItsBoundIsReportedAndNeverHoldsTheWriter(t *testing.T) {
	// Arrange: a reader's snapshot pins a log already past its bound.
	clock := clocktest.NewFake(t, time.Time{})
	d, s, _ := pinnedStore(t, clock)
	idle, runs := startCheckpoints(t, d, CheckpointPolicy{Pages: 1, PinWarnAfter: time.Minute})
	first := <-runs
	idle.NextAsked() // at start
	idle.NextAsked() // for the frames the reader pins
	clock.Advance(time.Minute)

	// Act
	writeOne(t, d, "c")
	second := <-runs
	idle.NextAsked()

	// Assert
	for _, run := range []checkpointRun{first, second} {
		if run.err != nil || run.result.Copied != 0 || run.result.Trigger != TriggerGrowth {
			t.Fatalf("run = %+v, want a growth checkpoint that copied nothing", run)
		}
	}
	if len(runs) != 0 {
		t.Fatalf("%d more checkpoints ran against the same reader", len(runs))
	}
	if records := writerHeldRecords(t, s); len(records) != 0 {
		t.Fatalf("the writer was held for a pinned log: %v", records)
	}
	s.assertLogged(t, "warn", "a reader has pinned the WAL for at least 1m0s")
}

// TestAPinIsReportedThoughWritesKeepComing: the store is written to more often
// than the idle interval and far below the growth trigger, so only the pin's own
// check can report it.
func TestAPinIsReportedThoughWritesKeepComing(t *testing.T) {
	// Arrange
	clock := clocktest.NewFake(t, time.Time{})
	d, s, _, idle, runs := runPinnedJob(t, clock)
	check := idle.NextAsked()
	writeOne(t, d, "c")
	awaitJob(d)
	clock.Advance(time.Minute)

	// Act
	if len(idle.Asked()) != 3 {
		t.Fatal("a write put the pin's check off")
	}
	idle.Advance(check)
	<-runs

	// Assert
	s.assertLogged(t, "warn", "a reader has pinned the WAL for at least 1m0s")
}

func TestAReaderThatCutACopyShortIsCheckedAgainThoughWritesKeepComing(t *testing.T) {
	// Arrange: an idle checkpoint copies up to a reader's snapshot.
	clock := clocktest.NewFake(t, time.Time{})
	d, s := newClockedFileStore(t, clock)
	writeOne(t, d, "a")
	holdReadSnapshot(t, d)
	writeOne(t, d, "b")
	idle, runs := startCheckpoints(t, d, CheckpointPolicy{})
	idle.NextAsked()
	idle.EndNext() // armed for the writes before the job began
	cut := <-runs
	check := idle.NextAsked()

	// Act: a write lands before the check is due, and before the one after it.
	writeOne(t, d, "c")
	awaitJob(d)
	if len(idle.Asked()) != 3 {
		t.Fatal("a write put the check of the reader off")
	}
	idle.Advance(check)
	pinned := <-runs
	again := idle.NextAsked()
	clock.Advance(time.Minute)
	idle.Advance(again)
	<-runs

	// Assert
	if cut.result.Copied == 0 || cut.result.Checkpointed >= cut.result.WALFrames {
		t.Fatalf("first run = %+v, want a copy a reader cut short", cut)
	}
	if pinned.result.Copied != 0 || pinned.result.Checkpointed >= pinned.result.WALFrames {
		t.Fatalf("second run = %+v, want one that found nothing it could copy", pinned)
	}
	s.assertLogged(t, "warn", "a reader has pinned the WAL for at least 1m0s")
}

// ---- a pass SQLite could not make ----

func TestACheckpointThatMeetsACommitWritingTheHeaderDidNotRun(t *testing.T) {
	for _, holdWriter := range []bool{false, true} {
		t.Run(fmt.Sprint("holding the writer: ", holdWriter), func(t *testing.T) {
			// Arrange: what SQLite answers when it cannot read the header.
			d, s := newFileStore(t)
			writeOne(t, d, "a")
			d.runCheckpoint = func(context.Context) (int, int64, int64, error) { return 1, -1, -1, nil }

			// Act
			result, err := d.checkpoint(ctx(), TriggerGrowth, holdWriter)

			// Assert
			if err != nil || !result.Collided || result.Copied != 0 || result.WALFrames != int64(d.wal.last.frames) {
				t.Fatalf("checkpoint = %+v err=%v, want a run that did not happen over %d frames", result, err, d.wal.last.frames)
			}
			if records := checkpointRecords(t, s); len(records) != 1 {
				t.Fatalf("records = %v, want one", records)
			}
			s.assertLogged(t, "info", "SQLite could not start the checkpoint")
			assertWriterFree(t, d)
		})
	}
}

func TestTheJobTriesACollidedCheckpointAgainAndLeavesTheReportedPinOpen(t *testing.T) {
	// Arrange: a reported pin.
	clock := clocktest.NewFake(t, time.Time{})
	d, s, _, idle, runs := runPinnedJob(t, clock)
	clock.Advance(time.Minute)
	idle.EndNext()
	<-runs
	s.assertLogged(t, "warn", "a reader has pinned the WAL for at least 1m0s")
	next := idle.NextAsked()
	d.runCheckpoint = func(context.Context) (int, int64, int64, error) { return 1, -1, -1, nil }

	// Act
	idle.Advance(next)
	collided := <-runs
	idle.NextAsked() // re-armed, so the next trigger tries again

	// Assert
	if collided.err != nil || !collided.result.Collided {
		t.Fatalf("run = %+v, want one that did not happen", collided)
	}
	for _, record := range walPinRecords(t, s) {
		if strings.Contains(fmt.Sprint(record["message"]), "pin ended") {
			t.Fatalf("a run that did not happen ended the pin: %v", record)
		}
	}
}

func TestACollidedGrowthCheckpointRunsAgainAtTheNextWrite(t *testing.T) {
	// Arrange: one frame more is growth only while the mark has not moved.
	d, _ := newFileStore(t)
	log := newScriptedLog(t, d, logState{100, 0, 1},
		scriptedPass{-1, -1, logState{101, 0, 1}},
		scriptedPass{101, 101, logState{101, 101, 1}})
	// How many waits the job had asked for as it made its second pass.
	var idle *clocktest.Fake
	asked := 0
	log.during = func(pass int) {
		if pass == 1 {
			asked = len(idle.Asked())
		}
	}
	var runs <-chan checkpointRun
	idle, runs = startCheckpoints(t, d, CheckpointPolicy{Pages: 100})
	idle.NextAsked()
	collided := <-runs
	idle.NextAsked() // armed by the collision

	// Act
	d.observeWAL()

	// Assert: the write's wake ran the checkpoint, with only the start's
	// arming and the collision's asked for before it.
	awaitJob(d)
	if len(runs) == 0 {
		t.Fatal("the next write armed the idle trigger, so the collision moved the mark")
	}
	again := <-runs
	if asked != 2 {
		t.Fatalf("%d waits were asked for before the next write's pass, want the start's and the collision's", asked)
	}
	if !collided.result.Collided || again.err != nil || again.result.Trigger != TriggerGrowth || again.result.Copied != 101 {
		t.Fatalf("runs = %+v then %+v, want one that did not happen and then a growth checkpoint", collided, again)
	}
}

func TestACollisionOpensNoPin(t *testing.T) {
	// Arrange: no reader, and a checkpoint that could not start.
	clock := clocktest.NewFake(t, time.Time{})
	d, s := newClockedFileStore(t, clock)
	writeOne(t, d, "a")
	d.runCheckpoint = func(context.Context) (int, int64, int64, error) { return 1, -1, -1, nil }
	idle, runs := startCheckpoints(t, d, CheckpointPolicy{PinWarnAfter: time.Minute})
	idle.NextAsked()
	idle.EndNext()
	first := <-runs
	next := idle.NextAsked()

	// Act: a minute on, it still cannot start.
	clock.Advance(time.Minute)
	idle.Advance(next)
	second := <-runs
	idle.NextAsked()

	// Assert
	if !first.result.Collided || !second.result.Collided {
		t.Fatalf("runs = %+v then %+v, want two that did not happen", first, second)
	}
	if records := walPinRecords(t, s); len(records) != 0 {
		t.Fatalf("a collision was reported as a reader's pin: %v", records)
	}
}

// writerHeldRecords is every record of a checkpoint that held the writer.
func writerHeldRecords(t *testing.T, s *sink) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, record := range checkpointRecords(t, s) {
		if message, _ := record["message"].(string); strings.Contains(message, "holding the writer") {
			out = append(out, record)
		}
	}
	return out
}

func TestACopyThatHoldsTheWriterIsRecordedWithItsFramesAndItsHold(t *testing.T) {
	tests := []struct {
		name   string
		pass   scriptedPass
		copied int64
	}{
		{"a copy of every frame", scriptedPass{500, 500, logState{500, 500, 1}}, 20},
		{"a copy a reader kept from copying anything", scriptedPass{500, 480, logState{500, 480, 1}}, 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			clock := clocktest.NewFake(t, time.Time{})
			d, s := newClockedFileStore(t, clock)
			log := newScriptedLog(t, d, logState{500, 480, 1}, test.pass)
			log.during = func(int) { clock.Advance(40 * time.Millisecond) }

			// Act
			_, err := d.checkpoint(ctx(), TriggerGrowth, true)

			// Assert
			if err != nil {
				t.Fatalf("checkpoint: %v", err)
			}
			records := checkpointRecords(t, s)
			if len(records) != 1 || records[0]["level"] != "info" {
				t.Fatalf("records = %v, want one at info", records)
			}
			message, _ := records[0]["message"].(string)
			if !strings.Contains(message, "holding the writer for 40ms") || !strings.Contains(message, fmt.Sprintf("copied=%d ", test.copied)) {
				t.Fatalf("message = %q, want a 40ms hold that copied %d frames", message, test.copied)
			}
			assertWriterFree(t, d)
		})
	}
}

func TestACopyThatHoldsTheWriterReportsItsWaitApartFromItsHold(t *testing.T) {
	// Arrange: an interactive writer holds the writer.
	clock := clocktest.NewFake(t, time.Time{})
	d, s := newClockedFileStore(t, clock)
	log := newScriptedLog(t, d, logState{500, 480, 1}, scriptedPass{500, 500, logState{500, 500, 1}})
	log.during = func(int) { clock.Advance(40 * time.Millisecond) }
	queued := make(chan WriteClass, 1)
	d.queuedForWrite = func(class WriteClass) { queued <- class }
	release, err := d.acquireWrite(ctx(), WriteInteractive)
	if err != nil {
		t.Fatalf("acquireWrite: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := d.checkpoint(ctx(), TriggerGrowth, true)
		done <- err
	}()
	<-queued

	// Act
	clock.Advance(30 * time.Millisecond)
	release()
	err = <-done

	// Assert
	if err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	s.assertLogged(t, "info", "holding the writer for 40ms")
	s.assertLogged(t, "info", "duration_ms=70 lock_wait_ms=30")
}

func assertWriterFree(t *testing.T, d *DB) {
	t.Helper()
	d.writes.mu.Lock()
	defer d.writes.mu.Unlock()
	if d.writes.held {
		t.Fatal("the writer is still held after the checkpoint returned")
	}
}

func TestACopyThatHoldsTheWriterReleasesItWhenItFails(t *testing.T) {
	tests := []struct {
		name     string
		sabotage func(t *testing.T, d *DB)
		want     string
	}{
		{"the first reading fails", func(t *testing.T, d *DB) { breakWAL(t, d) }, "reading the WAL-index for the growth-triggered checkpoint"},
		{"the copy fails", func(_ *testing.T, d *DB) { failOnce(d) }, "running the growth-triggered checkpoint"},
		{"the second reading fails", func(t *testing.T, d *DB) {
			d.runCheckpoint = func(c context.Context) (int, int64, int64, error) {
				breakWAL(t, d)
				return 0, 1, 1, nil
			}
		}, "reading the WAL-index after the growth-triggered checkpoint"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			d, s := newFileStore(t)
			writeOne(t, d, "a")
			test.sabotage(t, d)

			// Act
			_, err := d.checkpoint(ctx(), TriggerGrowth, true)

			// Assert
			if !errors.Is(err, ErrStorage) {
				t.Fatalf("checkpoint = %v, want a storage failure", err)
			}
			if records := checkpointRecords(t, s); len(records) != 1 || records[0]["level"] != "error" {
				t.Fatalf("records = %v, want exactly one error", records)
			}
			s.assertLogged(t, "error", test.want)
			s.assertLogged(t, "error", "; the writer was held for ")
			assertWriterFree(t, d)
		})
	}
}

func TestACopyThatWouldHoldTheWriterSkipsWhenNothingWaits(t *testing.T) {
	// Arrange
	d, s := newFileStore(t)
	log := newScriptedLog(t, d, logState{500, 500, 1})

	// Act
	result, err := d.checkpoint(ctx(), TriggerGrowth, true)

	// Assert
	if err != nil || !result.Skipped || len(log.held) != 0 {
		t.Fatalf("checkpoint = %+v err=%v after %d passes, want a skip", result, err, len(log.held))
	}
	if records := checkpointRecords(t, s); len(records) != 0 {
		t.Fatalf("a skip wrote normal records: %v", records)
	}
	assertWriterFree(t, d)
}

func TestACopyCanceledWhileItQueuesForTheWriterIsRecordedAsAbandoned(t *testing.T) {
	// Arrange: an interactive writer holds the writer.
	d, s := newFileStore(t)
	writeOne(t, d, "a")
	queued := make(chan WriteClass, 1)
	d.queuedForWrite = func(class WriteClass) { queued <- class }
	release, err := d.acquireWrite(ctx(), WriteInteractive)
	if err != nil {
		t.Fatalf("acquireWrite: %v", err)
	}
	stopping, cancel := context.WithCancel(ctx())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := d.checkpoint(stopping, TriggerGrowth, true)
		done <- err
	}()
	class := <-queued

	// Act
	cancel()
	err = <-done
	release()

	// Assert
	if class != WriteBulk || !errors.Is(err, context.Canceled) {
		t.Fatalf("checkpoint queued as %v and answered %v, want bulk and its cancellation", class, err)
	}
	s.assertLogged(t, "info", "abandoned")
	assertWriterFree(t, d)
}

// ---- a pass is judged by its size, and by the writer's wait ----

// slowPassRecords is every slow-query record of a checkpoint family.
func slowPassRecords(t *testing.T, s *sink) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, record := range s.records(t) {
		context, _ := record["context"].(map[string]any)
		statement, _ := context["statement"].(string)
		if record["operation"] == SlowQueryOperation && strings.HasPrefix(statement, StatementWALCheckpoint) {
			out = append(out, record)
		}
	}
	return out
}

// newTimedLog is a scripted log whose passes each take the time TOOK gives, on a
// store that reports statements past 250ms.
func newTimedLog(t *testing.T, first logState, took []time.Duration, passes ...scriptedPass) (*DB, *sink) {
	t.Helper()
	clock := clocktest.NewFake(t, time.Time{})
	d, s := newClockedFileStore(t, clock)
	d.slowQuery = DefaultSlowQuery
	log := newScriptedLog(t, d, first, passes...)
	log.during = func(pass int) { clock.Advance(took[pass]) }
	return d, s
}

func TestAPassIsBudgetedByThePagesItCopiesAndSyncs(t *testing.T) {
	// growthUnsynced is a growth pass during which a commit landed, so its pages
	// are left for the next pass to sync.
	growthUnsynced := scriptedPass{16000, 16000, logState{16085, 16000, 1}}
	const quick = 100 * time.Millisecond
	tests := []struct {
		name   string
		first  logState
		took   []time.Duration
		passes []scriptedPass
		// want is the threshold of the one record expected, zero for none, and
		// unsynced the pages it says were waiting to be synced.
		want, unsynced float64
	}{
		{
			name: "a growth pass inside its budget", first: logState{16000, 0, 1},
			took:   []time.Duration{1849 * time.Millisecond},
			passes: []scriptedPass{{16000, 16000, logState{16000, 16000, 1}}},
		},
		{
			name: "a growth pass slow for its size", first: logState{16000, 0, 1},
			took:   []time.Duration{1850 * time.Millisecond},
			passes: []scriptedPass{{16000, 16000, logState{16000, 16000, 1}}},
			want:   1850,
		},
		{
			name: "a short pass slow with nothing left to sync", first: logState{20, 0, 1},
			took:   []time.Duration{400 * time.Millisecond},
			passes: []scriptedPass{{20, 20, logState{20, 20, 1}}},
			want:   252,
		},
		{
			name: "a short pass that syncs the growth pass before it", first: logState{16000, 0, 1},
			took:   []time.Duration{quick, 1389 * time.Millisecond},
			passes: []scriptedPass{growthUnsynced, {16085, 16085, logState{16085, 16085, 1}}},
		},
		{
			name: "a short pass slow for all it syncs", first: logState{16000, 0, 1},
			took:   []time.Duration{quick, 2 * time.Second},
			passes: []scriptedPass{growthUnsynced, {16085, 16085, logState{16085, 16085, 1}}},
			want:   1858, unsynced: 16000,
		},
		{
			name: "pages stay to be synced through a pass that did not sync them", first: logState{16000, 0, 1},
			took: []time.Duration{quick, quick, 2 * time.Second},
			passes: []scriptedPass{growthUnsynced,
				{16085, 16085, logState{16100, 16085, 1}},
				{16100, 16100, logState{16100, 16100, 1}}},
			want: 1860, unsynced: 16085,
		},
		{
			name: "pages stay to be synced through a pass a reader pinned", first: logState{16000, 0, 1},
			took: []time.Duration{quick, quick, 2 * time.Second},
			passes: []scriptedPass{growthUnsynced,
				{16085, 16000, logState{16085, 16000, 1}},
				{16085, 16085, logState{16085, 16085, 1}}},
			want: 1858, unsynced: 16000,
		},
		{
			name: "pages a pass synced are not counted again", first: logState{16000, 0, 1},
			took: []time.Duration{quick, quick, 400 * time.Millisecond},
			passes: []scriptedPass{growthUnsynced,
				// A commit restarted the log, which it can do only once the pass has
				// ended at the log's end, and so has synced.
				{16085, 16085, logState{20, 0, 2}},
				{20, 20, logState{20, 20, 2}}},
			want: 252,
		},
		{
			name: "a pass that collided leaves the pages to be synced", first: logState{16000, 0, 1},
			took: []time.Duration{quick, quick, 2 * time.Second},
			passes: []scriptedPass{growthUnsynced,
				{-1, -1, logState{16085, 16000, 1}},
				{16085, 16085, logState{16085, 16085, 1}}},
			want: 1858, unsynced: 16000,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			d, s := newTimedLog(t, test.first, test.took, test.passes...)

			// Act
			for range test.passes {
				if _, err := d.Checkpoint(ctx(), TriggerGrowth); err != nil {
					t.Fatalf("Checkpoint: %v", err)
				}
			}

			// Assert
			records := slowPassRecords(t, s)
			if test.want == 0 {
				if len(records) != 0 {
					t.Fatalf("records = %v, want none", records)
				}
				return
			}
			if len(records) != 1 {
				t.Fatalf("records = %v, want one", records)
			}
			context, _ := records[0]["context"].(map[string]any)
			unsynced, _ := context["unsynced_pages"].(float64)
			if context["statement"] != StatementWALCheckpoint || context["threshold_ms"] != test.want || unsynced != test.unsynced {
				t.Fatalf("context = %v, want threshold_ms=%v and unsynced_pages=%v", context, test.want, test.unsynced)
			}
		})
	}
}

func TestPassesPersistentlySlowForTheirSizeAreWarnedAbout(t *testing.T) {
	// Arrange
	d, s := newTimedLog(t, logState{16000, 0, 1}, []time.Duration{3 * time.Second}, scriptedPass{16000, 16000, logState{16000, 16000, 1}})
	sustainOverBudget(d, StatementWALCheckpoint+"/"+WriteBulk.String())

	// Act
	_, err := d.Checkpoint(ctx(), TriggerGrowth)

	// Assert
	if err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	s.assertLogged(t, "warn", "persistently over its budget statement=wal_checkpoint duration_ms=3000")
}

func TestNoPassIsReportedWhenReportingIsDisabled(t *testing.T) {
	// Arrange
	d, s := newTimedLog(t, logState{20, 0, 1}, []time.Duration{time.Hour}, scriptedPass{20, 20, logState{20, 20, 1}})
	d.slowQuery = 0

	// Act
	_, err := d.Checkpoint(ctx(), TriggerGrowth)

	// Assert
	if records := slowPassRecords(t, s); err != nil || len(records) != 0 {
		t.Fatalf("Checkpoint = %v with the records %v, want none", err, records)
	}
}

func TestACopyThatHoldsTheWriterIsJudgedByItsHold(t *testing.T) {
	tests := []struct {
		name string
		held time.Duration
		slow bool
	}{
		{"a short hold", 249 * time.Millisecond, false},
		{"a hold its size would excuse beside the writer", 400 * time.Millisecond, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			d, s := newTimedLog(t, logState{16000, 0, 1}, []time.Duration{test.held}, scriptedPass{16000, 16000, logState{16000, 16000, 1}})

			// Act
			_, err := d.checkpoint(ctx(), TriggerGrowth, true)

			// Assert
			records := slowPassRecords(t, s)
			if err != nil || (len(records) == 1) != test.slow {
				t.Fatalf("checkpoint = %v with the records %v, want one: %v", err, records, test.slow)
			}
			if !test.slow {
				return
			}
			context, _ := records[0]["context"].(map[string]any)
			if context["statement"] != StatementWALCheckpointHeld || context["threshold_ms"] != float64(250) || context["duration_ms"] != float64(400) {
				t.Fatalf("context = %v, want a 400ms hold against 250ms", context)
			}
		})
	}
}

func TestTheQueueForTheWriterIsNoPartOfAHold(t *testing.T) {
	// Arrange: a pass that queued for a second and then held the writer for 40ms.
	clock := clocktest.NewFake(t, time.Time{})
	d, s := newClockedFileStore(t, clock)
	d.slowQuery = DefaultSlowQuery
	queued := clock.Now()
	clock.Advance(time.Second)
	pass := walPass{holding: true, taken: clock.Now(), lockWait: time.Second}
	clock.Advance(40 * time.Millisecond)

	// Act
	d.observePass(logging.Fields{LockWait: pass.lockWait, Rows: 20}, queued, pass)

	// Assert
	if records := slowPassRecords(t, s); len(records) != 0 {
		t.Fatalf("records = %v, want none for a 40ms hold", records)
	}
}

func TestASyncOfTheFileLeavesNoPagesToSync(t *testing.T) {
	tests := []struct {
		name string
		sync func(d *DB) error
		want int64
	}{
		{"the sync before the copy at the bound", func(d *DB) error {
			d.syncDatabase = func() error { return nil }
			return d.syncBeforeHold()
		}, 0},
		{"a rewrite's", func(d *DB) error { return d.copyWaiting(ctx()) }, 0},
		{"one that failed leaves them", func(d *DB) error {
			d.syncDatabase = func() error { return errors.New("the disk refused") }
			if err := d.syncBeforeHold(); err == nil {
				return errors.New("syncBeforeHold succeeded, want its failure")
			}
			return nil
		}, 16000},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			d, s := newFileStore(t)
			d.unsyncedPages = 16000

			// Act
			err := test.sync(d)

			// Assert
			if err != nil || d.unsyncedPages != test.want {
				t.Fatalf("sync = %v and left %d pages to sync, want %d", err, d.unsyncedPages, test.want)
			}
			if test.want != 0 {
				s.assertLogged(t, "error", "syncing the database file before the checkpoint at the log's bound")
			}
		})
	}
}
