package db

import (
	"context"
	"reflect"
	"testing"
	"time"

	"zettel/logging/clock/clocktest"
	storev1 "zettel/proto/store/v1"
)

// newOpenTextStore is a store whose clock the test moves, with one response
// block held: its row an empty start, and "Hello" in memory.
func newOpenTextStore(t *testing.T) (*DB, *sink, *clocktest.Fake) {
	t.Helper()
	clock := clocktest.NewFake(t, time.Unix(1, 0))
	s, log := newSink(t)
	d := memoryStore(t, log, Options{Now: func() int64 { return testNow }, Clock: clock.Now})
	writeOK(t, d, blockEntry("s", responseBlock.start("")))
	writeOK(t, d, blockEntry("f-1", responseBlock.fragment(0, "Hello")))
	return d, s, clock
}

// startOpenTextJob runs the job on d with its timers on clock, and answers what
// receives at the end of every pass.
func startOpenTextJob(t *testing.T, d *DB, clock *clocktest.Fake) (passed <-chan struct{}) {
	t.Helper()
	passes := make(chan struct{}, 64)
	d.jobClock = clock
	d.openTextPassed = func() { passes <- struct{}{} }
	jobCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.RunOpenTextWrites(jobCtx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return passes
}

func TestTheJobWritesAnOpenBlocksTextOnceItIsDue(t *testing.T) {
	// Arrange
	d, _, clock := newOpenTextStore(t)
	passed := startOpenTextJob(t, d, clock)

	// Act
	after := clock.NextAsked()
	clock.Advance(openTextInterval)
	<-passed

	// Assert
	if after != openTextInterval {
		t.Fatalf("the job waited %s, want the block's whole interval", after)
	}
	if got := rowText(t, d, blockKey); got != "Hello" {
		t.Fatalf("row text = %q, want %q", got, "Hello")
	}
}

func TestTheJobHoldingNothingWaitsForABlock(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	clock := clocktest.NewFake(t, time.Unix(0, 0))
	startOpenTextJob(t, d, clock)

	// Act
	writeOK(t, d, blockEntry("s", responseBlock.start("")))
	after := clock.NextAsked()

	// Assert: the first timer the job ever made is this block's.
	if after <= 0 || after > openTextInterval {
		t.Fatalf("the job waits %s for the block, want at most its interval", after)
	}
}

// TestADueWriteTellsNobody: every row is written at an ordinal of its own, and
// no line is handed out.
func TestADueWriteTellsNobody(t *testing.T) {
	// Arrange: two due blocks.
	d, _, clock := newOpenTextStore(t)
	h := collect(d)
	other := func(writeID string, item any) *storev1.StoreEntry {
		return pageEntry(writeID, "activity:block-2", blockBook, frameItem(activityFrame(blockBook, "block-2", item)))
	}
	writeOK(t, d, other("s-2", thinkingBlock.start("")))
	writeOK(t, d, other("f-2", thinkingBlock.fragment(0, "Hmm")))
	clock.Advance(openTextInterval)
	lines, seq := len(h.lines), highestWriteSeq(t, d)

	// Act
	passOnce(t, d)

	// Assert
	if rowText(t, d, blockKey) != "Hello" || rowText(t, d, "activity:block-2") != "Hmm" {
		t.Fatalf("row texts = %q and %q, want both blocks' texts", rowText(t, d, blockKey), rowText(t, d, "activity:block-2"))
	}
	if len(h.lines) != lines || highestWriteSeq(t, d) != seq+2 {
		t.Fatalf("%d new lines, write_seq %d (was %d); want nobody told, and an ordinal for each row", len(h.lines)-lines, highestWriteSeq(t, d), seq)
	}
}

// TestTheTextsOfOnePassAreOneCommit: when the second of two cannot be written,
// the first is not either.
func TestTheTextsOfOnePassAreOneCommit(t *testing.T) {
	// Arrange
	d, s, clock := newOpenTextStore(t)
	s.expectError("cannot be decoded to write its open text")
	secondKey := "activity:block-2"
	second := func(writeID string, item any) *storev1.StoreEntry {
		return pageEntry(writeID, secondKey, blockBook, frameItem(activityFrame(blockBook, "block-2", item)))
	}
	writeOK(t, d, second("s-2", responseBlock.start("")))
	writeOK(t, d, second("f-2", responseBlock.fragment(0, "Hmm")))
	setFrame(t, d, secondKey, []byte{0xff})
	clock.Advance(openTextInterval)

	// Act
	err := d.writeDueText(ctx())

	// Assert
	if err == nil || rowText(t, d, blockKey) != "" {
		t.Fatalf("err = %v with the first row's text %q, want neither written", err, rowText(t, d, blockKey))
	}
}

func TestWhichTextsAreWrittenWhenTheJobPasses(t *testing.T) {
	due := func(clock *clocktest.Fake) { clock.Advance(openTextInterval) }
	tests := []struct {
		name     string
		before   func(t *testing.T, d *DB, clock *clocktest.Fake)
		wantRow  string
		wantHeld bool
	}{
		{name: "a block open for less than the interval waits",
			before:   func(_ *testing.T, _ *DB, clock *clocktest.Fake) { clock.Advance(openTextInterval - time.Nanosecond) },
			wantRow:  "",
			wantHeld: true},
		{name: "a due block is written and still held",
			before:   func(_ *testing.T, _ *DB, clock *clocktest.Fake) { due(clock) },
			wantRow:  "Hello",
			wantHeld: true},
		{name: "text that came after a write waits an interval of its own",
			before: func(t *testing.T, d *DB, clock *clocktest.Fake) {
				due(clock)
				passOnce(t, d)
				writeOK(t, d, blockEntry("f-2", responseBlock.fragment(5, "!")))
				clock.Advance(openTextInterval - time.Nanosecond)
			},
			wantRow:  "Hello",
			wantHeld: true},
		{name: "and is written once that has passed",
			before: func(t *testing.T, d *DB, clock *clocktest.Fake) {
				due(clock)
				passOnce(t, d)
				writeOK(t, d, blockEntry("f-2", responseBlock.fragment(5, "!")))
				due(clock)
			},
			wantRow:  "Hello!",
			wantHeld: true},
		{name: "a block that got nothing more is let go",
			before: func(t *testing.T, d *DB, clock *clocktest.Fake) {
				due(clock)
				passOnce(t, d)
				due(clock)
			},
			wantRow: "Hello"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _, clock := newOpenTextStore(t)
			tt.before(t, d, clock)

			// Act
			passOnce(t, d)

			// Assert
			if got := rowText(t, d, blockKey); got != tt.wantRow {
				t.Fatalf("row text = %q, want %q", got, tt.wantRow)
			}
			if _, held := heldText(d, blockKey); held != tt.wantHeld {
				t.Fatalf("held = %v, want %v", held, tt.wantHeld)
			}
		})
	}
}

