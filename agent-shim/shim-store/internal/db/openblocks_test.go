package db

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
)

const (
	blockBook = "agent-1"
	blockID   = "block-1"
	blockKey  = "activity:" + blockID
)

// ---- the frames of a block ----

// blockKind writes the frames of one kind of block, so a rule both kinds follow
// is tested on both.
type blockKind struct {
	name     string
	start    func(text string) any
	fragment func(begins uint64, text string) any
	unplaced func(text string) any
	closed   func(text string) any
}

var responseBlock = blockKind{
	name: "a response",
	start: func(text string) any {
		start := &conversationv1.AgentResponseStart{}
		if text != "" {
			start.MarkdownSoFar = &text
		}
		return &conversationv1.AgentResponse{Result: &conversationv1.AgentResponse_Start{Start: start}}
	},
	fragment: func(begins uint64, text string) any {
		return &conversationv1.AgentResponse{Result: &conversationv1.AgentResponse_Update{Update: &conversationv1.AgentResponseUpdate{NewMarkdown: text, BeginsAtByte: &begins}}}
	},
	unplaced: func(text string) any {
		return &conversationv1.AgentResponse{Result: &conversationv1.AgentResponse_Update{Update: &conversationv1.AgentResponseUpdate{NewMarkdown: text}}}
	},
	closed: func(text string) any { return proseSaying(text) },
}

func thinkingText(delta *conversationv1.AgentThinkingTextDelta) any {
	return &conversationv1.AgentThinking{Result: &conversationv1.AgentThinking_Update{Update: &conversationv1.AgentThinkingUpdate{
		Reasoning: &conversationv1.AgentThinkingUpdate_Text{Text: delta},
	}}}
}

var thinkingBlock = blockKind{
	name: "a thinking block",
	start: func(text string) any {
		start := &conversationv1.AgentThinkingStart{}
		if text != "" {
			start.TextSoFar = &text
		}
		return &conversationv1.AgentThinking{Result: &conversationv1.AgentThinking_Start{Start: start}}
	},
	fragment: func(begins uint64, text string) any {
		return thinkingText(&conversationv1.AgentThinkingTextDelta{NewText: text, BeginsAtByte: &begins})
	},
	unplaced: func(text string) any { return thinkingText(&conversationv1.AgentThinkingTextDelta{NewText: text}) },
	closed: func(text string) any {
		return &conversationv1.AgentThinking{Result: &conversationv1.AgentThinking_Success{Success: &conversationv1.AgentThinkingSuccess{
			Reasoning: &conversationv1.AgentThinkingSuccess_Text{Text: &conversationv1.AgentThinkingText{Text: text}},
		}}}
	},
}

var blockKinds = []blockKind{responseBlock, thinkingBlock}

// withheldEstimate is a withheld thinking block's update.
func withheldEstimate(tokens uint64) any {
	return &conversationv1.AgentThinking{Result: &conversationv1.AgentThinking_Update{Update: &conversationv1.AgentThinkingUpdate{
		Reasoning: &conversationv1.AgentThinkingUpdate_Withheld{Withheld: &conversationv1.AgentThinkingWithheld{}},
		Estimated: &conversationv1.AgentThinkingTokenEstimate{EstimatedTokens: tokens},
	}}}
}

// blockEntry is one stream-plane write of the test's block.
func blockEntry(writeID string, item any) *storev1.StoreEntry {
	return pageEntry(writeID, blockKey, blockBook, frameItem(activityFrame(blockBook, blockID, item)))
}

// ---- a reader, folding lines as the contract tells one to ----

// blockReader holds one block as conversation.v1 says a reader does: a start
// never shortens its text, a fragment is placed by where it begins, and nothing
// reopens a closed block.
type blockReader struct {
	text   string
	closed bool
	// gaps counts fragments that began past the text's end, and repeats the
	// closing frames after the first.
	gaps, repeats int
	drawn         int
}

func (b *blockReader) read(line *storev1.StoreLineAt) {
	frame, ok := lineBlockFrame(line.GetLine())
	if !ok {
		return
	}
	b.drawn++
	switch {
	case frame.says == saysClosed:
		if b.closed {
			b.repeats++
		}
		b.closed = true
		b.text = closedText(line)
	case b.closed:
	case frame.says == saysStart && len(frame.text) > len(b.text):
		b.text = frame.text
	case frame.says == saysFragment:
		switch placeFragment(frame, len(b.text)) {
		case placedNext:
			b.text += frame.text
		case placedApart:
			b.gaps++
		}
	}
}

func closedText(line *storev1.StoreLineAt) string {
	activity := pageLineActivity(line.GetLine())
	if response := activity.GetResponse(); response != nil {
		return response.GetSuccess().GetProse().GetMarkdown()
	}
	return activity.GetThinking().GetSuccess().GetText().GetText()
}

// handOuts collects what a store hands out, in order, and the watches joined to
// it. The sink runs under the hand-out's mutex and a test writes from one
// goroutine at a time, so it needs no lock of its own.
type handOuts struct {
	d          *DB
	lines      []LineWritten
	deliveries []Delivery
	watches    []*bookWatch
}

// bookWatch is one watch: what it serves before its live lines, and those.
type bookWatch struct {
	handoff BookHandoff
	live    []LineWritten
}

func collect(d *DB) *handOuts {
	h := &handOuts{d: d}
	d.OnDelivery(func(_ context.Context, delivery Delivery) func() {
		h.deliveries = append(h.deliveries, delivery)
		h.lines = append(h.lines, delivery.Lines...)
		for _, w := range h.watches {
			w.live = append(w.live, delivery.Lines...)
		}
		return nil
	})
	return h
}

// open is a watch of the test's book after PINSEQ, joined as the server joins one.
func (h *handOuts) open(t *testing.T, pinSeq uint64) *bookWatch {
	t.Helper()
	w := &bookWatch{}
	handoff, err := h.d.FollowBook(ctx(), blockBook, pinSeq, pinSeq, func() { h.watches = append(h.watches, w) })
	if err != nil {
		t.Fatalf("FollowBook: %v", err)
	}
	w.handoff = handoff
	return w
}

// served is every line the watch sends, in order: before the live ones, and the
// live ones it admits.
func (w *bookWatch) served() []LineWritten {
	served := append([]LineWritten{}, w.handoff.Lines...)
	for _, line := range w.live {
		if w.handoff.Admits(line) {
			served = append(served, line)
		}
	}
	return served
}

// reads is the block after a reader folded PAGE and then everything the watch
// sends.
func (w *bookWatch) reads(page *storev1.AgentSessionPage) blockReader {
	var reader blockReader
	for _, line := range page.GetLines() {
		reader.read(line)
	}
	for _, line := range w.served() {
		reader.read(line.Line)
	}
	return reader
}

// openPage is the newest page of the test's book.
func openPage(t *testing.T, d *DB) OpenedPage {
	t.Helper()
	opened, err := d.OpenPage(ctx(), blockBook, Repaint())
	if err != nil {
		t.Fatalf("OpenPage: %v", err)
	}
	return opened
}

// heldText is the text the store holds for KEY, false when it holds no block.
func heldText(d *DB, key string) (string, bool) {
	d.open.mu.Lock()
	defer d.open.mu.Unlock()
	b := d.open.blocks[key]
	if b == nil {
		return "", false
	}
	return string(b.text), true
}

// rowText is what the stored row says: the text of its start.
func rowText(t *testing.T, d *DB, key string) string {
	t.Helper()
	frame, ok := lineBlockFrame(storedEntry(t, d, key).GetAgentUpdate().GetServeableFrame())
	if !ok || frame.says != saysStart {
		t.Fatalf("row %q does not hold a start: %+v", key, frame)
	}
	return frame.text
}

// ---- a fragment is delivered, not stored ----

