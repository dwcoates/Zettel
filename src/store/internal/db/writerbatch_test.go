package db

import (
	"errors"
	"path/filepath"
	"testing"

	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
)

// writerNamed is batch NUMBER of WRITER.
func writerNamed(writer string, number uint64) *storev1.WriterBatch {
	return &storev1.WriterBatch{WriterId: writer, Number: number}
}

// writeNumbered writes batch NUMBER of WRITER, which must succeed.
func writeNumbered(t *testing.T, d *DB, writer string, number uint64, entries ...*storev1.StoreEntry) WriteResult {
	t.Helper()
	result, err := d.WriteNumberedBatch(ctx(), "test-producer", writerNamed(writer, number), batch(entries...), nil)
	if err != nil {
		t.Fatalf("WriteNumberedBatch %d of %s: %v", number, writer, err)
	}
	return result
}

// highestBatch is WRITER's stored number, 0 when it has no row.
func highestBatch(t *testing.T, d *DB, writer string) uint64 {
	t.Helper()
	return scalar[uint64](t, d, `SELECT COALESCE(MAX(number), 0) FROM batch_writer WHERE writer_id = ?`, writer)
}

// highestWriteSeq moves whenever any row is written, so an unmoved one says a
// batch applied nothing.
func highestWriteSeq(t *testing.T, d *DB) int64 {
	t.Helper()
	return scalar[int64](t, d, `SELECT COALESCE(MAX(write_seq), 0) FROM entry`)
}

// ---- a resend ----

// TestAResentNumberedBatchAppliesNothing is the lost reply: the store committed
// the batch and its writer never heard, so it sends the same number again.
func TestAResentNumberedBatchAppliesNothing(t *testing.T) {
	tests := []struct {
		name    string
		entries []*storev1.StoreEntry
	}{
		{"one row", []*storev1.StoreEntry{unitWrite("s-1", "said")}},
		{"two writes of the same row", []*storev1.StoreEntry{unitWrite("s-1", ""), unitWrite("s-2", "said")}},
		{"two writes of the same row, both progress", []*storev1.StoreEntry{progressWrite("s-1", "a"), progressWrite("s-2", "b")}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			d, s := newStore(t)
			writeNumbered(t, d, "writer-1", 1, tc.entries...)
			named := scalar[string](t, d, `SELECT write_id FROM entry WHERE upsert_key = ?`, settledKey)
			seq := highestWriteSeq(t, d)

			// Act
			again := writeNumbered(t, d, "writer-1", 1, tc.entries...)

			// Assert
			if !again.Resent || again.Written != 0 || len(again.Lines) != 0 || len(again.BashRows) != 0 {
				t.Fatalf("resend = %+v, want it answered with nothing written and nothing to publish", again)
			}
			if got := scalar[string](t, d, `SELECT write_id FROM entry WHERE upsert_key = ?`, settledKey); got != named || highestWriteSeq(t, d) != seq {
				t.Fatalf("the row names %q at write_seq %d, want %q at %d untouched", got, highestWriteSeq(t, d), named, seq)
			}
			s.assertLogged(t, "info", "batch 1 of writer writer-1 is not above its highest committed batch 1")
		})
	}
}

// TestAResentNumberedBatchIsJudgedByItsNumberAlone: the resend carries a row the
// first send did not, which no write id could absorb, so only the number keeps
// it out. The page read after the resend holds the batch's own row once.
func TestAResentNumberedBatchIsJudgedByItsNumberAlone(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	mark := seedBook(t, d, "agent-1", 1)[0]
	row := pageEntry("w-new", "u-new", "agent-1", frameItem(activityFrame("agent-1", "act-new", prose())))
	extra := pageEntry("w-extra", "u-extra", "agent-1", frameItem(activityFrame("agent-1", "act-extra", prose())))
	writeNumbered(t, d, "writer-1", 1, row)

	// Act
	again := writeNumbered(t, d, "writer-1", 1, row, extra)

	// Assert
	if !again.Resent || again.Written != 0 || len(again.Lines) != 0 {
		t.Fatalf("resend = %+v, want it answered with nothing written and nothing to publish", again)
	}
	opened, err := d.OpenPage(ctx(), "agent-1", CatchUp(mark))
	if err != nil {
		t.Fatalf("OpenPage: %v", err)
	}
	if got := len(opened.Page.GetLines()); got != 1 {
		t.Fatalf("the page after the resend holds %d lines, want the batch's one row", got)
	}
	if got := scalar[int](t, d, `SELECT COUNT(*) FROM entry WHERE write_id = 'w-extra'`); got != 0 {
		t.Fatal("the row the resend added landed, want the number to keep it out")
	}
}