// passOnce is one pass of the job at the clock's instant.
func passOnce(t *testing.T, d *DB) {
	t.Helper()
	if err := d.writeDueText(ctx()); err != nil {
		t.Fatalf("writeDueText: %v", err)
	}
}

// quietBlock is a store whose open block has "Hello" in its row and was let go
// of, because nothing more arrived.
func quietBlock(t *testing.T) (*DB, *handOuts) {
	t.Helper()
	d, _, clock := newOpenTextStore(t)
	h := collect(d)
	for range 2 {
		clock.Advance(openTextInterval)
		passOnce(t, d)
	}
	if _, held := heldText(d, blockKey); held || rowText(t, d, blockKey) != "Hello" {
		t.Fatalf("held = %v with the row's text %q, want the block let go of and its text in its row", held, rowText(t, d, blockKey))
	}
	return d, h
}

// TestABlockLetGoIsReadBackByItsNextFragment: a shim that was only quiet goes on
// where it stopped.
func TestABlockLetGoIsReadBackByItsNextFragment(t *testing.T) {
	// Arrange
	d, _ := quietBlock(t)

	// Act
	result := writeOK(t, d, blockEntry("f-2", responseBlock.fragment(5, "!")))

	// Assert
	if text, _ := heldText(d, blockKey); text != "Hello!" || result.Delivered != 1 {
		t.Fatalf("held %q, result %+v; want the text continued from the row", text, result)
	}
}

