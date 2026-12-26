package tail

// The BOOT REWIND: a restarted reader resumes at the first record of the
// in-progress turn rather than at the byte the store's cursor names, so a
// converter's in-memory joins re-warm. These tests own the scan's mechanics;
// what a turn start IS lives in IsUserPromptRecord below.

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zettel/logging/repeats/repeatstest"
	storev1 "zettel/proto/store/v1"
	"zettel/shim-claude-sidecar/internal/logging"
	"zettel/shim-claude-sidecar/internal/readmeter/readmetertest"
)

// rewindTailer lays down content and restores a cursor at offset.
func rewindTailer(t *testing.T, content string, offset int64) (*Tailer, *repeatstest.Capture) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	writeFile(t, path, content)
	logs := &repeatstest.Capture{}
	log := logging.New(io.Discard, logs).With(logging.Context{Component: "test"})
	tr := New(path, JSONLCodec{}, &holdStub{hold: func([]Frame) (int64, bool) { return 0, false }}, &Context{}, log)
	tr.Restore(&storev1.CursorState{FileId: "1:2", Path: path, Offset: offset, Carry: []byte("partial")})
	return tr, logs
}

const (
	promptLine    = `{"type":"user","message":{"role":"user","content":"do the thing"}}`
	assistantLine = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"ok"}]}}`
	resultLine    = `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"done"}]}}`
)

func TestRewindMovesToTheLastTurnStart(t *testing.T) {
	// Arrange: two turns, the second still in progress at the cursor.
	first := promptLine + "\n" + assistantLine + "\n"
	content := first + promptLine + "\n" + assistantLine + "\n"
	tr, _ := rewindTailer(t, content, int64(len(content)))

	// Act.
	rewound := tr.RewindToTurnStart(DefaultRewindWindow, IsUserPromptRecord)

	// Assert.
	if !rewound {
		t.Fatal("a transcript with a turn start in the window was not rewound")
	}
	if tr.offset != int64(len(first)) {
		t.Fatalf("rewound offset = %d, want %d (the in-progress turn's first record)", tr.offset, int64(len(first)))
	}
}

func TestRewindDropsTheRestoredCarry(t *testing.T) {
	// Arrange.
	content := promptLine + "\n" + assistantLine + "\n"
	tr, _ := rewindTailer(t, content, int64(len(content)))

	// Act.
	tr.RewindToTurnStart(DefaultRewindWindow, IsUserPromptRecord)

	// Assert: every carried byte belongs to a line the rewound position re-reads
	// whole, so keeping it would double those bytes.
	if len(tr.carry) != 0 {
		t.Fatalf("carry = %q, want it dropped with the rewind", tr.carry)
	}
}

func TestRewindIsANoOpAtOffsetZero(t *testing.T) {
	// Arrange: the fresh-store answer.
	tr, _ := rewindTailer(t, promptLine+"\n", 0)

	// Act.
	rewound := tr.RewindToTurnStart(DefaultRewindWindow, IsUserPromptRecord)

	// Assert.
	if rewound || tr.offset != 0 {
		t.Fatalf("a file read from its start was rewound to %d", tr.offset)
	}
}

func TestRewindLeavesTheCursorWhenNoTurnStartIsInWindow(t *testing.T) {
	// Arrange: a window holding only assistant records.
	content := assistantLine + "\n" + assistantLine + "\n"
	tr, _ := rewindTailer(t, content, int64(len(content)))

	// Act.
	rewound := tr.RewindToTurnStart(DefaultRewindWindow, IsUserPromptRecord)

	// Assert: reading from an arbitrary older position is worse than not
	// rewinding, so the store's cursor stands.
	if rewound || tr.offset != int64(len(content)) {
		t.Fatalf("offset = %d, want the store's cursor %d", tr.offset, int64(len(content)))
	}
}

// TestNoTurnStartInWindowIsLoggedAtDebug pins the SEVERITY of the no-rewind
// outcome. Resuming at the store's cursor is the deliberate, correct path — the
// benign twin of the "already read from start" no-op above — so it is debug, not
// warn. A rewind that actually moves the cursor stays info (it is a state
// change); this fires once per file at boot and flooded a cold re-scan's strict
// harvest at warn for a decision that was correct.
func TestNoTurnStartInWindowIsLoggedAtDebug(t *testing.T) {
	// Arrange: a window holding only assistant records.
	content := assistantLine + "\n" + assistantLine + "\n"
	tr, logs := rewindTailer(t, content, int64(len(content)))

	// Act.
	tr.RewindToTurnStart(DefaultRewindWindow, IsUserPromptRecord)

	// Assert.
	rec := requireOnceIn(t, parseLogLines(t, logs.Lines()), "boot-rewind", "debug")
	if !strings.Contains(rec.Message, "resuming at the store's cursor") {
		t.Fatalf("the no-rewind record does not name the resume path: %q", rec.Message)
	}
}

func TestRewindSkipsAFragmentAtTheWindowEdge(t *testing.T) {
	// Arrange: a window that begins mid-line, so the leading bytes are a
	// fragment rather than a record.
	content := promptLine + "\n" + assistantLine + "\n"
	tr, _ := rewindTailer(t, content, int64(len(content)))

	// Act: a window small enough to cut the first prompt line in half.
	rewound := tr.RewindToTurnStart(int64(len(assistantLine)+10), IsUserPromptRecord)

	// Assert: the fragment is not mistaken for a turn start.
	if rewound {
		t.Fatalf("a partial line at the window edge was read as a record, rewinding to %d", tr.offset)
	}
}

func TestRewindIsLoggedAtNormalVerbosity(t *testing.T) {
	// Arrange.
	content := promptLine + "\n" + assistantLine + "\n"
	tr, logs := rewindTailer(t, content, int64(len(content)))

	// Act.
	tr.RewindToTurnStart(DefaultRewindWindow, IsUserPromptRecord)

	// Assert.
	rec := requireOnceIn(t, parseLogLines(t, logs.Lines()), "boot-rewind", "info")
	// The subject is the VERBOSITY: a rewind is a lifecycle decision an operator
	// must see without turning verbose emission on.
	if rec.Verbosity != "normal" {
		t.Fatalf("the rewind was recorded at verbosity %q, want normal", rec.Verbosity)
	}
	if got := ctxString(t, rec, "file_id"); got != "1:2" {
		t.Fatalf("boot-rewind/info file_id = %q, want 1:2", got)
	}
	if got, ok := rec.Context["offset"].(float64); !ok || int64(got) != 0 {
		t.Fatalf("boot-rewind/info offset = %v, want 0 (the transcript's only turn start)", rec.Context["offset"])
	}
}

func TestRewindReadsNoFurtherThanItsFirstPieceForANearTurnStart(t *testing.T) {
	// Arrange: more than three pieces of finished work before the turn in progress.
	before := strings.Repeat(assistantLine+"\n", 3*rewindPiece/len(assistantLine))
	content := before + promptLine + "\n" + assistantLine + "\n"
	tr, _ := rewindTailer(t, content, int64(len(content)))

	// Act.
	read := readmetertest.Counted(t, "transcript", func() {
		tr.RewindToTurnStart(DefaultRewindWindow, IsUserPromptRecord)
	})

	// Assert.
	if tr.offset != int64(len(before)) {
		t.Fatalf("rewound offset = %d, want %d", tr.offset, len(before))
	}
	if read != rewindPiece {
		t.Errorf("read %d byte(s), want the first piece's %d alone", read, rewindPiece)
	}
}

func TestRewindLeavesTheCursorWhenTheWindowCannotBeRead(t *testing.T) {
	// Arrange.
	content := promptLine + "\n" + assistantLine + "\n"
	tr, logs := rewindTailer(t, content, int64(len(content)))
	if err := os.Remove(tr.path); err != nil {
		t.Fatalf("removing the transcript: %v", err)
	}

	// Act.
	rewound := tr.RewindToTurnStart(DefaultRewindWindow, IsUserPromptRecord)

	// Assert.
	if rewound || tr.offset != int64(len(content)) {
		t.Fatalf("offset = %d, want the store's cursor %d", tr.offset, len(content))
	}
	rec := requireOnceIn(t, parseLogLines(t, logs.Lines()), "boot-rewind", "warn")
	if !strings.Contains(rec.Message, "reading the rewind window failed") {
		t.Fatalf("the record does not say the window could not be read: %q", rec.Message)
	}
}

// The lines the scan's tests are built of, and what tells the turn's apart.
const (
	scanTurn  = `{"ts":1}` + "\n" // 9 bytes
	scanOther = `{"a":1}` + "\n"  // 8 bytes
	scanTorn  = `{"a":}` + "\n"   // 7 bytes, no JSON
)

func isScanTurn(record map[string]any) bool { return record["ts"] != nil }

// recordingFile is an open file that keeps every range read of it, and fails a
// read that begins before failBefore.
type recordingFile struct {
	*strings.Reader
	failBefore int64
	reads      [][2]int64
}

var errScanRead = errors.New("disk said no")

func (f *recordingFile) ReadAt(p []byte, off int64) (int, error) {
	f.reads = append(f.reads, [2]int64{off, off + int64(len(p))})
	if off < f.failBefore {
		return 0, errScanRead
	}
	return f.Reader.ReadAt(p, off)
}

func TestTheTurnStartScanReadsBackwardOnlyAsFarAsItMust(t *testing.T) {
	const piece = 32
	other := func(n int) string { return strings.Repeat(scanOther, n) }
	tests := []struct {
		name    string
		content string
		start   int64
		want    int64 // -1 for no turn start
		read    int64 // how many of the last bytes are read
	}{
		{name: "a turn start in the first piece", content: other(8) + scanTurn + other(1), want: 64, read: piece},
		{name: "the last of two in the first piece", content: other(8) + scanTurn + scanTurn, want: 73, read: piece},
		{name: "a turn start in a later piece", content: other(8) + scanTurn + other(5), want: 64, read: 2 * piece},
		{name: "a turn start across a border", content: other(10) + scanTurn + other(3), want: 80, read: 2 * piece},
		{name: "a turn start that begins at a border", content: other(10) + scanTurn + scanTorn + other(2), want: 80, read: 2 * piece},
		{name: "a turn start that ends at a border", content: other(10) + scanTurn + other(4), want: 80, read: 2 * piece},
		{name: "a line longer than a piece after the turn start", content: other(20) + scanTurn + `{"l":"` + strings.Repeat("x", 80) + `"}` + "\n", want: 160, read: 4 * piece},
		{name: "a turn start longer than a piece", content: other(20) + `{"ts":1,"l":"` + strings.Repeat("x", 80) + `"}` + "\n", want: 160, read: 4 * piece},
		{name: "a turn start the cursor stands at the end of, unterminated", content: other(8) + strings.TrimSuffix(scanTurn, "\n"), want: 64, read: piece},
		{name: "no turn start in the window", content: scanTurn + other(20), start: 9 + 8, want: -1, read: 152},
		{name: "a turn start the window begins inside", content: other(2) + scanTurn + other(10), start: 18, want: -1, read: 87},
		{name: "a turn start the window begins at", content: other(2) + scanTurn + other(10), start: 16, want: -1, read: 89},
		{name: "the file's first line, in a window that reaches it", content: scanTurn + other(10), want: 0, read: 89},
		{name: "no turn start in a window that reaches the file's start", content: other(10), want: -1, read: 80},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := &recordingFile{Reader: strings.NewReader(tc.content)}
			end := int64(len(tc.content))

			// Act.
			got, found, err := lastTurnStart(f, "/p/s.jsonl", tc.start, end, piece, isScanTurn)

			// Assert.
			if err != nil {
				t.Fatalf("lastTurnStart: %v", err)
			}
			if found != (tc.want >= 0) || (found && got != tc.want) {
				t.Errorf("turn start = %d (found %t), want %d", got, found, tc.want)
			}
			// EVERY BYTE ONCE: each read ends where the one before it began.
			at := end
			for _, read := range f.reads {
				if read[1] != at {
					t.Fatalf("reads = %v, want each to end where the last began", f.reads)
				}
				at = read[0]
			}
			if end-at != tc.read {
				t.Errorf("read the last %d byte(s) in %v, want %d", end-at, f.reads, tc.read)
			}
		})
	}
}

func TestTheTurnStartScanAnswersAReadThatFailsInALaterPiece(t *testing.T) {
	// Arrange: a turn start only the second piece holds.
	content := scanTurn + strings.Repeat(scanOther, 10)
	f := &recordingFile{Reader: strings.NewReader(content), failBefore: int64(len(content)) - 32}

	// Act.
	_, found, err := lastTurnStart(f, "/p/s.jsonl", 0, int64(len(content)), 32, isScanTurn)

	// Assert.
	if found || !errors.Is(err, errScanRead) {
		t.Fatalf("found = %t, err = %v, want the read's failure", found, err)
	}
	if len(f.reads) != 2 {
		t.Errorf("reads = %v, want the scan to end at the one that failed", f.reads)
	}
}

// TestTheTurnStartScanAnswersWhatTheWholeWindowDoes asserts that no cursor, window
// or piece makes the scan answer other than reading the whole window forward does,
// a cursor past the end of a file cut short included.
func TestTheTurnStartScanAnswersWhatTheWholeWindowDoes(t *testing.T) {
	// Arrange.
	content := scanTurn + scanOther + "\n" + scanTorn + ` {"ts":2} ` + "\n" + "null\n" + scanOther + scanTurn + scanOther
	for end := int64(1); end <= int64(len(content))+5; end++ {
		for start := int64(0); start < end; start++ {
			window := make([]byte, end-start)
			if start < int64(len(content)) {
				copy(window, content[start:])
			}
			want, wantFound := wholeWindowTurnStart(window, start, isScanTurn)
			for piece := int64(1); piece <= 12; piece++ {
				// Act.
				got, found, err := lastTurnStart(strings.NewReader(content), "/p/s.jsonl", start, end, piece, isScanTurn)

				// Assert.
				if err != nil || found != wantFound || got != want {
					t.Fatalf("[%d,%d) in pieces from %d: %d (found %t) err %v, want %d (found %t)", start, end, piece, got, found, err, want, wantFound)
				}
			}
		}
	}
}

// wholeWindowTurnStart is the scan as its result is defined: every line of the
// window in order, the leading one dropped where the window begins inside the
// file, and the last turn start of them.
func wholeWindowTurnStart(window []byte, start int64, isTurnStart func(map[string]any) bool) (int64, bool) {
	var target int64
	found := false
	offset := start
	for i, line := range bytes.SplitAfter(window, []byte("\n")) {
		var obj map[string]any
		if (i > 0 || start == 0) && json.Unmarshal(bytes.TrimSpace(line), &obj) == nil && isTurnStart(obj) {
			target, found = offset, true
		}
		offset += int64(len(line))
	}
	return target, found
}

func TestRewindRejectsAMissingPredicate(t *testing.T) {
	// Arrange.
	tr, _ := rewindTailer(t, promptLine+"\n", 10)
	defer func() {
		// Assert.
		if recover() == nil {
			t.Fatal("a rewind with no turn-start predicate was accepted")
		}
	}()

	// Act.
	tr.RewindToTurnStart(DefaultRewindWindow, nil)
}

func TestIsUserPromptRecordClassifies(t *testing.T) {
	tests := []struct {
		name string
		line string
		want bool
	}{
		{name: "prose prompt as a string", line: promptLine, want: true},
		{name: "prose prompt as a text block", line: `{"type":"user","message":{"content":[{"type":"text","text":"hi"}]}}`, want: true},
		{name: "tool result carrier", line: resultLine, want: false},
		{name: "assistant record", line: assistantLine, want: false},
		{name: "harness bookkeeping", line: `{"type":"user","isMeta":true,"message":{"content":"noise"}}`, want: false},
		{name: "empty string content", line: `{"type":"user","message":{"content":""}}`, want: false},
		{name: "no message", line: `{"type":"user"}`, want: false},
		{name: "system record", line: `{"type":"system","subtype":"compact_boundary"}`, want: false},
		// R-S3: a compaction summary is a `user` record carrying prose in
		// exactly a prompt's shape, but it is the machine writing the
		// conversation down rather than a person asking for something. Rewinding
		// to it re-warms none of the joins the rewind exists for.
		{name: "compaction summary as a string", line: `{"type":"user","isCompactSummary":true,"message":{"content":"a summary of the work so far"}}`, want: false},
		{name: "compaction summary as a text block", line: `{"type":"user","isCompactSummary":true,"message":{"content":[{"type":"text","text":"a summary"}]}}`, want: false},
		// A keep-alive prompt IS a turn start: the marker changes how the turn's
		// records are stored, not whether a turn began.
		{name: "keep-alive prompt", line: `{"type":"user","message":{"content":[{"type":"text","text":"<!--zettel:keepalive-->go on"}]}}`, want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			frames, _ := JSONLCodec{}.Decode([]byte(tc.line+"\n"), 0)
			if len(frames) != 1 || frames[0].Obj == nil {
				t.Fatalf("fixture %q did not decode to one record", tc.line)
			}

			// Act.
			got := IsUserPromptRecord(frames[0].Obj)

			// Assert.
			if got != tc.want {
				t.Fatalf("IsUserPromptRecord = %t, want %t", got, tc.want)
			}
		})
	}
}