func TestAResentNumberedBatchIsGivenTheAnswerItWasGiven(t *testing.T) {
	// Arrange: one entry would move a stored row to another book, and one names
	// no book the store can find.
	d, s := newStore(t)
	writeOK(t, d, pageEntry("w-1", "u-1", "agent-1", frameItem(activityFrame("agent-1", "act-1", prose()))))
	moved := pageEntry("w-2", "u-1", "agent-2", frameItem(activityFrame("agent-2", "act-1", prose())))
	unowned := unownedEntry("w-3", "activity:act-nowhere", beat("act-nowhere", 5))
	first := writeNumbered(t, d, "writer-1", 1, moved, unowned)

	// Act
	again := writeNumbered(t, d, "writer-1", 1, moved, unowned)

	// Assert
	if len(first.Skipped) != 1 || len(first.Unplaced) != 1 {
		t.Fatalf("first answer = %+v, want one skip and one unplaced entry", first)
	}
	if len(again.Skipped) != 1 || again.Skipped[0] != first.Skipped[0] || len(again.Unplaced) != 1 || again.Unplaced[0] != first.Unplaced[0] {
		t.Fatalf("resend = %+v / %+v, want %+v / %+v", again.Skipped, again.Unplaced, first.Skipped, first.Unplaced)
	}
	s.assertLogged(t, "error", "entry not stored: it is owner_unknown")
}

func TestALowerNumberArrivingLateAppliesNothing(t *testing.T) {
	// Arrange: batch 2 replaced batch 1's progress, whose id is in no ledger.
	d, _ := newStore(t)
	writeNumbered(t, d, "writer-1", 1, progressWrite("s-1", "a"))
	writeNumbered(t, d, "writer-1", 2, progressWrite("s-2", "b"))
	seq := highestWriteSeq(t, d)

	// Act
	late := writeNumbered(t, d, "writer-1", 1, progressWrite("s-1", "a"))

	// Assert
	if !late.Resent || highestWriteSeq(t, d) != seq || highestBatch(t, d, "writer-1") != 2 {
		t.Fatalf("late batch = %+v, write_seq %d, highest %d; want nothing applied and the writer still at 2", late, highestWriteSeq(t, d), highestBatch(t, d, "writer-1"))
	}
}

// TestALowerNumberThatNeverCommittedAppliesNothing: batch 1 was refused, so its
// writer went on. An attempt of it arriving after batch 2 is finished with too.
func TestALowerNumberThatNeverCommittedAppliesNothing(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	writeNumbered(t, d, "writer-1", 2, unitWrite("s-2", "said"))
	seq := highestWriteSeq(t, d)

	// Act
	late := writeNumbered(t, d, "writer-1", 1, unitWrite("s-1", "older"))

	// Assert
	if !late.Resent || highestWriteSeq(t, d) != seq || highestBatch(t, d, "writer-1") != 2 {
		t.Fatalf("late batch = %+v, write_seq %d, highest %d; want nothing applied and the writer still at 2", late, highestWriteSeq(t, d), highestBatch(t, d, "writer-1"))
	}
}

// TestTwoAttemptsOfOneBatchWaitingTogetherApplyItOnce: both attempts are queued
// for the write slot before either has read the writer's number, so a number
// read before the slot is held would call the batch new twice.
func TestTwoAttemptsOfOneBatchWaitingTogetherApplyItOnce(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	queued := make(chan struct{})
	d.queuedForWrite = func(WriteClass) { queued <- struct{}{} }
	release, err := d.acquireWrite(ctx(), WriteInteractive)
	if err != nil {
		t.Fatalf("acquireWrite: %v", err)
	}
	type outcome struct {
		result WriteResult
		err    error
	}
	outcomes := make(chan outcome, 2)
	for range 2 {
		go func() {
			result, err := d.WriteNumberedBatch(ctx(), "test-producer", writerNamed("writer-1", 1), batch(progressWrite("s-1", "a"), progressWrite("s-2", "b")), nil)
			outcomes <- outcome{result, err}
		}()
		<-queued
	}

	// Act
	release()

	// Assert
	applied, resent := 0, 0
	for range 2 {
		got := <-outcomes
		if got.err != nil {
			t.Fatalf("WriteNumberedBatch: %v", got.err)
		}
		applied += got.result.Written
		if got.result.Resent {
			resent++
		}
	}
	if applied != 2 || resent != 1 {
		t.Fatalf("%d writes applied and %d attempts answered by number, want 2 and 1", applied, resent)
	}
}