// TestABlockTakenBackIsStartedAgain: the start with the row's text and the
// fragment are one hand-out, so no watch joins between them.
func TestABlockTakenBackIsStartedAgain(t *testing.T) {
	// Arrange
	d, h := quietBlock(t)
	before, _ := d.open.counts()

	// Act
	writeOK(t, d, blockEntry("f-2", responseBlock.fragment(5, "!")), blockEntry("f-3", responseBlock.fragment(6, "?")))

	// Assert
	if len(h.deliveries) != 1 || len(h.lines) != 3 {
		t.Fatalf("%d hand-outs of %d lines, want one of the start and the two fragments", len(h.deliveries), len(h.lines))
	}
	start, _ := lineBlockFrame(h.lines[0].Line.GetLine())
	if start.says != saysStart || start.text != "Hello" || !h.lines[0].Unstored {
		t.Fatalf("first line = %+v (unstored %v), want the start with the row's text", start, h.lines[0].Unstored)
	}
	if delivered, _ := d.open.counts(); delivered-before != 2 {
		t.Fatalf("delivered = %d, want the two fragments counted and not the start", delivered-before)
	}
}

// TestABlockTakenBackBesideARowIsStartedAgain: a batch that also writes a row
// takes the block back inside its transaction.
func TestABlockTakenBackBesideARowIsStartedAgain(t *testing.T) {
	// Arrange
	d, h := quietBlock(t)
	other := pageEntry("w-other", "activity:other", blockBook, frameItem(activityFrame(blockBook, "other", responseBlock.closed("other"))))

	// Act
	writeOK(t, d, blockEntry("f-2", responseBlock.fragment(5, "!")), other)

	// Assert
	if len(h.deliveries) != 1 || !h.deliveries[0].Committed || len(h.lines) != 3 {
		t.Fatalf("hand-outs = %+v, want one committed hand-out of the start, the fragment and the row", h.deliveries)
	}
	if start, _ := lineBlockFrame(h.lines[0].Line.GetLine()); start.says != saysStart || start.text != "Hello" {
		t.Fatalf("first line = %+v, want the start with the row's text", start)
	}
}

// TestAWatchOpenedWhileABlockIsLetGoMeetsNoGap: the watch is given no start,
// since nobody holds the block, and its reader has less than the row does.
func TestAWatchOpenedWhileABlockIsLetGoMeetsNoGap(t *testing.T) {
	// Arrange: the reader left off with the beginning of the text.
	d, h := quietBlock(t)
	w := h.open(t, highestWriteSeqUnsigned(t, d))
	reader := blockReader{text: "He"}

	// Act
	writeOK(t, d, blockEntry("f-2", responseBlock.fragment(5, "!")))

	// Assert
	if len(w.handoff.Lines) != 0 {
		t.Fatalf("handoff = %+v, want nothing before the live lines", w.handoff.Lines)
	}
	for _, line := range w.served() {
		reader.read(line.Line)
	}
	if reader.text != "Hello!" || reader.gaps != 0 {
		t.Fatalf("a reader has %+v, want the whole text and no gap", reader)
	}
}

// writeClosing sends the file plane's closing frame of the test's block from a
// goroutine of its own, and answers where its error arrives.
func writeClosing(d *DB) <-chan error {
	closed := make(chan error, 1)
	go func() {
		_, err := d.WriteBatch(ctx(), "sidecar", WriteInteractive, batch(onFilePlane(blockEntry("c", responseBlock.closed("Hello, all")))), nil)
		closed <- err
	}()
	return closed
}