func TestAFragmentIsHandedOutAndNoRowIsWritten(t *testing.T) {
	for _, kind := range blockKinds {
		t.Run(kind.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			h := collect(d)
			writeNumbered(t, d, "writer-1", 1, stampedTurn(blockEntry("s", kind.start("")), "turn-1"))
			started, seq := h.lines[0], highestWriteSeq(t, d)

			// Act
			result := writeNumbered(t, d, "writer-1", 2, blockEntry("f-1", kind.fragment(0, "Hel")), blockEntry("f-2", kind.fragment(3, "lo")))

			// Assert
			if result.Delivered != 2 || result.Written != 0 || len(result.Misplaced) != 0 {
				t.Fatalf("result = %+v, want two fragments delivered and nothing written", result)
			}
			if highestWriteSeq(t, d) != seq || highestBatch(t, d, "writer-1") != 1 || rowText(t, d, blockKey) != "" {
				t.Fatalf("write_seq %d (was %d), committed batch %d, row text %q; want the database untouched", highestWriteSeq(t, d), seq, highestBatch(t, d, "writer-1"), rowText(t, d, blockKey))
			}
			last := h.deliveries[len(h.deliveries)-1]
			if last.Committed || len(last.Lines) != 2 || last.Producer != "test-producer" {
				t.Fatalf("delivery = %+v, want the two fragments of a batch that committed nothing", last)
			}
			for _, line := range last.Lines {
				if !line.Unstored || line.Line.GetAt().GetValue() != started.Line.GetAt().GetValue() || line.Line.GetTurn().GetValue() != "turn-1" || !proto.Equal(line.Line.GetReceivedPlace(), started.Line.GetReceivedPlace()) {
					t.Fatalf("line = %+v, want the block's own pointer, turn and place %+v", line, started)
				}
			}
			if text, _ := heldText(d, blockKey); text != "Hello" {
				t.Fatalf("held text = %q, want %q", text, "Hello")
			}
		})
	}
}

func TestAWithheldBlocksEstimateIsHandedOutAndKeptNowhere(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	h := collect(d)
	writeOK(t, d, blockEntry("s", thinkingBlock.start("")))
	seq := highestWriteSeq(t, d)

	// Act
	result := writeOK(t, d, blockEntry("e-1", withheldEstimate(40)))

	// Assert
	if result.Delivered != 1 || highestWriteSeq(t, d) != seq {
		t.Fatalf("result = %+v at write_seq %d, want one delivery and no row", result, highestWriteSeq(t, d))
	}
	if got := pageLineActivity(h.lines[1].Line.GetLine()).GetThinking().GetUpdate().GetEstimated().GetEstimatedTokens(); got != 40 {
		t.Fatalf("estimate = %d, want 40", got)
	}
	if text, held := heldText(d, blockKey); !held || text != "" {
		t.Fatalf("held = %q (%v), want the open block with no text", text, held)
	}
}

func TestAFragmentThatStatesNoPositionIsStored(t *testing.T) {
	for _, kind := range blockKinds {
		t.Run(kind.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			collect(d)
			writeOK(t, d, blockEntry("s", kind.start("")))

			// Act
			result := writeOK(t, d, blockEntry("f-1", kind.unplaced("Hel")))

			// Assert
			frame, _ := lineBlockFrame(storedEntry(t, d, blockKey).GetAgentUpdate().GetServeableFrame())
			if result.Written != 1 || result.Delivered != 0 || frame.says != saysUnplaced || frame.text != "Hel" {
				t.Fatalf("result = %+v, row = %+v; want the fragment stored as the row", result, frame)
			}
			if _, held := heldText(d, blockKey); held {
				t.Fatal("the block is still held, though nobody knows its whole text")
			}
		})
	}
}

func TestAFragmentOnTheFilePlaneIsARow(t *testing.T) {
	// Arrange
	d, _ := newStore(t)

	// Act
	result := writeOK(t, d, onFilePlane(blockEntry("f-1", responseBlock.fragment(0, "Hel"))))

	// Assert
	if result.Written != 1 || result.Delivered != 0 {
		t.Fatalf("result = %+v, want one row", result)
	}
}

func TestAFragmentOfAnUnknownOwnerIsRefused(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	h := collect(d)
	writeOK(t, d, blockEntry("s", responseBlock.start("")))
	unowned := unownedEntry("f-1", blockKey, activityFrame("", blockID, responseBlock.fragment(0, "Hel")))

	// Act
	_, err := d.WriteBatch(ctx(), "test-producer", WriteInteractive, batch(unowned), nil)

	// Assert
	if !errors.Is(err, ErrInvalid) || RefusalSite(err) != SiteFragmentOwnerUnknown {
		t.Fatalf("err = %v at site %q, want %q", err, RefusalSite(err), SiteFragmentOwnerUnknown)
	}
	if len(h.lines) != 1 {
		t.Fatalf("lines = %d, want only the start", len(h.lines))
	}
}

// ---- where a fragment lies ----

func TestAFragmentIsPlacedByWhereItBegins(t *testing.T) {
	const start = "né" // three bytes of two characters
	tests := []struct {
		name      string
		rows      []*storev1.StoreEntry
		fragment  any
		wantText  string
		delivered bool
		misplaced string
	}{
		{name: "at the end of the text", rows: []*storev1.StoreEntry{blockEntry("s", responseBlock.start(start))},
			fragment: responseBlock.fragment(3, "e"), wantText: "née", delivered: true},
		{name: "wholly inside the text", rows: []*storev1.StoreEntry{blockEntry("s", responseBlock.start(start))},
			fragment: responseBlock.fragment(0, "né"), wantText: start},
		{name: "empty, inside the text", rows: []*storev1.StoreEntry{blockEntry("s", responseBlock.start(start))},
			fragment: responseBlock.fragment(1, ""), wantText: start},
		{name: "past the end", rows: []*storev1.StoreEntry{blockEntry("s", responseBlock.start(start))},
			fragment: responseBlock.fragment(4, "e"), wantText: start, misplaced: "bytes 4 to 5 of the block, and the text held is 3 bytes long"},
		{name: "across the end", rows: []*storev1.StoreEntry{blockEntry("s", responseBlock.start(start))},
			fragment: responseBlock.fragment(1, "ée"), wantText: start, misplaced: "bytes 1 to 4 of the block, and the text held is 3 bytes long"},
		{name: "at a byte no text reaches", rows: []*storev1.StoreEntry{blockEntry("s", responseBlock.start(start))},
			fragment: responseBlock.fragment(1<<63, "e"), wantText: start, misplaced: "the text held is 3 bytes long"},
		{name: "in a block with no row", fragment: responseBlock.fragment(0, "né"), misplaced: "no row stands under the block's key"},
		{name: "in a block whose row says no position",
			rows:     []*storev1.StoreEntry{blockEntry("s", responseBlock.start("")), blockEntry("u", responseBlock.unplaced("né"))},
			fragment: responseBlock.fragment(3, "e"), misplaced: "holds a fragment that states no position"},
		{name: "in a closed block", rows: []*storev1.StoreEntry{blockEntry("s", responseBlock.start("")), blockEntry("c", responseBlock.closed("né"))},
			fragment: responseBlock.fragment(3, "e")},
		{name: "in a block the file plane closed", rows: []*storev1.StoreEntry{blockEntry("s", responseBlock.start("")), onFilePlane(blockEntry("c", responseBlock.closed("né")))},
			fragment: responseBlock.fragment(3, "e")},
		{name: "a withheld estimate in a block with no row", fragment: withheldEstimate(40), misplaced: "no row stands under the block's key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, s := newStore(t)
			h := collect(d)
			for _, row := range tt.rows {
				writeOK(t, d, row)
			}
			before := len(h.lines)

			// Act
			result := writeOK(t, d, blockEntry("f-1", tt.fragment))

			// Assert
			delivered := 0
			if tt.delivered {
				delivered = 1
			}
			if result.Delivered != delivered || len(h.lines)-before != delivered {
				t.Fatalf("delivered %d and handed out %d lines, want %d", result.Delivered, len(h.lines)-before, delivered)
			}
			if text, _ := heldText(d, blockKey); text != tt.wantText {
				t.Fatalf("held text = %q, want %q", text, tt.wantText)
			}
			if tt.misplaced == "" {
				if len(result.Misplaced) != 0 {
					t.Fatalf("misplaced = %+v, want none", result.Misplaced)
				}
				return
			}
			if len(result.Misplaced) != 1 || result.Misplaced[0].ActivityID != blockID || !strings.Contains(result.Misplaced[0].Detail, tt.misplaced) {
				t.Fatalf("misplaced = %+v, want %s saying %q", result.Misplaced, blockID, tt.misplaced)
			}
			s.assertLogged(t, "warn", "a fragment does not follow its block's text")
		})
	}
}