// TestANumberedBatchHoldingNoEntryIsNumberedToo: a batch may carry only its
// pairings, and its resend is recognized the same way.
func TestANumberedBatchHoldingNoEntryIsNumberedToo(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	claims := &storev1.EntryBatch{ShellRunClaims: []*storev1.ShellRunClaim{runClaim("task-1", "run-1")}}
	if _, err := d.WriteNumberedBatch(ctx(), "test-producer", writerNamed("writer-1", 1), claims, nil); err != nil {
		t.Fatalf("WriteNumberedBatch: %v", err)
	}

	// Act
	again, err := d.WriteNumberedBatch(ctx(), "test-producer", writerNamed("writer-1", 1), claims, nil)

	// Assert
	if err != nil || !again.Resent || highestBatch(t, d, "writer-1") != 1 {
		t.Fatalf("resend = %+v, %v, highest %d; want it answered by its number", again, err, highestBatch(t, d, "writer-1"))
	}
}

// TestANumberOutlivesTheStoreThatCommittedIt: the store is replaced between a
// batch's commit and its resend, which is what most often loses a reply.
func TestANumberOutlivesTheStoreThatCommittedIt(t *testing.T) {
	// Arrange
	_, log := newSink(t)
	path := filepath.Join(t.TempDir(), "store.db")
	opts := Options{Now: func() int64 { return testNow }, unsynced: true}
	first, err := OpenWithOptions(path, log, opts)
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	entries := []*storev1.StoreEntry{progressWrite("s-1", "a"), progressWrite("s-2", "b")}
	writeNumbered(t, first, "writer-1", 1, entries...)
	if err := first.Close(); err != nil {
		t.Fatalf("closing the first store: %v", err)
	}
	second, err := OpenWithOptions(path, log, opts)
	if err != nil {
		t.Fatalf("reopening: %v", err)
	}
	t.Cleanup(func() { second.Close() }) //nolint:errcheck // best-effort test teardown

	// Act
	again := writeNumbered(t, second, "writer-1", 1, entries...)

	// Assert
	if !again.Resent || again.Written != 0 {
		t.Fatalf("resend = %+v, want it answered by its number", again)
	}
}

// asTheBuildBefore makes this process the store build that does not know the
// writer table, for the rest of the test.
func asTheBuildBefore(t *testing.T) {
	t.Helper()
	inPlace, schema := inPlaceTables, schemaTables
	t.Cleanup(func() { inPlaceTables, schemaTables = inPlace, schema })
	inPlaceTables, schemaTables = inPlace[:0:0], nil
	for _, table := range inPlace {
		if table.name != batchWriterTable {
			inPlaceTables = append(inPlaceTables, table)
		}
	}
	for _, table := range schema {
		if table != batchWriterTable {
			schemaTables = append(schemaTables, table)
		}
	}
}

// rolledBack writes BATCHES as this build, each numbered, then hands the
// database to the build before.
func rolledBack(t *testing.T, batches ...[]*storev1.StoreEntry) (*DB, *sink) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "store.db")
	opts := Options{Now: func() int64 { return testNow }, unsynced: true}
	_, log := newSink(t)
	this, err := OpenWithOptions(path, log, opts)
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	for i, entries := range batches {
		writeNumbered(t, this, "writer-1", uint64(i+1), entries...)
	}
	if err := this.Close(); err != nil {
		t.Fatalf("closing this build's store: %v", err)
	}
	asTheBuildBefore(t)
	s, reopenLog := newSink(t)
	before, err := OpenWithOptions(path, reopenLog, opts)
	if err != nil {
		t.Fatalf("opening under the build before: %v", err)
	}
	t.Cleanup(func() { before.Close() }) //nolint:errcheck // best-effort test teardown
	return before, s
}

// TestTheBuildBeforeKeepsThisBuildsDatabase is a failed deploy of this build.
func TestTheBuildBeforeKeepsThisBuildsDatabase(t *testing.T) {
	// Act
	before, s := rolledBack(t, sameBatch(unitWrite("s-1", "said")))

	// Assert
	s.assertLogged(t, "info", "unknown_tables=[batch_writer]")
	if got := scalar[string](t, before, `SELECT write_id FROM entry WHERE upsert_key = ?`, settledKey); got != "s-1" {
		t.Fatalf("the row names %q, want s-1", got)
	}
}