// TestACloseWaitsForABlockBeingTakenBack: the file plane tries to close the row
// after the fragment's batch read it, and before the hand-out.
func TestACloseWaitsForABlockBeingTakenBack(t *testing.T) {
	// Arrange
	d, h := quietBlock(t)
	w := h.open(t, highestWriteSeqUnsigned(t, d))
	queued := make(chan struct{})
	d.queuedForWrite = func(WriteClass) { close(queued) }
	var closed <-chan error
	d.blockRowsRead = func() {
		closed = writeClosing(d)
		select {
		case <-queued:
		case err := <-closed:
			t.Fatalf("the close went ahead of the block being taken back, and answered %v", err)
		}
	}

	// Act
	writeOK(t, d, blockEntry("f-2", responseBlock.fragment(5, "!")))
	if err := <-closed; err != nil {
		t.Fatalf("the close answered %v", err)
	}

	// Assert
	var says []blockSays
	for _, line := range w.served() {
		frame, _ := lineBlockFrame(line.Line.GetLine())
		says = append(says, frame.says)
	}
	if want := []blockSays{saysStart, saysFragment, saysClosed}; !reflect.DeepEqual(says, want) {
		t.Fatalf("served %v, want %v", says, want)
	}
	if _, held := heldText(d, blockKey); held {
		t.Fatal("the closed block is held")
	}
}

// TestAFragmentWaitsForACloseNotYetHandedOut: the row is closed on the disk and
// nobody was told. A page read there shows the close, and its watch must not be
// given a start behind it.
func TestAFragmentWaitsForACloseNotYetHandedOut(t *testing.T) {
	// Arrange: in the window after the close's commit, a page and its watch are
	// opened and the block's next fragment is sent.
	d, h := quietBlock(t)
	queued := make(chan struct{})
	d.queuedForWrite = func(WriteClass) { close(queued) }
	type answer struct {
		result WriteResult
		err    error
	}
	fragment := make(chan answer, 1)
	var page OpenedPage
	var w *bookWatch
	d.transactionCommitted = func(WriteClass) {
		page = openPage(t, d)
		w = h.open(t, page.PinSeq)
		go func() {
			result, err := d.WriteBatch(ctx(), "test-producer", WriteInteractive, batch(blockEntry("f-2", responseBlock.fragment(5, "!"))), nil)
			fragment <- answer{result, err}
		}()
		select {
		case <-queued:
		case early := <-fragment:
			t.Fatalf("the fragment did not wait for the hand-out: %+v", early)
		}
	}

	// Act
	writeOK(t, d, onFilePlane(blockEntry("c", responseBlock.closed("Hello, all"))))
	got := <-fragment

	// Assert
	if got.err != nil || got.result.Absorbed != 1 || got.result.Delivered != 0 {
		t.Fatalf("the fragment was answered %+v, want it absorbed", got)
	}
	if served := w.served(); len(served) != 0 {
		t.Fatalf("served %+v, want nothing after a page that shows the close", served)
	}
	if _, held := heldText(d, blockKey); held {
		t.Fatal("the closed block is held")
	}
}

// TestAfterACrashATakenBackBlockShortensNoReader: the row says less than a
// standing reader has.
func TestAfterACrashATakenBackBlockShortensNoReader(t *testing.T) {
	// Arrange: "Hello" is in the row, "!" was in memory alone, and the reader has
	// both.
	d, h := quietBlock(t)
	w := h.open(t, highestWriteSeqUnsigned(t, d))
	writeOK(t, d, blockEntry("f-2", responseBlock.fragment(5, "!")))
	forgetMemory(d)

	// Act: a fragment past the row's text, and the start the shim answers with.
	past := writeOK(t, d, blockEntry("f-3", responseBlock.fragment(6, "?")))
	handedOut := len(h.lines)
	resent := writeOK(t, d, blockEntry("f-2-again", responseBlock.fragment(5, "!")))
	shorter := h.lines[handedOut]
	writeOK(t, d, blockEntry("s-whole", responseBlock.start("Hello!?")))

	// Assert
	if len(past.Misplaced) != 1 || past.Delivered != 0 || resent.Delivered != 1 {
		t.Fatalf("past the row: %+v, following it: %+v; want the first asked for whole and the second delivered", past, resent)
	}
	if start, _ := lineBlockFrame(shorter.Line.GetLine()); start.says != saysStart || start.text != "Hello" {
		t.Fatalf("line = %+v, want the start with the row's shorter text", start)
	}
	reader := blockReader{text: "Hello"}
	for _, line := range w.served() {
		before := len(reader.text)
		if reader.read(line.Line); len(reader.text) < before {
			t.Fatalf("the text went from %d bytes to %q", before, reader.text)
		}
	}
	if reader.text != "Hello!?" || reader.gaps != 0 {
		t.Fatalf("a reader has %+v, want the whole text and no gap", reader)
	}
}