func TestAFragmentNamingAnotherBookIsSkipped(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	h := collect(d)
	writeOK(t, d, blockEntry("s", responseBlock.start("")))
	moved := pageEntry("f-1", blockKey, "agent-2", frameItem(activityFrame("agent-2", blockID, responseBlock.fragment(0, "Hel"))))

	// Act
	result := writeOK(t, d, moved)

	// Assert
	want := []SkippedEntry{{UpsertKey: blockKey, FromBook: blockBook, ToBook: "agent-2"}}
	if !reflect.DeepEqual(result.Skipped, want) || len(h.lines) != 1 {
		t.Fatalf("skipped = %+v with %d lines, want %+v and only the start", result.Skipped, len(h.lines), want)
	}
}

func TestABlockIsNamedMisplacedOnceInAnAnswer(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	writeOK(t, d, blockEntry("s", responseBlock.start("")))

	// Act
	result := writeOK(t, d, blockEntry("f-1", responseBlock.fragment(5, "a")), blockEntry("f-2", responseBlock.fragment(6, "b")))

	// Assert
	if answer := result.Answer().GetMisplaced(); len(answer) != 1 || answer[0].GetActivity().GetValue() != blockID || answer[0].GetDetail() == "" {
		t.Fatalf("answer = %+v, want the block named once with the store's account", answer)
	}
}

// ---- a batch that mixes fragments with rows ----

func TestABatchOfFragmentsAndRowsKeepsItsOrder(t *testing.T) {
	other := pageEntry("o", "u-other", blockBook, promptItem(blockBook))
	tests := []struct {
		name    string
		entries []*storev1.StoreEntry
		// want is each line's kind in the order they are handed out.
		want       []blockSays
		wantHeld   string
		heldAtAll  bool
		wantReader blockReader
	}{
		{name: "a start, its fragments, and a row after",
			entries:    []*storev1.StoreEntry{blockEntry("s", responseBlock.start("")), blockEntry("f-1", responseBlock.fragment(0, "Hel")), blockEntry("f-2", responseBlock.fragment(3, "lo")), other},
			want:       []blockSays{saysStart, saysFragment, saysFragment, -1},
			wantHeld:   "Hello",
			heldAtAll:  true,
			wantReader: blockReader{text: "Hello", drawn: 3}},
		{name: "a fragment before its block closes",
			entries:    []*storev1.StoreEntry{blockEntry("s", responseBlock.start("")), blockEntry("f-1", responseBlock.fragment(0, "Hel")), blockEntry("c", responseBlock.closed("Hello"))},
			want:       []blockSays{saysStart, saysFragment, saysClosed},
			wantReader: blockReader{text: "Hello", closed: true, drawn: 3}},
		{name: "a fragment after its block closed",
			entries:    []*storev1.StoreEntry{blockEntry("s", responseBlock.start("")), blockEntry("c", responseBlock.closed("Hel")), blockEntry("f-1", responseBlock.fragment(0, "Hel"))},
			want:       []blockSays{saysStart, saysClosed},
			wantReader: blockReader{text: "Hel", closed: true, drawn: 2}},
		{name: "a start with the whole text, ahead of a fragment it holds",
			entries:    []*storev1.StoreEntry{blockEntry("s", responseBlock.start("Hello")), blockEntry("f-1", responseBlock.fragment(3, "lo")), blockEntry("f-2", responseBlock.fragment(5, "!"))},
			want:       []blockSays{saysStart, saysFragment},
			wantHeld:   "Hello!",
			heldAtAll:  true,
			wantReader: blockReader{text: "Hello!", drawn: 2}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			h := collect(d)

			// Act
			writeNumbered(t, d, "writer-1", 1, tt.entries...)

			// Assert
			var said []blockSays
			var reader blockReader
			for _, line := range h.lines {
				frame, ok := lineBlockFrame(line.Line.GetLine())
				if !ok {
					frame.says = -1
				}
				said = append(said, frame.says)
				reader.read(line.Line)
			}
			if !reflect.DeepEqual(said, tt.want) || reader != tt.wantReader {
				t.Fatalf("handed out %v and a reader has %+v, want %v and %+v", said, reader, tt.want, tt.wantReader)
			}
			if text, held := heldText(d, blockKey); text != tt.wantHeld || held != tt.heldAtAll {
				t.Fatalf("held = %q (%v), want %q (%v)", text, held, tt.wantHeld, tt.heldAtAll)
			}
		})
	}
}

func TestAFragmentOfAHeldBlockBesideARowFollowsTheHeldText(t *testing.T) {
	// Arrange: the block's text is in memory and not in its row.
	d, _ := newStore(t)
	h := collect(d)
	writeOK(t, d, blockEntry("s", responseBlock.start("")))
	writeOK(t, d, blockEntry("f-1", responseBlock.fragment(0, "Hel")))

	// Act
	result := writeOK(t, d, blockEntry("f-2", responseBlock.fragment(3, "lo")), pageEntry("o", "u-other", blockBook, promptItem(blockBook)))

	// Assert
	if text, _ := heldText(d, blockKey); text != "Hello" || result.Delivered != 1 || result.Written != 1 || len(h.lines) != 4 {
		t.Fatalf("held %q, result %+v, %d lines; want the text continued beside the row", text, result, len(h.lines))
	}
}

func TestARolledBackBatchLeavesNothingOfItsFragments(t *testing.T) {
	// Arrange: the batch's last entry would change a row's kind, which refuses
	// the batch whole after its fragment was judged.
	d, _ := newStore(t)
	h := collect(d)
	writeOK(t, d, blockEntry("s", responseBlock.start("")), pageEntry("o", "u-other", blockBook, promptItem(blockBook)))
	before := len(h.lines)
	changesKind := bashEntry("x", "u-other", "run-1", bashStart())

	// Act
	_, err := d.WriteNumberedBatch(ctx(), "test-producer", writerNamed("writer-1", 1), batch(blockEntry("f-1", responseBlock.fragment(0, "Hel")), changesKind), nil)

	// Assert
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want the batch refused", err)
	}
	if text, _ := heldText(d, blockKey); text != "" || len(h.lines) != before {
		t.Fatalf("held %q and %d new lines, want nothing of the batch", text, len(h.lines)-before)
	}
	if again := writeNumbered(t, d, "writer-1", 1, blockEntry("f-1", responseBlock.fragment(0, "Hel"))); again.Resent || again.Delivered != 1 {
		t.Fatalf("the same number again = %+v, want it applied, since it never was", again)
	}
}

func TestALaterFailureOfABulkBatchLeavesItsCommittedLinesHandedOut(t *testing.T) {
	// Arrange: one row a transaction, and a second row that cannot be written.
	s, log := newSink(t)
	d := memoryStore(t, log, Options{Now: func() int64 { return testNow }, BulkChunkRows: 1})
	h := collect(d)
	writeOK(t, d, pageEntry("o", "u-other", blockBook, promptItem(blockBook)))
	changesKind := bashEntry("x", "u-other", "run-1", bashStart())

	// Act
	_, err := d.WriteBatch(ctx(), "test-producer", WriteBulk, batch(blockEntry("s", responseBlock.start("")), changesKind), nil)

	// Assert
	if err == nil {
		t.Fatalf("WriteBatch succeeded, want the second transaction refused; log:\n%s", s.file.String())
	}
	if len(h.lines) != 2 || h.lines[1].key != blockKey {
		t.Fatalf("lines = %+v, want the leading transaction's start handed out", h.lines)
	}
}

// ---- a resend delivers once ----