// TestTheBuildBeforeAbsorbsWhatThisBuildLanded: that build does not know batch
// numbers, so a batch resent to it, or a write minted again, is judged alone.
func TestTheBuildBeforeAbsorbsWhatThisBuildLanded(t *testing.T) {
	tests := []struct {
		name    string
		batches [][]*storev1.StoreEntry
		resent  []*storev1.StoreEntry
	}{
		{"a displaced write and the one the row names",
			[][]*storev1.StoreEntry{sameBatch(unitWrite("s-1", "")), sameBatch(unitWrite("s-2", "said"))},
			sameBatch(unitWrite("s-1", ""), unitWrite("s-2", "said"))},
		{"progress its own batch overtook",
			[][]*storev1.StoreEntry{sameBatch(unitEntry("s-1", bashBeat()), unitEntry("s-2", bashOutput()))},
			sameBatch(unitEntry("s-1", bashBeat()), unitEntry("s-2", bashOutput()))},
		{"two pieces of progress their own batch overtook",
			[][]*storev1.StoreEntry{sameBatch(unitEntry("s-1", bashBeat()), unitEntry("s-2", bashBeat()), unitEntry("s-3", bashOutput()))},
			sameBatch(unitEntry("s-1", bashBeat()), unitEntry("s-2", bashBeat()), unitEntry("s-3", bashOutput()))},
		{"progress on both sides of the write that overtook it",
			[][]*storev1.StoreEntry{sameBatch(unitEntry("s-1", bashBeat()), unitEntry("s-2", bashOutput()), unitEntry("s-3", bashBeat()))},
			sameBatch(unitEntry("s-1", bashBeat()), unitEntry("s-2", bashOutput()), unitEntry("s-3", bashBeat()))},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			before, _ := rolledBack(t, tc.batches...)
			seq := highestWriteSeq(t, before)

			// Act
			again := writeOK(t, before, tc.resent...)

			// Assert
			if again.Absorbed != len(tc.resent) || highestWriteSeq(t, before) != seq {
				t.Fatalf("resend = %+v at write_seq %d, want all absorbed at %d", again, highestWriteSeq(t, before), seq)
			}
		})
	}
}

func writeBeat() *conversationv1.AgentWrite {
	return &conversationv1.AgentWrite{Result: &conversationv1.AgentWrite_Progress{Progress: &conversationv1.AgentToolCallProgress{LastProgressAtMs: 1}}}
}

// TestTheBuildBeforeEndsOnABatchsLastWord: progress this build forgot lands
// again under the build before, and the row still ends where the batch left it.
func TestTheBuildBeforeEndsOnABatchsLastWord(t *testing.T) {
	diagnostics := &conversationv1.AgentWrite{Result: &conversationv1.AgentWrite_Diagnostics{Diagnostics: &conversationv1.AgentDiagnosticsReport{}}}
	tests := []struct {
		name   string
		writes []*storev1.StoreEntry
	}{
		{"progress", sameBatch(unitEntry("s-1", bashBeat()), unitEntry("s-2", bashBeat()))},
		{"the conclusion", sameBatch(unitEntry("s-1", bashBeat()), unitEntry("s-2", bashSuccess()))},
		{"the conclusion, with progress after it", sameBatch(unitEntry("s-1", bashBeat()), unitEntry("s-2", bashSuccess()), unitEntry("s-3", bashBeat()))},
		{"a consequence", sameBatch(unitEntry("s-1", writeBeat()), unitEntry("s-2", diagnostics))},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			before, _ := rolledBack(t, tc.writes)

			// Act
			writeOK(t, before, tc.writes...)

			// Assert
			if got := scalar[string](t, before, `SELECT write_id FROM entry WHERE upsert_key = ?`, settledKey); got != "s-2" {
				t.Fatalf("the row names %q, want s-2, where the batch left it", got)
			}
		})
	}
}

func TestAGapUpwardIsApplied(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	writeNumbered(t, d, "writer-1", 1, progressWrite("s-1", "a"))

	// Act
	result := writeNumbered(t, d, "writer-1", 9, progressWrite("s-2", "b"))

	// Assert
	if result.Resent || result.Written != 1 || highestBatch(t, d, "writer-1") != 9 {
		t.Fatalf("batch 9 = %+v, highest %d; want it written and the writer at 9", result, highestBatch(t, d, "writer-1"))
	}
}