// TestTheFirstFragmentAfterAnOrderlyRestartStartsItsBlockAgain: the store wrote the
// text as it stopped, and its next process holds nothing.
func TestTheFirstFragmentAfterAnOrderlyRestartStartsItsBlockAgain(t *testing.T) {
	// Arrange
	d, _, _ := newOpenTextStore(t)
	if err := d.FlushOpenText(ctx()); err != nil {
		t.Fatalf("FlushOpenText: %v", err)
	}
	forgetMemory(d)
	h := collect(d)
	w := h.open(t, highestWriteSeqUnsigned(t, d))

	// Act
	writeOK(t, d, blockEntry("f-2", responseBlock.fragment(5, "!")))

	// Assert
	var reader blockReader
	for _, line := range w.served() {
		reader.read(line.Line)
	}
	if reader.text != "Hello!" || reader.gaps != 0 {
		t.Fatalf("a reader has %+v, want the row's text and the fragment", reader)
	}
}

// TestAResumedWatchIsGivenTheTextThatArrivedWhileItWasCut: the watch is resumed
// by the write it had come through, nobody holds the block any more, and no
// fragment follows. The row's own write is what brings the text.
func TestAResumedWatchIsGivenTheTextThatArrivedWhileItWasCut(t *testing.T) {
	tests := []struct {
		name string
		gone func(t *testing.T, d *DB, clock *clocktest.Fake)
	}{
		{"the block went quiet and was let go of", func(t *testing.T, d *DB, clock *clocktest.Fake) {
			for range 2 {
				clock.Advance(openTextInterval)
				passOnce(t, d)
			}
		}},
		{"the store was restarted as planned", func(t *testing.T, d *DB, _ *clocktest.Fake) {
			if err := d.FlushOpenText(ctx()); err != nil {
				t.Fatalf("FlushOpenText: %v", err)
			}
			forgetMemory(d)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the watch was cut once it had the empty start.
			d, _, clock := newOpenTextStore(t)
			h := collect(d)
			cutAt := highestWriteSeqUnsigned(t, d)
			tt.gone(t, d, clock)
			if _, held := heldText(d, blockKey); held {
				t.Fatal("the block is still held")
			}

			// Act
			w := h.open(t, cutAt)

			// Assert
			var reader blockReader
			for _, line := range w.served() {
				reader.read(line.Line)
			}
			if reader.text != "Hello" || reader.gaps != 0 {
				t.Fatalf("a reader has %+v, want the text the row holds", reader)
			}
		})
	}
}

func TestATextWriteLeavesABlockThatChangedMeanwhileAlone(t *testing.T) {
	tests := []struct {
		name  string
		write any
		want  blockSays
		text  string
	}{
		{"it closed", responseBlock.closed("Hello, all"), saysClosed, ""},
		{"its row says more", responseBlock.start("Hello, all"), saysStart, "Hello, all"},
		{"its row holds a fragment that states no position", responseBlock.unplaced("x"), saysUnplaced, "x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the copy is taken, and only then the block changes.
			d, _, _ := newOpenTextStore(t)
			copied := d.open.behind()
			writeOK(t, d, blockEntry("after", tt.write))
			before := string(scalar[[]byte](t, d, `SELECT frame FROM entry WHERE upsert_key = ?`, blockKey))

			// Act
			if err := d.writeOpenText(ctx(), copied); err != nil {
				t.Fatalf("writeOpenText: %v", err)
			}

			// Assert
			if after := string(scalar[[]byte](t, d, `SELECT frame FROM entry WHERE upsert_key = ?`, blockKey)); after != before {
				t.Fatal("the row was rewritten")
			}
			if frame, _ := lineBlockFrame(storedEntry(t, d, blockKey).GetAgentUpdate().GetServeableFrame()); frame.says != tt.want || frame.text != tt.text {
				t.Fatalf("row = %+v, want %v with %q", frame, tt.want, tt.text)
			}
		})
	}
}