func TestAResentBatchOfFragmentsIsAnsweredByItsNumber(t *testing.T) {
	// Arrange: one fragment that is delivered, and one that is misplaced.
	d, s := newStore(t)
	h := collect(d)
	writeNumbered(t, d, "writer-1", 1, blockEntry("s", responseBlock.start("")))
	entries := []*storev1.StoreEntry{blockEntry("f-1", responseBlock.fragment(0, "Hel")), blockEntry("f-2", responseBlock.fragment(9, "x"))}
	first := writeNumbered(t, d, "writer-1", 2, entries...)
	lines := len(h.lines)

	// Act
	again := writeNumbered(t, d, "writer-1", 2, entries...)

	// Assert
	if !again.Resent || len(h.lines) != lines || !proto.Equal(again.Answer(), first.Answer()) || len(first.Misplaced) != 1 {
		t.Fatalf("resend = %+v with %d new lines, want the first answer %+v and none", again, len(h.lines)-lines, first)
	}
	s.assertLogged(t, "info", "batch 2 of writer writer-1 is not above its highest committed batch 2")
}

func TestABatchBelowOneThatCommittedNothingAppliesNothing(t *testing.T) {
	tests := []struct {
		name string
		late *storev1.StoreEntry
	}{
		{"a batch of fragments", blockEntry("f-late", responseBlock.fragment(3, "lo"))},
		// Its number is known in memory alone, and it needs the write slot.
		{"a batch with a row", pageEntry("o", "u-other", blockBook, promptItem(blockBook))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: batch 2 never arrived, and 3 committed nothing.
			d, _ := newStore(t)
			h := collect(d)
			writeNumbered(t, d, "writer-1", 1, blockEntry("s", responseBlock.start("")))
			writeNumbered(t, d, "writer-1", 3, blockEntry("f-1", responseBlock.fragment(0, "Hel")))
			lines := len(h.lines)

			// Act
			late := writeNumbered(t, d, "writer-1", 2, tt.late)

			// Assert
			if !late.Resent || len(h.lines) != lines || highestBatch(t, d, "writer-1") != 1 {
				t.Fatalf("late batch = %+v, %d new lines, committed batch %d; want nothing applied", late, len(h.lines)-lines, highestBatch(t, d, "writer-1"))
			}
		})
	}
}

// TestAWriterTheStoreHasNotSeenSinceItCameUpIsReadFromItsRow: the committed
// number answers for a store that has just started, and a fragment batch above
// it is applied.
func TestAWriterTheStoreHasNotSeenSinceItCameUpIsReadFromItsRow(t *testing.T) {
	tests := []struct {
		name       string
		number     uint64
		wantResent bool
	}{
		{"at its committed number", 4, true},
		{"above it", 5, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			writeNumbered(t, d, "writer-1", 4, blockEntry("s", responseBlock.start("")))
			forgetMemory(d)

			// Act
			result := writeNumbered(t, d, "writer-1", tt.number, blockEntry("f-1", responseBlock.fragment(0, "Hel")))

			// Assert
			if result.Resent != tt.wantResent {
				t.Fatalf("result = %+v, want resent = %v", result, tt.wantResent)
			}
		})
	}
}

// forgetMemory leaves a store as one that crashed and came back: the database,
// and nothing of what was held.
func forgetMemory(d *DB) {
	sink := d.open.sink
	d.open = newOpenBlocks()
	d.open.sink = sink
}

func TestAfterACrashAFragmentTheRowDoesNotReachIsAskedForWhole(t *testing.T) {
	// Arrange: the text was in memory alone.
	d, _ := newStore(t)
	h := collect(d)
	writeOK(t, d, blockEntry("s", responseBlock.start("")))
	writeOK(t, d, blockEntry("f-1", responseBlock.fragment(0, "Hel")))
	forgetMemory(d)

	// Act: the next fragment, then the start the shim answers with, then the
	// fragments it had already queued.
	next := writeOK(t, d, blockEntry("f-2", responseBlock.fragment(3, "lo")))
	writeOK(t, d, blockEntry("s-whole", responseBlock.start("Hello, w")))
	writeOK(t, d, blockEntry("f-3", responseBlock.fragment(5, ", w")), blockEntry("f-4", responseBlock.fragment(8, "orld")))

	// Assert
	if len(next.Misplaced) != 1 {
		t.Fatalf("misplaced = %+v, want the block named", next.Misplaced)
	}
	var reader blockReader
	for _, line := range h.lines {
		reader.read(line.Line)
	}
	if reader.text != "Hello, world" || reader.gaps != 0 {
		t.Fatalf("a reader has %+v, want the whole text and no gap", reader)
	}
}

// ---- starts ----

func TestAStartFitsTheRowItLandsOn(t *testing.T) {
	for _, kind := range blockKinds {
		tests := []struct {
			name     string
			rows     []any
			start    string
			wantRow  string
			wantHeld string
		}{
			{"a start with text over an empty one", []any{kind.start("")}, "Hel", "Hel", "Hel"},
			{"a start that says less than the row", []any{kind.start("Hello")}, "Hel", "Hello", "Hello"},
			{"an empty start over one with text", []any{kind.start("Hello")}, "", "Hello", "Hello"},
			{"a start that says less than the memory", []any{kind.start(""), kind.fragment(0, "Hello")}, "Hel", "Hel", "Hello"},
			{"a start over a fragment that states no position", []any{kind.unplaced("lo")}, "Hello", "Hello", "Hello"},
		}
		for _, tt := range tests {
			t.Run(kind.name+"/"+tt.name, func(t *testing.T) {
				// Arrange
				d, _ := newStore(t)
				h := collect(d)
				for i, row := range tt.rows {
					writeOK(t, d, blockEntry("r-"+string(rune('a'+i)), row))
				}
				before := len(h.lines)

				// Act
				writeOK(t, d, blockEntry("s-again", kind.start(tt.start)))

				// Assert
				if got := rowText(t, d, blockKey); got != tt.wantRow {
					t.Fatalf("row text = %q, want %q", got, tt.wantRow)
				}
				if got, _ := heldText(d, blockKey); got != tt.wantHeld {
					t.Fatalf("held text = %q, want %q", got, tt.wantHeld)
				}
				if len(h.lines) != before+1 {
					t.Fatalf("%d lines handed out, want the start", len(h.lines)-before)
				}
			})
		}
	}
}

func TestAStartWithTextDoesNothingToAClosedBlock(t *testing.T) {
	for _, plane := range []struct {
		name  string
		close func(*storev1.StoreEntry) *storev1.StoreEntry
	}{
		{"closed by the stream plane", func(e *storev1.StoreEntry) *storev1.StoreEntry { return e }},
		{"closed by the file plane", onFilePlane},
	} {
		t.Run(plane.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			h := collect(d)
			writeOK(t, d, blockEntry("s", responseBlock.start("")))
			writeOK(t, d, plane.close(blockEntry("c", responseBlock.closed("Hello"))))
			before, seq := len(h.lines), highestWriteSeq(t, d)

			// Act
			result := writeOK(t, d, blockEntry("s-whole", responseBlock.start("Hello")))

			// Assert
			if result.Absorbed != 1 || result.Written != 0 || len(h.lines) != before || highestWriteSeq(t, d) != seq {
				t.Fatalf("result = %+v with %d new lines, want nothing done", result, len(h.lines)-before)
			}
			if _, held := heldText(d, blockKey); held {
				t.Fatal("the closed block is held as open")
			}
		})
	}
}

func TestAStartBesideFragmentsPastItFollowsTheLongerHeldText(t *testing.T) {
	// Arrange: memory holds more than the start about to be written says.
	d, _ := newStore(t)
	writeOK(t, d, blockEntry("s", responseBlock.start("")))
	writeOK(t, d, blockEntry("f-1", responseBlock.fragment(0, "Hello")))

	// Act
	result := writeOK(t, d, blockEntry("s-again", responseBlock.start("Hel")), blockEntry("f-2", responseBlock.fragment(5, "!")))

	// Assert
	if text, _ := heldText(d, blockKey); text != "Hello!" || result.Delivered != 1 || len(result.Misplaced) != 0 {
		t.Fatalf("held %q, result %+v; want the fragment placed after the held text", text, result)
	}
}