func TestEachWriterCountsItsOwnBatches(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	writeNumbered(t, d, "writer-1", 5, progressWrite("s-1", "a"))

	// Act: a restarted shim is a new writer, counting from 1.
	result := writeNumbered(t, d, "writer-2", 1, progressWrite("s-2", "b"))

	// Assert
	if result.Resent || result.Written != 1 || highestBatch(t, d, "writer-1") != 5 || highestBatch(t, d, "writer-2") != 1 {
		t.Fatalf("writer-2's first batch = %+v (writer-1 at %d, writer-2 at %d)", result, highestBatch(t, d, "writer-1"), highestBatch(t, d, "writer-2"))
	}
}

// ---- the number answers before the content is judged ----

// malformedWrite is an entry this store refuses: a stream-plane write that
// states a conversion version.
func malformedWrite(writeID string) *storev1.StoreEntry {
	entry := unitWrite(writeID, "said")
	entry.ConversionVersion = fileVersion()
	return entry
}

func TestACommittedNumberIsAnsweredWhateverItsContentNowSays(t *testing.T) {
	// Arrange
	d, s := newStore(t)
	writeNumbered(t, d, "writer-1", 1, unitWrite("s-1", "said"))

	// Act
	result, err := d.WriteNumberedBatch(ctx(), "test-producer", writerNamed("writer-1", 1), batch(malformedWrite("s-1")), nil)

	// Assert
	if err != nil || !result.Resent {
		t.Fatalf("WriteNumberedBatch = %+v, %v; want the answer owed", result, err)
	}
	for _, record := range s.records(t) {
		if site, refused := record["refusal_site"]; refused {
			t.Fatalf("a refusal was recorded at %v for a committed batch", site)
		}
	}
	s.assertLogged(t, "info", "though this build would refuse its content: ")
	s.assertLogged(t, "info", "conversion_version")
}

func TestARefusedBatchAboveTheHighestNumberIsRefused(t *testing.T) {
	// Arrange
	d, s := newStore(t)
	writeNumbered(t, d, "writer-1", 1, unitWrite("s-1", "said"))

	// Act
	_, err := d.WriteNumberedBatch(ctx(), "test-producer", writerNamed("writer-1", 2), batch(malformedWrite("s-2")), nil)

	// Assert
	if !errors.Is(err, ErrInvalid) || highestBatch(t, d, "writer-1") != 1 {
		t.Fatalf("WriteNumberedBatch = %v, highest %d; want a refusal and the writer still at 1", err, highestBatch(t, d, "writer-1"))
	}
	s.assertTracedRefusal(t, "conversion_version")
}

// errRefusedNow is why a build would refuse the content it is asked about.
var errRefusedNow = errors.New("refused by this build")

func TestCommittedBatchAnswer(t *testing.T) {
	tests := []struct {
		name  string
		named *storev1.WriterBatch
		want  bool
	}{
		{"the highest number", writerNamed("writer-1", 3), true},
		{"a lower number", writerNamed("writer-1", 2), true},
		{"a higher number", writerNamed("writer-1", 4), false},
		{"a writer never heard of", writerNamed("writer-2", 1), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			writeNumbered(t, d, "writer-1", 3, unitWrite("s-1", "said"))

			// Act
			_, committed, err := d.CommittedBatchAnswer(ctx(), tc.named, errRefusedNow)

			// Assert
			if err != nil || committed != tc.want {
				t.Fatalf("CommittedBatchAnswer = %t, %v; want %t", committed, err, tc.want)
			}
		})
	}
}

// ---- refusals and failures ----

func TestABatchNamedWrongIsRefusedByBothReaders(t *testing.T) {
	names := []struct {
		name  string
		named *storev1.WriterBatch
		site  string
	}{
		{"no writer id", writerNamed("", 1), SiteWriterIDEmpty},
		{"number 0", writerNamed("writer-1", 0), SiteWriterBatchNumberZero},
	}
	calls := []struct {
		name string
		call func(d *DB, named *storev1.WriterBatch) error
	}{
		{"WriteNumberedBatch", func(d *DB, named *storev1.WriterBatch) error {
			_, err := d.WriteNumberedBatch(ctx(), "test-producer", named, batch(unitWrite("s-1", "said")), nil)
			return err
		}},
		{"CommittedBatchAnswer", func(d *DB, named *storev1.WriterBatch) error {
			_, _, err := d.CommittedBatchAnswer(ctx(), named, errRefusedNow)
			return err
		}},
	}
	for _, name := range names {
		for _, call := range calls {
			t.Run(call.name+": "+name.name, func(t *testing.T) {
				// Arrange
				d, s := newStore(t)

				// Act
				err := call.call(d, name.named)

				// Assert
				if !errors.Is(err, ErrInvalid) || RefusalSite(err) != name.site {
					t.Fatalf("error = %v at site %q, want invalid at %q", err, RefusalSite(err), name.site)
				}
				if rows := scalar[int](t, d, `SELECT (SELECT COUNT(*) FROM entry) + (SELECT COUNT(*) FROM batch_writer)`); rows != 0 {
					t.Fatalf("%d rows were written by a refused batch", rows)
				}
				s.assertTracedRefusal(t, "writer_batch")
			})
		}
	}
}