func TestATextWriteThatFailsIsRecordedAndTriedAgain(t *testing.T) {
	// Arrange: the row cannot be decoded at the first pass.
	d, s, clock := newOpenTextStore(t)
	whole := scalar[[]byte](t, d, `SELECT frame FROM entry WHERE upsert_key = ?`, blockKey)
	setFrame(t, d, blockKey, []byte{0xff})
	clock.Advance(openTextInterval)

	// Act
	err := d.writeDueText(ctx())
	setFrame(t, d, blockKey, whole)
	clock.Advance(openTextInterval)
	passOnce(t, d)

	// Assert
	if err == nil {
		t.Fatal("the first pass succeeded over a row that cannot be decoded")
	}
	s.assertLogged(t, "error", "cannot be decoded to write its open text")
	if got := rowText(t, d, blockKey); got != "Hello" {
		t.Fatalf("row text = %q after the second pass, want %q", got, "Hello")
	}
}

func TestTheFlushWritesEveryOpenBlockHoweverYoung(t *testing.T) {
	// Arrange
	d, _, _ := newOpenTextStore(t)

	// Act
	err := d.FlushOpenText(ctx())

	// Assert
	if got := rowText(t, d, blockKey); err != nil || got != "Hello" {
		t.Fatalf("FlushOpenText = %v with row text %q, want %q", err, got, "Hello")
	}
}

func TestTheFlushWithNothingToWriteDoesNotWrite(t *testing.T) {
	// Arrange: a held block whose row has its whole text, and a caller that is
	// gone, for whom any write fails (TestAFlushWhoseCallerIsGoneFails).
	d, _ := newStore(t)
	writeOK(t, d, blockEntry("s", responseBlock.start("Hello")))
	gone, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	err := d.FlushOpenText(gone)

	// Assert
	if err != nil {
		t.Fatalf("FlushOpenText: %v", err)
	}
}

func TestAFlushWhoseCallerIsGoneFails(t *testing.T) {
	// Arrange
	d, _, _ := newOpenTextStore(t)
	gone, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	err := d.FlushOpenText(gone)

	// Assert
	if err == nil || rowText(t, d, blockKey) != "" {
		t.Fatalf("err = %v with row text %q, want the write refused", err, rowText(t, d, blockKey))
	}
}

// A rewrite puts another file under the store while a block is open. The block's
// text is not in either file, so it has to go on through the swap and be written
// into the new one.
func TestAnOpenBlockGoesOnThroughARewriteOfTheFile(t *testing.T) {
	// Arrange: a fragment arrives while writes and reads are both held.
	d, _ := bloatedStore(t)
	h := collect(d)
	writeOK(t, d, blockEntry("s", responseBlock.start("")))
	writeOK(t, d, blockEntry("f-1", responseBlock.fragment(0, "Hel")))
	d.rewriteStep = func(step string) error {
		if step == swapStepKeepOld {
			writeOK(t, d, blockEntry("f-2", responseBlock.fragment(3, "lo")))
		}
		return nil
	}

	// Act: the text is written into the new file, and the block is taken back
	// from it.
	mustRewrite(t, d, testRewritePolicy())
	if err := d.FlushOpenText(ctx()); err != nil {
		t.Fatalf("FlushOpenText: %v", err)
	}
	row := rowText(t, d, blockKey)
	forgetMemory(d)
	last := writeOK(t, d, blockEntry("f-3", responseBlock.fragment(5, ", w")))

	// Assert
	if row != "Hello" || last.Delivered != 1 {
		t.Fatalf("the new file's row says %q and the next fragment gave %+v, want %q and one delivered", row, last, "Hello")
	}
	var reader blockReader
	for _, line := range h.lines {
		reader.read(line.Line)
	}
	if reader.text != "Hello, w" || reader.gaps != 0 {
		t.Fatalf("a reader has %+v, want the whole text and no gap", reader)
	}
}