// ---- nothing is held of a closed block ----

func TestWhateverEndsABlockLetsGoOfItsText(t *testing.T) {
	tests := []struct {
		name string
		end  func(t *testing.T, d *DB)
	}{
		{"its closing frame", func(t *testing.T, d *DB) { writeOK(t, d, blockEntry("c", responseBlock.closed("Hello"))) }},
		{"the file plane's closing frame", func(t *testing.T, d *DB) { writeOK(t, d, onFilePlane(blockEntry("c", responseBlock.closed("Hello")))) }},
		{"its failure", func(t *testing.T, d *DB) {
			writeOK(t, d, blockEntry("c", &conversationv1.AgentResponse{Result: &conversationv1.AgentResponse_Failure{Failure: &conversationv1.AgentResponseFailure{}}}))
		}},
		{"a retirement of its row", func(_ *testing.T, d *DB) {
			d.handOut(ctx(), "sidecar", nil, &WriteResult{Lines: []LineWritten{{AgentID: blockBook, Retired: true, key: blockKey}}}, true)
		}},
		{"a fragment that states no position", func(t *testing.T, d *DB) { writeOK(t, d, blockEntry("u", responseBlock.unplaced("lo"))) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			writeOK(t, d, blockEntry("s", responseBlock.start("")))
			writeOK(t, d, blockEntry("f-1", responseBlock.fragment(0, "Hel")))

			// Act
			tt.end(t, d)

			// Assert
			if len(d.open.blocks) != 0 || d.open.bytes != 0 {
				t.Fatalf("still held: %d blocks, %d bytes", len(d.open.blocks), d.open.bytes)
			}
		})
	}
}

func TestTheHeldBytesFollowEveryChange(t *testing.T) {
	// Arrange
	d, _ := newStore(t)

	// Act and Assert, one change at a time.
	for _, step := range []struct {
		name  string
		write any
		want  int64
	}{
		{"a start", responseBlock.start("né"), 3},
		{"a fragment", responseBlock.fragment(3, "e"), 4},
		{"a longer start", responseBlock.start("née!"), 5},
		{"a shorter start", responseBlock.start("n"), 5},
		{"the close", responseBlock.closed("née!"), 0},
	} {
		writeOK(t, d, blockEntry(step.name, step.write))
		if d.open.bytes != step.want {
			t.Fatalf("after %s the held bytes are %d, want %d", step.name, d.open.bytes, step.want)
		}
	}
}

// ---- pages ----

func TestAPageServesTheHeldTextOfAnOpenBlock(t *testing.T) {
	newest := func(t *testing.T, d *DB) []*storev1.StoreLineAt { return openPage(t, d).Page.GetLines() }
	before := func(t *testing.T, d *DB) []*storev1.StoreLineAt {
		last := writeOK(t, d, pageEntry("o", "u-other", blockBook, promptItem(blockBook)))
		page, err := d.ReadPage(ctx(), blockBook, last.Lines[0].Line.GetAt())
		if err != nil {
			t.Fatalf("ReadPage: %v", err)
		}
		return page.GetLines()
	}
	through := func(t *testing.T, d *DB) []*storev1.StoreLineAt {
		page, err := d.ReadPageThrough(ctx(), blockBook, testNow)
		if err != nil {
			t.Fatalf("ReadPageThrough: %v", err)
		}
		return page.GetLines()
	}
	readOnly := func(t *testing.T, d *DB) []*storev1.StoreLineAt {
		page, err := d.ReadOnly().NewestPage(ctx(), blockBook, true)
		if err != nil {
			t.Fatalf("NewestPage: %v", err)
		}
		return page.GetLines()
	}
	for _, tt := range []struct {
		name string
		read func(*testing.T, *DB) []*storev1.StoreLineAt
	}{{"the opening page", newest}, {"an older page", before}, {"a page through an instant", through}, {"the read-only face", readOnly}} {
		for _, kind := range blockKinds {
			t.Run(tt.name+"/"+kind.name, func(t *testing.T) {
				// Arrange
				d, _ := newStore(t)
				writeOK(t, d, blockEntry("s", kind.start("")))
				writeOK(t, d, blockEntry("f-1", kind.fragment(0, "Hello")))

				// Act
				lines := tt.read(t, d)

				// Assert
				var reader blockReader
				for _, line := range lines {
					reader.read(line)
				}
				if reader.text != "Hello" || reader.drawn != 1 {
					t.Fatalf("a reader has %+v, want the start with the text so far", reader)
				}
			})
		}
	}
}

func TestAPageKeepsTheRowsTextWhenItSaysMore(t *testing.T) {
	// Arrange: an overlay copied before the row was written further.
	line := lineAt(7, blockEntry("s", responseBlock.start("Hello")).GetAgentUpdate().GetServeableFrame(), nil, servedPlace{})

	// Act
	openTexts{7: []byte("Hel")}.overlay(7, line)

	// Assert
	if frame, _ := lineBlockFrame(line.GetLine()); frame.text != "Hello" {
		t.Fatalf("text = %q, want the row's", frame.text)
	}
}

// ---- the handoff from page to live ----

func TestAWatchOpenedMidBlockIsGivenTheTextThenTheFragmentsAfterIt(t *testing.T) {
	for _, kind := range blockKinds {
		t.Run(kind.name, func(t *testing.T) {
			// Arrange: a daemon that comes up in the middle of a block, with no
			// page of its own.
			d, _ := newStore(t)
			h := collect(d)
			writeOK(t, d, blockEntry("s", kind.start("")))
			writeOK(t, d, blockEntry("f-1", kind.fragment(0, "Hel")))
			tail, err := d.OpenPage(ctx(), blockBook, TailOnly())
			if err != nil {
				t.Fatalf("OpenPage: %v", err)
			}

			// Act
			w := h.open(t, tail.PinSeq)
			writeOK(t, d, blockEntry("f-2", kind.fragment(3, "lo")))
			writeOK(t, d, blockEntry("c", kind.closed("Hello!")))

			// Assert
			if len(w.handoff.Lines) != 1 || !w.handoff.Lines[0].Unstored || w.handoff.Replayed != 0 {
				t.Fatalf("handoff = %+v, want the open block's start alone", w.handoff)
			}
			if got := w.reads(tail.Page); got != (blockReader{text: "Hello!", closed: true, drawn: 3}) {
				t.Fatalf("a reader has %+v, want every piece once", got)
			}
		})
	}
}

func TestAWatchIsNotGivenABlockWithNoText(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	h := collect(d)
	writeOK(t, d, blockEntry("s", responseBlock.start("")))

	// Act
	w := h.open(t, highestWriteSeqUnsigned(t, d))

	// Assert
	if len(w.handoff.Lines) != 0 {
		t.Fatalf("handoff = %+v, want nothing: the page already says the block is open", w.handoff.Lines)
	}
}

func TestAWatchIsNotGivenAnotherBooksOpenBlock(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	h := collect(d)
	writeOK(t, d, pageEntry("s", blockKey, "agent-2", frameItem(activityFrame("agent-2", blockID, responseBlock.start("Hel")))))

	// Act
	w := h.open(t, highestWriteSeqUnsigned(t, d))

	// Assert
	if len(w.handoff.Lines) != 0 {
		t.Fatalf("handoff = %+v, want nothing of agent-2's book", w.handoff.Lines)
	}
}