func TestAFailedTransactionLeavesTheWriterWhereItWas(t *testing.T) {
	tests := []struct {
		name    string
		arrange string
		entry   *storev1.StoreEntry
		is      error
	}{
		{"an entry is refused inside the transaction", "", sessionUpdateEntry("s-2", settledKey), ErrInvalid},
		{"the displaced write cannot be kept",
			`CREATE TRIGGER refuse_ledger BEFORE INSERT ON write_ledger BEGIN SELECT RAISE(ABORT, 'ledger refused'); END`,
			unitWrite("s-2", "again"), ErrStorage},
		{"the writer's row cannot be moved",
			`CREATE TRIGGER refuse_writer BEFORE UPDATE ON batch_writer BEGIN SELECT RAISE(ABORT, 'writer refused'); END`,
			unitWrite("s-2", "again"), ErrStorage},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			d, s := newStore(t)
			writeNumbered(t, d, "writer-1", 1, unitWrite("s-1", "said"))
			if tc.arrange != "" {
				if _, err := d.sql.Exec(tc.arrange); err != nil {
					t.Fatalf("arranging the failure: %v", err)
				}
			}

			// Act
			_, err := d.WriteNumberedBatch(ctx(), "test-producer", writerNamed("writer-1", 2), batch(tc.entry), nil)

			// Assert
			if !errors.Is(err, tc.is) {
				t.Fatalf("WriteNumberedBatch = %v, want %v", err, tc.is)
			}
			if got := scalar[string](t, d, `SELECT write_id FROM entry WHERE upsert_key = ?`, settledKey); got != "s-1" || highestBatch(t, d, "writer-1") != 1 || ledgerHas(t, d, "s-1") {
				t.Fatalf("row names %q, writer at %d, s-1 in the ledger %t; want nothing moved", got, highestBatch(t, d, "writer-1"), ledgerHas(t, d, "s-1"))
			}
			if tc.is == ErrStorage {
				s.assertLogged(t, "error", "refused")
			} else {
				s.assertTracedRefusal(t, "would change the row's kind")
			}
		})
	}
}

func TestAStoredAnswerThatCannotBeReadIsAStorageFailure(t *testing.T) {
	// Arrange: a store that has come up since, which has the answer from the row
	// alone.
	d, s := newStore(t)
	writeNumbered(t, d, "writer-1", 1, unitWrite("s-1", "said"))
	if _, err := d.sql.Exec(`UPDATE batch_writer SET answer = x'ff'`); err != nil {
		t.Fatalf("corrupting the answer: %v", err)
	}
	forgetMemory(d)

	// Act
	_, _, err := d.CommittedBatchAnswer(ctx(), writerNamed("writer-1", 1), errRefusedNow)

	// Assert
	if !errors.Is(err, ErrStorage) {
		t.Fatalf("CommittedBatchAnswer = %v, want a storage failure", err)
	}
	s.assertLogged(t, "error", "the stored answer of batch 1 of writer \"writer-1\" cannot be decoded")
}

func TestABatchWriterThatCannotBeReadIsAStorageFailure(t *testing.T) {
	// Arrange
	d, s := newStore(t)
	if _, err := d.sql.Exec(`DROP TABLE batch_writer`); err != nil {
		t.Fatalf("dropping the table: %v", err)
	}

	// Act
	_, err := d.WriteNumberedBatch(ctx(), "test-producer", writerNamed("writer-1", 1), batch(unitWrite("s-1", "said")), nil)

	// Assert
	if !errors.Is(err, ErrStorage) || highestWriteSeq(t, d) != 0 {
		t.Fatalf("WriteNumberedBatch = %v at write_seq %d, want a storage failure and nothing written", err, highestWriteSeq(t, d))
	}
	s.assertLogged(t, "error", "reading the highest batch of writer")
}