// TestAWatchOfAWithheldBlockAnOlderStoreWroteGoesOn: that store kept each token
// estimate as the block's row, so the row of a block open across the upgrade is no
// start.
func TestAWatchOfAWithheldBlockAnOlderStoreWroteGoesOn(t *testing.T) {
	// Arrange: the row is an estimate, and the next one took the block back.
	d, _ := newStore(t)
	h := collect(d)
	writeOK(t, d, blockEntry("s", thinkingBlock.start("")))
	row, err := proto.Marshal(blockEntry("e-0", withheldEstimate(20)))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	setFrame(t, d, blockKey, row)
	forgetMemory(d)
	writeOK(t, d, blockEntry("e-1", withheldEstimate(40)))

	// Act
	w := h.open(t, highestWriteSeqUnsigned(t, d))
	writeOK(t, d, blockEntry("e-2", withheldEstimate(60)))
	writeOK(t, d, blockEntry("c", thinkingBlock.closed("")))

	// Assert
	if len(w.handoff.Lines) != 0 {
		t.Fatalf("handoff = %+v, want nothing before the live lines", w.handoff.Lines)
	}
	if served := w.served(); len(served) != 2 {
		t.Fatalf("served = %+v, want the estimate and the closing frame", served)
	}
}

func TestAStartsTextIsSetOnAStartAlone(t *testing.T) {
	// Arrange
	defer func() {
		// Assert
		if got := fmt.Sprint(recover()); !strings.Contains(got, "a line that holds no start") {
			t.Fatalf("panicked with %q, want the line named as no start", got)
		}
	}()

	// Act
	setStartText(blockEntry("e", withheldEstimate(20)).GetAgentUpdate().GetServeableFrame(), "text")
}

func highestWriteSeqUnsigned(t *testing.T, d *DB) uint64 { return uint64(highestWriteSeq(t, d)) }

// The window after a commit has reached the database and before its lines are
// handed out: the row is closed, and the memory still holds the block as open.
// Each test acts inside it, held there by the store's own seam.

func TestAWatchOpenedBetweenACommitAndItsHandOutNeverReopensTheBlock(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	h := collect(d)
	writeOK(t, d, blockEntry("s", responseBlock.start("")))
	writeOK(t, d, blockEntry("f-1", responseBlock.fragment(0, "Hel")))
	page := openPage(t, d)
	var w *bookWatch
	d.transactionCommitted = func(WriteClass) {
		if _, held := heldText(d, blockKey); !held {
			t.Error("the block was let go of before the hand-out, so this is not the window")
		}
		w = h.open(t, page.PinSeq)
	}

	// Act
	writeOK(t, d, blockEntry("c", responseBlock.closed("Hello")))

	// Assert: the replay holds the closing frame, the open text is not served,
	// and the hand-out that follows does not send the frame a second time.
	if len(w.handoff.Lines) != 1 || w.handoff.Lines[0].Unstored {
		t.Fatalf("handoff = %+v, want the closing frame alone", w.handoff.Lines)
	}
	if len(w.live) != 1 {
		t.Fatalf("live = %+v, want the commit handed out to the watch that joined before it", w.live)
	}
	if got := w.reads(page.Page); got != (blockReader{text: "Hello", closed: true, drawn: 2}) {
		t.Fatalf("a reader has %+v, want the closed block once", got)
	}
}

// TestAPageThatShowsACloseIsNotSentTheFragmentsBesideIt: one batch carries a block's
// fragments and its close, and nobody held the block before it.
func TestAPageThatShowsACloseIsNotSentTheFragmentsBesideIt(t *testing.T) {
	tests := []struct {
		name string
		// before is written, and then the store forgets what it held.
		before *storev1.StoreEntry
		batch  []*storev1.StoreEntry
	}{
		{"the batch opened it too", nil,
			[]*storev1.StoreEntry{blockEntry("s", responseBlock.start("")), blockEntry("f-1", responseBlock.fragment(0, "Hel")), blockEntry("c", responseBlock.closed("Hello"))}},
		{"the batch took it back", blockEntry("s", responseBlock.start("Hel")),
			[]*storev1.StoreEntry{blockEntry("f-1", responseBlock.fragment(3, "l")), blockEntry("c", responseBlock.closed("Hello"))}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a page and its watch are opened in the window after the
			// commit, and a watch from before the batch stands beside it.
			d, _ := newStore(t)
			h := collect(d)
			if tt.before != nil {
				writeOK(t, d, tt.before)
				forgetMemory(d)
			}
			standing := h.open(t, 0)
			var w *bookWatch
			d.transactionCommitted = func(WriteClass) { w = h.open(t, openPage(t, d).PinSeq) }

			// Act
			writeOK(t, d, tt.batch...)

			// Assert
			if served := w.served(); len(served) != 0 {
				t.Fatalf("served %+v, want nothing after a page that shows the close", served)
			}
			unstored := 0
			for _, line := range standing.served() {
				if line.Unstored {
					unstored++
				}
			}
			if unstored == 0 {
				t.Fatal("the standing watch was not sent the fragment beside the close")
			}
		})
	}
}

// TestAnUnstoredLineNamesTheWriteThatEndsItsOwnBlock: it is refused to a reader
// that holds that write, and to no other.
func TestAnUnstoredLineNamesTheWriteThatEndsItsOwnBlock(t *testing.T) {
	fragment := LineWritten{key: "a", WriteSeq: 1, Unstored: true}
	tests := []struct {
		name  string
		lines []LineWritten
		want  uint64
	}{
		{"a closing frame", []LineWritten{fragment, {key: "a", WriteSeq: 5}}, 5},
		{"a retirement", []LineWritten{fragment, {key: "a", WriteSeq: 5, Retired: true}}, 5},
		{"another block's close", []LineWritten{fragment, {key: "b", WriteSeq: 5}}, 0},
		{"its own close after another's", []LineWritten{fragment, {key: "b", WriteSeq: 5}, {key: "a", WriteSeq: 6}}, 6},
		{"a start", []LineWritten{fragment, {key: "a", WriteSeq: 5, opens: &openBlock{}}}, 0},
		{"a close before it", []LineWritten{{key: "a", WriteSeq: 5}, fragment}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			lines := append([]LineWritten(nil), tt.lines...)

			// Act
			nameEndings(lines)

			// Assert
			for _, line := range lines {
				if line.Unstored && line.endedBy != tt.want {
					t.Fatalf("endedBy = %d, want %d", line.endedBy, tt.want)
				}
			}
		})
	}
}

// TestAPanickingHandOutGivesTheMutexBack: the store goes on after a handler died
// inside a hand-out.
func TestAPanickingHandOutGivesTheMutexBack(t *testing.T) {
	tests := []struct {
		name  string
		entry *storev1.StoreEntry
	}{
		{"of a committed transaction", blockEntry("s-2", responseBlock.start("Hello"))},
		{"of a batch of fragments alone", blockEntry("f-1", responseBlock.fragment(0, "Hel"))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			writeOK(t, d, blockEntry("s", responseBlock.start("")))
			d.OnDelivery(func(context.Context, Delivery) func() { panic("the sink") })

			// Act
			func() {
				defer func() {
					if got := recover(); got != "the sink" {
						t.Fatalf("recovered %v, want the sink's panic", got)
					}
				}()
				d.WriteBatch(ctx(), "test-producer", WriteInteractive, batch(tt.entry), nil) //nolint:errcheck // it panics
			}()

			// Assert
			if !d.open.mu.TryLock() {
				t.Fatal("the mutex is still locked")
			}
			d.open.mu.Unlock()
			if d.writes.held {
				t.Fatal("the write slot is still held")
			}
		})
	}
}

func TestAPageOpenedBetweenACommitAndItsHandOutShowsTheClosedBlock(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	h := collect(d)
	writeOK(t, d, blockEntry("s", responseBlock.start("")))
	writeOK(t, d, blockEntry("f-1", responseBlock.fragment(0, "Hel")))
	var page OpenedPage
	d.transactionCommitted = func(WriteClass) { page = openPage(t, d) }

	// Act
	writeOK(t, d, blockEntry("c", responseBlock.closed("Hello")))
	w := h.open(t, page.PinSeq)

	// Assert
	if got := w.reads(page.Page); got != (blockReader{text: "Hello", closed: true, drawn: 1}) {
		t.Fatalf("a reader has %+v, want the page's closed block and nothing after it", got)
	}
}

// TestAPageAndAWatchBothOpenedInTheWindowShowTheClosedBlock: the page pins the
// closing write, so the watch's replay does not hold it and only the row says
// the block is closed.
func TestAPageAndAWatchBothOpenedInTheWindowShowTheClosedBlock(t *testing.T) {
	for _, tt := range []struct {
		name  string
		write any
	}{
		{"with text held", responseBlock.fragment(0, "Hel")},
		{"with none", responseBlock.start("")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			h := collect(d)
			writeOK(t, d, blockEntry("s", responseBlock.start("")))
			writeOK(t, d, blockEntry("f-1", tt.write))
			var page OpenedPage
			var w *bookWatch
			d.transactionCommitted = func(WriteClass) {
				page = openPage(t, d)
				w = h.open(t, page.PinSeq)
				// A fragment that comes late, while the memory holds the block.
				if _, err := d.WriteBatch(ctx(), "test-producer", WriteInteractive, batch(blockEntry("f-late", responseBlock.fragment(uint64(len(d.open.blocks[blockKey].text)), "lo"))), nil); err != nil {
					t.Errorf("late fragment: %v", err)
				}
			}

			// Act
			writeOK(t, d, onFilePlane(blockEntry("c", responseBlock.closed("Hello"))))

			// Assert
			if len(w.handoff.Lines) != 0 {
				t.Fatalf("handoff = %+v, want nothing: the page is closed already", w.handoff.Lines)
			}
			if got := w.reads(page.Page); got != (blockReader{text: "Hello", closed: true, drawn: 1}) {
				t.Fatalf("a reader has %+v, want the page's closed block and nothing after it", got)
			}
		})
	}
}

func TestAWatchWhoseSnapshotIsJustBeforeACommitIsHandedItLive(t *testing.T) {
	// Arrange: the watch joined and read its replay, and only then the closing
	// frame commits.
	d, _ := newStore(t)
	h := collect(d)
	writeOK(t, d, blockEntry("s", responseBlock.start("")))
	writeOK(t, d, blockEntry("f-1", responseBlock.fragment(0, "Hel")))
	page := openPage(t, d)
	w := h.open(t, page.PinSeq)
	inWindow := -1
	d.transactionCommitted = func(WriteClass) { inWindow = len(w.live) }

	// Act
	writeOK(t, d, blockEntry("c", responseBlock.closed("Hello")))

	// Assert
	if inWindow != 0 {
		t.Fatalf("the watch had %d live lines inside the window, want none before the hand-out", inWindow)
	}
	if got := w.reads(page.Page); got != (blockReader{text: "Hello", closed: true, drawn: 3}) {
		t.Fatalf("a reader has %+v, want the open text and then the closing frame", got)
	}
}

func TestAWatchOpenedAfterAStartCommittedAndBeforeItsHandOutLosesNoFragment(t *testing.T) {
	// Arrange: the start of a block the memory does not hold yet.
	d, _ := newStore(t)
	h := collect(d)
	var w *bookWatch
	d.transactionCommitted = func(WriteClass) { w = h.open(t, 0) }

	// Act
	writeOK(t, d, blockEntry("s", responseBlock.start("")))
	d.transactionCommitted = nil
	writeOK(t, d, blockEntry("f-1", responseBlock.fragment(0, "Hel")))

	// Assert: the start comes once, from the replay, and the fragment after it.
	if got := w.reads(nil); got != (blockReader{text: "Hel", drawn: 2}) {
		t.Fatalf("a reader has %+v, want the start once and its fragment", got)
	}
}

func TestAHandoffAdmitsWhatTheReplayDidNotSay(t *testing.T) {
	at := func(position int64, seq uint64, item any, unstored bool) LineWritten {
		return LineWritten{Line: lineAt(position, blockEntry("w", item).GetAgentUpdate().GetServeableFrame(), nil, servedPlace{}), WriteSeq: seq, Unstored: unstored}
	}
	closing := at(1, 8, responseBlock.closed("Hello"), false)
	retired := at(1, 8, responseBlock.closed("Hello"), false)
	retired.Retired = true
	fragment := at(1, 5, responseBlock.fragment(3, "lo"), true)
	tests := []struct {
		name   string
		replay []LineWritten
		live   []LineWritten
		want   []bool
	}{
		{"a write at the replay's newest", []LineWritten{closing}, []LineWritten{at(2, 8, responseBlock.start(""), false)}, []bool{false}},
		{"a write above it", []LineWritten{closing}, []LineWritten{at(2, 9, responseBlock.start(""), false)}, []bool{true}},
		{"a write at the pin", nil, []LineWritten{at(2, 4, responseBlock.start(""), false)}, []bool{false}},
		{"a fragment whose row is below the pin", nil, []LineWritten{at(1, 2, responseBlock.fragment(3, "lo"), true)}, []bool{true}},
		{"a fragment of a block the replay closes", []LineWritten{closing}, []LineWritten{fragment}, []bool{false}},
		{"a fragment of a row the replay retires", []LineWritten{retired}, []LineWritten{fragment}, []bool{false}},
		{"a fragment of a block the replay opens", []LineWritten{at(1, 5, responseBlock.start("Hel"), false)}, []LineWritten{fragment}, []bool{true}},
		{"an estimate of a withheld block whose row the replay holds", []LineWritten{at(1, 5, withheldEstimate(40), false)},
			[]LineWritten{at(1, 5, withheldEstimate(60), true)}, []bool{true}},
		{"a fragment of a block written again since", []LineWritten{at(1, 5, responseBlock.unplaced("lo"), false)},
			[]LineWritten{fragment, at(1, 9, responseBlock.start("Hel"), false), fragment}, []bool{false, true, true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := NewBookHandoff(4, tt.replay, nil)

			// Act
			var got []bool
			for _, line := range tt.live {
				got = append(got, h.Admits(line))
			}

			// Assert
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("admitted %v, want %v", got, tt.want)
			}
		})
	}
}

// TestAHandoffThatReachesBackComesThroughItsPage: the page was read at a write
// later than any the replay carries, so the watch has come through that one.
func TestAHandoffThatReachesBackComesThroughItsPage(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	writeOK(t, d, blockEntry("w-1", responseBlock.closed("Hello")))
	written := highestWriteSeqUnsigned(t, d)

	// Act
	handoff, err := d.FollowBook(ctx(), blockBook, written+5, written-1, func() {})

	// Assert
	if err != nil || handoff.Replayed != 1 || handoff.Through() != written+5 {
		t.Fatalf("err %v, replayed %d through %d; want the one line and the page's write %d", err, handoff.Replayed, handoff.Through(), written+5)
	}
}

func TestAHandoffWhoseReplayFailsIsRefused(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	joined := false

	// Act
	_, err := d.FollowBook(ctx(), "", 0, 0, func() { joined = true })

	// Assert: the caller can undo the join it was given.
	if !errors.Is(err, ErrInvalid) || !joined {
		t.Fatalf("err = %v, joined = %v; want the replay's refusal after the join", err, joined)
	}
}

// ---- order ----

func TestTransactionsAreHandedOutInTheOrderTheyCommitted(t *testing.T) {
	// Arrange: the first writer is held in the window after its commit while a
	// second one queues for the slot.
	d, _ := newStore(t)
	h := collect(d)
	queued := make(chan struct{})
	second := make(chan error, 1)
	d.queuedForWrite = func(WriteClass) { close(queued) }
	first := true
	d.transactionCommitted = func(WriteClass) {
		if !first {
			return
		}
		first = false
		go func() {
			_, err := d.WriteBatch(ctx(), "test-producer", WriteInteractive, batch(pageEntry("w-2", "u-2", blockBook, promptItem(blockBook))), nil)
			second <- err
		}()
		<-queued
	}

	// Act
	writeOK(t, d, pageEntry("w-1", "u-1", blockBook, promptItem(blockBook)))
	if err := <-second; err != nil {
		t.Fatalf("second WriteBatch: %v", err)
	}

	// Assert
	if len(h.lines) != 2 || h.lines[0].key != "u-1" || h.lines[1].key != "u-2" {
		t.Fatalf("handed out %+v, want u-1 then u-2", h.lines)
	}
}

// ---- reading a row nobody holds ----

// TestAFragmentOfAHeldBlockNeedsNoSlot: streamed text does not wait for a commit.
func TestAFragmentOfAHeldBlockNeedsNoSlot(t *testing.T) {
	// Arrange: a batch that would queue for the slot fails the test.
	d, _ := newStore(t)
	h := collect(d)
	writeOK(t, d, blockEntry("s", responseBlock.start("")))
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
	if err != nil || len(h.lines) != 2 {
		t.Fatalf("err = %v with %d lines, want the fragment handed out while the slot is taken", err, len(h.lines))
	}
}

// TestATakeBackWhoseCallerIsGoneChangesNothing: the caller gives up while it is
// queued for the slot.
func TestATakeBackWhoseCallerIsGoneChangesNothing(t *testing.T) {
	// Arrange
	d, s := newStore(t)
	h := collect(d)
	writeOK(t, d, blockEntry("s", responseBlock.start("")))
	forgetMemory(d)
	if err := d.acquireSlot(ctx(), WriteBulk); err != nil {
		t.Fatalf("acquireSlot: %v", err)
	}
	waiting, cancel := context.WithCancel(ctx())
	defer cancel()
	d.queuedForWrite = func(WriteClass) { cancel() }

	// Act
	_, err := d.WriteBatch(waiting, "test-producer", WriteInteractive, batch(blockEntry("f-1", responseBlock.fragment(0, "Hel"))), nil)
	d.writes.release()

	// Assert
	if !errors.Is(err, context.Canceled) || len(h.lines) != 1 || d.writes.held {
		t.Fatalf("err = %v with %d lines, slot held %v; want the caller's own cancellation and nothing handed out", err, len(h.lines), d.writes.held)
	}
	if _, held := heldText(d, blockKey); held {
		t.Fatal("the block is held, though its fragment was refused")
	}
	s.assertLogged(t, "info", "abandoned: the caller's context ended")
}

// TestABlockLetGoWhileAnotherIsTakenBackIsReadToo: memory may let go of a block of
// the batch between the look at it and the hand-out.
func TestABlockLetGoWhileAnotherIsTakenBackIsReadToo(t *testing.T) {
	// Arrange: one block is held, with all its text in its row, and one is not.
	d, _ := newStore(t)
	h := collect(d)
	other := func(writeID string, item any) *storev1.StoreEntry {
		return pageEntry(writeID, "activity:other", blockBook, frameItem(activityFrame(blockBook, "other", item)))
	}
	writeOK(t, d, blockEntry("s", responseBlock.start("Hel")))
	forgetMemory(d)
	writeOK(t, d, other("o-s", responseBlock.start("ab")))
	reads := 0
	d.blockRowsRead = func() {
		if reads++; reads == 1 {
			d.open.mu.Lock()
			d.open.drop("activity:other")
			d.open.mu.Unlock()
		}
	}

	// Act
	result := writeOK(t, d, blockEntry("f-1", responseBlock.fragment(3, "lo")), other("o-1", responseBlock.fragment(2, "c")))

	// Assert: each of the two is started again before its fragment.
	if reads != 2 || result.Delivered != 2 || len(h.lines) != 6 {
		t.Fatalf("%d reads, result %+v, %d lines; want both blocks taken back", reads, result, len(h.lines))
	}
	if text, _ := heldText(d, "activity:other"); text != "abc" {
		t.Fatalf("held = %q, want %q", text, "abc")
	}
}

func TestAFragmentWhoseRowCannotBeReadIsRefused(t *testing.T) {
	// Arrange
	d, s := newStore(t)
	h := collect(d)
	writeOK(t, d, blockEntry("s", responseBlock.start("")))
	forgetMemory(d)
	if err := d.read.current().Close(); err != nil {
		t.Fatalf("closing the read pool: %v", err)
	}

	// Act
	_, err := d.WriteBatch(ctx(), "test-producer", WriteInteractive, batch(blockEntry("f-1", responseBlock.fragment(0, "Hel"))), nil)

	// Assert
	if !errors.Is(err, ErrStorage) || len(h.lines) != 1 || d.writes.held {
		t.Fatalf("err = %v, %d lines, slot held %v; want a storage failure, nothing handed out and the slot given back", err, len(h.lines), d.writes.held)
	}
	s.assertLogged(t, "error", "reading where the block")
}

func TestAWriterWhoseMarkCannotBeReadIsRefused(t *testing.T) {
	// Arrange: the block is held and the writer is not known.
	d, s := newStore(t)
	h := collect(d)
	writeOK(t, d, blockEntry("s", responseBlock.start("")))
	if err := d.read.current().Close(); err != nil {
		t.Fatalf("closing the read pool: %v", err)
	}

	// Act
	_, err := d.WriteNumberedBatch(ctx(), "test-producer", writerNamed("writer-1", 1), batch(blockEntry("f-1", responseBlock.fragment(0, "Hel"))), nil)

	// Assert
	if !errors.Is(err, ErrStorage) || len(h.lines) != 1 {
		t.Fatalf("err = %v with %d lines, want a storage failure and nothing handed out", err, len(h.lines))
	}
	s.assertLogged(t, "error", "reading the highest batch of writer")
}

func TestAFragmentThatNoLongerFollowsAtItsHandOutIsRecordedAndLeftOut(t *testing.T) {
	// Arrange: a line judged against a text the hand-out does not find.
	d, s := newStore(t)
	h := collect(d)
	writeOK(t, d, blockEntry("s", responseBlock.start("Hel")))
	stray := blockFrame{activity: blockID, says: saysFragment, text: "x", begins: 9}

	// Act
	d.handOut(ctx(), "test-producer", nil, &WriteResult{Lines: []LineWritten{{AgentID: blockBook, Unstored: true, key: blockKey, adds: &fragmentAdded{frame: stray}}}}, true)

	// Assert
	if len(h.lines) != 1 {
		t.Fatalf("lines = %d, want the stray left out", len(h.lines))
	}
	s.assertLogged(t, "error", "no longer does; it is not delivered")
}

func TestASecondDeliverySinkPanics(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	collect(d)
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("a second sink was taken, so the first would hear nothing")
		}
	}()

	// Act
	d.OnDelivery(func(context.Context, Delivery) func() { return nil })
}

// ---- what a build that does not know a field does with it ----

// TestAFieldThisBuildDoesNotKnowSurvivesStoringAndServing is what a store of the
// build before this one relies on: it stores a start that carries text without
// knowing the text, and serves it whole.
func TestAFieldThisBuildDoesNotKnowSurvivesStoringAndServing(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	h := collect(d)
	unknown := protowire.AppendString(protowire.AppendTag(nil, 200, protowire.BytesType), "later")
	start := &conversationv1.AgentResponseStart{}
	start.ProtoReflect().SetUnknown(unknown)

	// Act
	writeOK(t, d, blockEntry("s", &conversationv1.AgentResponse{Result: &conversationv1.AgentResponse_Start{Start: start}}))

	// Assert
	for name, line := range map[string]*storev1.StoreLineAt{"handed out": h.lines[0].Line, "served on a page": openPage(t, d).Page.GetLines()[0]} {
		got := pageLineActivity(line.GetLine()).GetResponse().GetStart().ProtoReflect().GetUnknown()
		if string(got) != string(unknown) {
			t.Fatalf("%s with unknown fields %x, want %x", name, got, unknown)
		}
	}
}

func TestReadingABlocksRowSeeksAnIndex(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	for _, tt := range []struct {
		name, sql string
		args      []any
	}{
		{"where a block stands", blockRowSQL, []any{blockKey}},
		{"the row an open text goes in", openTextRowSQL, []any{int64(1)}},
		{"writing an open text", writeOpenTextSQL, []any{[]byte("x"), int64(2), int64(1)}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			plan := queryPlan(t, d, tt.sql, tt.args...)

			// Assert
			if strings.Contains(plan, "SCAN") {
				t.Fatalf("plan scans a table: %s", plan)
			}
		})
	}
}
