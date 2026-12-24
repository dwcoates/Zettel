package tail

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	storev1 "zettel/proto/store/v1"
	"zettel/protohelpers/keepalivelines"
	"zettel/shim-claude-sidecar/internal/logging"
	"zettel/shim-claude-sidecar/internal/readmeter/readmetertest"
)

// The two kinds of line a transcript holds here. Both are of a fixed length, so
// a case names a line by its index.
const (
	keepaliveLine = `{"ka":true}` + "\n"
	ordinaryLine  = `{"n":12345}` + "\n"
	lineLength    = int64(len(keepaliveLine))
)

// transcriptOf writes a transcript of one line per letter, k a keep-alive's and
// o an ordinary one, and answers its path.
func transcriptOf(t *testing.T, letters string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "t.jsonl")
	writeFile(t, path, linesOf(t, letters))
	return path
}

func linesOf(t *testing.T, letters string) string {
	t.Helper()
	if len(keepaliveLine) != len(ordinaryLine) {
		t.Fatalf("a keep-alive line is %d byte(s) and an ordinary one %d; the cases count lines of one length", len(keepaliveLine), len(ordinaryLine))
	}
	var text strings.Builder
	for _, letter := range letters {
		switch letter {
		case 'k':
			text.WriteString(keepaliveLine)
		case 'o':
			text.WriteString(ordinaryLine)
		default:
			t.Fatalf("no line is spelled %q", letter)
		}
	}
	return text.String()
}

// served is the cursor the store serves of path at the line `at`, stating the
// keep-alive lines that begin at `lines`.
func served(t *testing.T, path string, at int64, lines ...int64) *storev1.CursorState {
	t.Helper()
	cursor := servedWithout(t, path, at)
	offsets := make([]int64, len(lines))
	for i, line := range lines {
		offsets[i] = line * lineLength
	}
	encoded, err := keepalivelines.Encode(offsets)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	cursor.Keepalive = &storev1.CursorKeepalive{Statement: &storev1.CursorKeepalive_Lines{Lines: encoded}}
	return cursor
}

// servedWithout is the same cursor from a store that holds no complete set.
func servedWithout(t *testing.T, path string, at int64) *storev1.CursorState {
	t.Helper()
	id, err := Identity(path)
	if err != nil {
		t.Fatalf("Identity: %v", err)
	}
	return &storev1.CursorState{FileId: id, Path: path, Offset: at * lineLength}
}

// primed is a tailer over a Primer restored from cursor, and its log.
func primed(path string, cursor *storev1.CursorState) (*Tailer, *primerHandler, *bytes.Buffer) {
	h, sink := &primerHandler{}, &bytes.Buffer{}
	tr := New(path, JSONLCodec{}, h, &Context{SessionID: "s1"}, logging.New(io.Discard, sink).With(logging.Context{Component: "test"}))
	tr.Restore(cursor)
	return tr, h, sink
}

func polled(t *testing.T, tr *Tailer) PollResult {
	t.Helper()
	result, err := tr.Poll()
	if err != nil {
		t.Fatalf("Poll: %v", err)
	}
	return result
}

// statement spells what a cursor says of the keep-alive lines, by line index.
func statement(t *testing.T, cursor *storev1.CursorState) string {
	t.Helper()
	switch said := cursor.GetKeepalive().GetStatement().(type) {
	case nil:
		if cursor.GetKeepalive() != nil {
			t.Fatal("the cursor's keep-alive message sets neither arm")
		}
		return "nothing"
	case *storev1.CursorKeepalive_Unchanged:
		return "unchanged"
	case *storev1.CursorKeepalive_Lines:
		offsets, err := keepalivelines.Decode(said.Lines, cursor.GetOffset())
		if err != nil {
			t.Fatalf("the cursor states an impossible set: %v", err)
		}
		lines := make([]int64, len(offsets))
		for i, offset := range offsets {
			lines[i] = offset / lineLength
		}
		return fmt.Sprint(lines)
	default:
		t.Fatalf("unknown statement %T", said)
		return ""
	}
}

func errorsIn(t *testing.T, sink *bytes.Buffer) []logRecord {
	t.Helper()
	var out []logRecord
	for _, record := range parseLogLines(t, strings.Split(sink.String(), "\n")) {
		if record.Level == "error" {
			out = append(out, record)
		}
	}
	return out
}

func TestAPrimerIsPrimedFromTheStatedLinesAlone(t *testing.T) {
	// Arrange: two lines that stand together, and one after an ordinary line.
	path := transcriptOf(t, "okkoko")
	tr, h, sink := primed(path, served(t, path, 5, 1, 2, 4))

	// Act
	polled(t, tr)

	// Assert
	if got := strings.Join(h.events, ","); got != "lines,handle" {
		t.Fatalf("events = %s, want a prime from the lines and no read of the prefix", got)
	}
	if want := []string{keepaliveLine, keepaliveLine, keepaliveLine}; !slices.Equal(h.lines[0], want) {
		t.Fatalf("lines read = %q, want %q", h.lines[0], want)
	}
	if got := errorsIn(t, sink); len(got) != 0 {
		t.Fatalf("errors = %v, want none", got)
	}
}

func TestAResumeReadsTheStatedLinesAndNotTheBytesBetween(t *testing.T) {
	// Arrange: a keep-alive line, a megabyte nobody needs, and one new line.
	path := filepath.Join(t.TempDir(), "t.jsonl")
	between := `{"n":"` + strings.Repeat("x", 1<<20) + `"}` + "\n"
	writeFile(t, path, keepaliveLine+between+ordinaryLine)
	cursor := served(t, path, 1, 0)
	cursor.Offset += int64(len(between))
	tr, _, _ := primed(path, cursor)

	// Act
	read := readmetertest.Counted(t, "transcript", func() { polled(t, tr) })

	// Assert
	if most := lineReadBuffer + len(ordinaryLine); read > most {
		t.Fatalf("read %d byte(s), want at most the %d that hold the stated line and the new one", read, most)
	}
	if read < len(keepaliveLine)+len(ordinaryLine) {
		t.Fatalf("read %d byte(s) by the counter, fewer than the two lines hold", read)
	}
}

func TestWhatAnAdvanceSaysOfTheKeepaliveLines(t *testing.T) {
	cases := []struct {
		name string
		// lines is the file at the first poll.
		lines string
		// cursor is what the tailer is restored from, nothing when nil.
		cursor func(t *testing.T, path string) *storev1.CursorState
		// first is what the first advance says, and then what one says after
		// `appended` has arrived and the first was committed.
		first, appended, then string
	}{
		{name: "a reader at byte 0 states what it found, then that it is unchanged",
			lines: "oko", first: "[1]", appended: "o", then: "unchanged"},
		{name: "a reader at byte 0 that found none states the empty set",
			lines: "oo", first: "[]", appended: "o", then: "unchanged"},
		{name: "a new file that is still empty states the empty set",
			lines: "", first: "[]", appended: "o", then: "unchanged"},
		{name: "a line found later joins the set",
			lines: "oko", first: "[1]", appended: "ok", then: "[1 4]"},
		{name: "a resumed reader states its set whole though it found nothing new",
			lines: "koo", cursor: func(t *testing.T, path string) *storev1.CursorState { return served(t, path, 2, 0) },
			first: "[0]", appended: "o", then: "unchanged"},
		{name: "a resumed reader adds the lines it finds",
			lines: "kok", cursor: func(t *testing.T, path string) *storev1.CursorState { return served(t, path, 2, 0) },
			first: "[0 2]", appended: "o", then: "unchanged"},
		{name: "a cursor served without a set, after one read of the prefix",
			lines: "koo", cursor: func(t *testing.T, path string) *storev1.CursorState { return servedWithout(t, path, 2) },
			first: "[0]", appended: "o", then: "unchanged"},
		{name: "a cursor served without a set, of a file that holds none",
			lines: "ooo", cursor: func(t *testing.T, path string) *storev1.CursorState { return servedWithout(t, path, 2) },
			first: "[]", appended: "o", then: "unchanged"},
		{name: "a cursor served with the empty set",
			lines: "ooo", cursor: func(t *testing.T, path string) *storev1.CursorState { return served(t, path, 2) },
			first: "[]", appended: "k", then: "[3]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			path := transcriptOf(t, tc.lines)
			var cursor *storev1.CursorState
			if tc.cursor != nil {
				cursor = tc.cursor(t, path)
			}
			tr, _, _ := primed(path, cursor)

			// Act
			first := polled(t, tr)
			firstSaid := statement(t, first.Next)
			tr.Commit(first)
			appendFile(t, path, linesOf(t, tc.appended))
			thenSaid := statement(t, polled(t, tr).Next)

			// Assert
			if firstSaid != tc.first {
				t.Errorf("the first advance says %s, want %s", firstSaid, tc.first)
			}
			if thenSaid != tc.then {
				t.Errorf("the next advance says %s, want %s", thenSaid, tc.then)
			}
		})
	}
}

func TestAReaderWithoutASetReadsThePrefixOnce(t *testing.T) {
	// Arrange
	path := transcriptOf(t, "koo")
	tr, h, _ := primed(path, servedWithout(t, path, 2))

	// Act
	tr.Commit(polled(t, tr))
	appendFile(t, path, linesOf(t, "o"))
	polled(t, tr)

	// Assert
	if got := strings.Join(h.events, ","); got != "prime,handle,handle" {
		t.Fatalf("events = %s, want one prime from the whole prefix", got)
	}
}

func TestAHandlerThatIsNoPrimerStatesNothing(t *testing.T) {
	// Arrange
	path := transcriptOf(t, "k")
	tr, _ := newTailer(t, path)

	// Act
	result := polled(t, tr)

	// Assert
	if got := statement(t, result.Next); got != "nothing" {
		t.Fatalf("the advance says %s, want nothing: this kind of file is not classified", got)
	}
}

// replaceFile puts a new file with these lines at path.
func replaceFile(t *testing.T, path, letters string) {
	t.Helper()
	next := path + ".next"
	writeFile(t, next, linesOf(t, letters))
	if err := os.Rename(next, path); err != nil {
		t.Fatalf("replacing %s: %v", path, err)
	}
}

func TestAFileThatStartsOverStartsFromTheEmptySet(t *testing.T) {
	cases := []struct {
		name   string
		change func(t *testing.T, path string)
		want   string
	}{
		{name: "a rotation", want: "[1]", change: func(t *testing.T, path string) { replaceFile(t, path, "ok") }},
		{name: "a truncation", want: "[0]", change: func(t *testing.T, path string) { writeFile(t, path, linesOf(t, "k")) }},
		{name: "a truncation to nothing", want: "[]", change: func(t *testing.T, path string) { writeFile(t, path, "") }},
		{name: "a rotation to an empty file", want: "[]", change: func(t *testing.T, path string) { replaceFile(t, path, "") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			path := transcriptOf(t, "koko")
			tr, h, _ := primed(path, nil)
			tr.Commit(polled(t, tr))
			restarts := 0
			h.onRestart = func() { restarts++ }
			tc.change(t, path)

			// Act
			result := polled(t, tr)
			said := statement(t, result.Next)
			tr.Commit(result)
			appendFile(t, path, linesOf(t, "o"))
			next := polled(t, tr)

			// Assert
			if said != tc.want {
				t.Errorf("the advance says %s, want %s", said, tc.want)
			}
			if got := statement(t, next.Next); got != "unchanged" {
				t.Errorf("the next advance says %s, want unchanged", got)
			}
			if restarts != 1 {
				t.Errorf("the handler was restarted %d time(s), want once", restarts)
			}
		})
	}
}

func TestAStatementWhoseAnswerWasLostIsNeverCalledUnchanged(t *testing.T) {
	// Arrange: the file is cut and the advance that says so may have reached the
	// store, but was not committed here. Then the file grows back.
	path := transcriptOf(t, "ko")
	tr, h, _ := primed(path, nil)
	tr.Commit(polled(t, tr))
	writeFile(t, path, "")
	if got := statement(t, polled(t, tr).Next); got != "[]" {
		t.Fatalf("the cut file's advance says %s, want the empty set", got)
	}
	writeFile(t, path, linesOf(t, "koo"))
	h.events = nil

	// Act
	result := polled(t, tr)

	// Assert
	if got := statement(t, result.Next); got != "[0]" {
		t.Fatalf("the advance says %s, want the whole set: the store may hold the empty one", got)
	}
}

func TestAnAbandonedRestartPrimesTheHandlerForItsOldPositionAgain(t *testing.T) {
	// Arrange: a poll of the cut file made the handler forget the first line.
	path := transcriptOf(t, "ko")
	tr, h, _ := primed(path, nil)
	tr.Commit(polled(t, tr))
	writeFile(t, path, linesOf(t, "o"))
	polled(t, tr)
	writeFile(t, path, linesOf(t, "koo"))
	h.events = nil

	// Act
	polled(t, tr)

	// Assert
	if got := strings.Join(h.events, ","); got != "lines,handle" {
		t.Fatalf("events = %s, want the handler primed from the lines it knew", got)
	}
}

func TestARewoundReaderNeverStatesALineTwice(t *testing.T) {
	// Arrange: the cursor stands past two keep-alive lines, and the rewind goes
	// back to the second of them.
	path := transcriptOf(t, "okkoo")
	tr, h, sink := primed(path, served(t, path, 4, 1, 2))
	tr.RewindToTurnStart(3*lineLength, func(record map[string]any) bool { return record["ka"] == true })
	if got := tr.Offset(); got != 2*lineLength {
		t.Fatalf("the reader was rewound to offset %d, want the second keep-alive line's %d", got, 2*lineLength)
	}

	// Act
	result := polled(t, tr)

	// Assert
	if len(h.lines) != 1 || len(h.lines[0]) != 1 {
		t.Errorf("lines primed from = %q, want only the one before the rewound position", h.lines)
	}
	if got := statement(t, result.Next); got != "[1 2]" {
		t.Errorf("the advance says %s, want each line once", got)
	}
	if got := errorsIn(t, sink); len(got) != 0 {
		t.Errorf("errors = %v, want none", got)
	}
}

func TestACommittedCursorCarriesTheSetToResumeFrom(t *testing.T) {
	// Arrange: an advance that said "unchanged".
	path := transcriptOf(t, "ko")
	tr, _, _ := primed(path, nil)
	tr.Commit(polled(t, tr))
	appendFile(t, path, linesOf(t, "o"))
	result := polled(t, tr)
	if got := statement(t, result.Next); got != "unchanged" {
		t.Fatalf("the advance says %s, want unchanged", got)
	}

	// Act
	tr.Commit(result)
	appendFile(t, path, linesOf(t, "o"))
	resumed, h, sink := primed(path, result.Next)
	polled(t, resumed)

	// Assert
	if got := statement(t, result.Next); got != "[0]" {
		t.Fatalf("the committed cursor says %s, want the set itself", got)
	}
	if got := strings.Join(h.events, ","); got != "lines,handle" {
		t.Fatalf("events = %s, want the resumed reader primed from the set", got)
	}
	if got := errorsIn(t, sink); len(got) != 0 {
		t.Fatalf("errors = %v, want none", got)
	}
}

func TestAPollThatChangesNothingStatesNothing(t *testing.T) {
	// Arrange
	path := transcriptOf(t, "ko")
	tr, _, _ := primed(path, served(t, path, 2, 0))

	// Act
	result := polled(t, tr)
	tr.Commit(result)

	// Assert: the cursor kept for a later resume still has the set.
	if result.Changed {
		t.Fatal("the poll of an unchanged file says it changed")
	}
	if got := statement(t, result.Next); got != "[0]" {
		t.Fatalf("the committed cursor says %s, want the set itself", got)
	}
}

func TestAResultThatChangesNothingIsStatedForACallerThatWritesIt(t *testing.T) {
	cases := []struct {
		name   string
		cursor func(t *testing.T, path string) *storev1.CursorState
		// committed says the file grew by a line that was committed first.
		committed bool
		want      string
	}{
		{name: "a set this tailer never had committed is stated whole", want: "[0]",
			cursor: func(t *testing.T, path string) *storev1.CursorState { return served(t, path, 2, 0) }},
		{name: "a set it had committed is unchanged", want: "unchanged", committed: true,
			cursor: func(t *testing.T, path string) *storev1.CursorState { return served(t, path, 2, 0) }},
		{name: "an unknown set is not mentioned", want: "nothing",
			cursor: func(t *testing.T, path string) *storev1.CursorState { return servedWithout(t, path, 2) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			path := transcriptOf(t, "ko")
			tr, _, _ := primed(path, tc.cursor(t, path))
			if tc.committed {
				appendFile(t, path, linesOf(t, "o"))
				tr.Commit(polled(t, tr))
			}
			result := polled(t, tr)
			if result.Changed {
				t.Fatal("the poll of an unchanged file says it changed")
			}

			// Act
			tr.StateLines(&result)

			// Assert
			if got := statement(t, result.Next); got != tc.want {
				t.Fatalf("the cursor says %s, want %s", got, tc.want)
			}
		})
	}
}

func TestALineSplitAcrossTwoPollsIsStatedByTheSecond(t *testing.T) {
	// Arrange: the first poll ends inside a keep-alive line.
	path := transcriptOf(t, "o")
	appendFile(t, path, keepaliveLine[:5])
	tr, _, _ := primed(path, nil)
	first := polled(t, tr)
	firstSaid := statement(t, first.Next)
	tr.Commit(first)
	appendFile(t, path, keepaliveLine[5:])

	// Act
	second := polled(t, tr)

	// Assert
	if firstSaid != "[]" {
		t.Errorf("the advance that ends inside the line says %s, want the empty set", firstSaid)
	}
	if got := statement(t, second.Next); got != "[1]" {
		t.Errorf("the advance past the line says %s, want it where it begins", got)
	}
}

func TestAResumeFromInsideALineKeepsTheStatedSet(t *testing.T) {
	// Arrange: the cursor carries the start of a keep-alive line, and states the
	// one before it.
	path := transcriptOf(t, "okok")
	cursor := served(t, path, 3, 1)
	cursor.Offset += 5
	cursor.Carry = []byte(keepaliveLine[:5])
	tr, h, sink := primed(path, cursor)

	// Act
	result := polled(t, tr)

	// Assert
	if got := strings.Join(h.events, ","); got != "lines,handle" {
		t.Errorf("events = %s, want a prime from the lines alone", got)
	}
	if got := statement(t, result.Next); got != "[1 3]" {
		t.Errorf("the advance says %s, want the stated line and the carried one", got)
	}
	if got := errorsIn(t, sink); len(got) != 0 {
		t.Errorf("errors = %v, want none", got)
	}
}

func TestABoundedBatchStatesOnlyTheLinesBeforeItsEnd(t *testing.T) {
	// Arrange: the bound falls between the keep-alive lines.
	path := transcriptOf(t, "kokko")
	tr, _, _ := primed(path, nil)
	tr.maxFrames = 2

	// Act
	var said []string
	for range 3 {
		result := polled(t, tr)
		said = append(said, statement(t, result.Next))
		tr.Commit(result)
	}

	// Assert
	if want := []string{"[0]", "[0 2 3]", "unchanged"}; !slices.Equal(said, want) {
		t.Fatalf("the advances say %q, want %q", said, want)
	}
}

func TestAWrongSetIsOneErrorAndTheWholePrefixIsRead(t *testing.T) {
	withDeltas := func(at int64, deltas ...uint64) func(*testing.T, string) *storev1.CursorState {
		return func(t *testing.T, path string) *storev1.CursorState {
			cursor := servedWithout(t, path, at)
			cursor.Keepalive = &storev1.CursorKeepalive{Statement: &storev1.CursorKeepalive_Lines{
				Lines: &storev1.CursorKeepaliveLines{OffsetDeltas: deltas},
			}}
			return cursor
		}
	}
	cases := []struct {
		name   string
		cursor func(t *testing.T, path string) *storev1.CursorState
		// offset is the byte the record names.
		offset int64
		cause  string
	}{
		{name: "a line past the resume point", cursor: withDeltas(3, uint64(4*lineLength)), offset: 3 * lineLength, cause: "not before offset"},
		{name: "a line in the bytes carried to be decoded", offset: 3*lineLength + 2, cause: "not before offset",
			cursor: func(t *testing.T, path string) *storev1.CursorState {
				cursor := withDeltas(3, uint64(3*lineLength))(t, path)
				cursor.Offset += 2
				cursor.Carry = []byte(ordinaryLine[:2])
				return cursor
			}},
		{name: "two lines at one offset", cursor: withDeltas(3, uint64(lineLength), 0), offset: 3 * lineLength, cause: "where the line before it does"},
		{name: "a line that is no keep-alive's", cursor: withDeltas(3, 0), offset: 0, cause: "not a keep-alive's"},
		{name: "a byte inside a line", cursor: withDeltas(3, 3), offset: 3, cause: "not a keep-alive's"},
		{name: "a message that carries no set", offset: 3 * lineLength, cause: "carries no set of lines",
			cursor: func(t *testing.T, path string) *storev1.CursorState {
				cursor := servedWithout(t, path, 3)
				cursor.Keepalive = &storev1.CursorKeepalive{}
				return cursor
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			path := transcriptOf(t, "okoo")
			tr, h, sink := primed(path, tc.cursor(t, path))

			// Act
			result := polled(t, tr)

			// Assert
			if len(h.primes) != 1 || h.primes[0] != linesOf(t, "oko") {
				t.Errorf("prefixes read = %q, want the whole one once", h.primes)
			}
			if got := statement(t, result.Next); got != "[1]" {
				t.Errorf("the advance says %s, want the lines the prefix holds", got)
			}
			record := requireOnceIn(t, errorsIn(t, sink), "keepalive-lines", "error")
			if record.Context["path"] != path || record.Context["offset"] != float64(tc.offset) || !strings.Contains(record.Message, tc.cause) {
				t.Errorf("record = %+v, want the file, offset %d and %q", record, tc.offset, tc.cause)
			}
		})
	}
}

func TestAWrongSetIsRecordedOnceThoughThePrefixReadFails(t *testing.T) {
	// Arrange: the stated line is wrong, and the file shrinks before the prefix
	// is read in its place.
	path := transcriptOf(t, "oko")
	tr, h, sink := primed(path, served(t, path, 2, 0))
	restarts := 0
	h.onRestart = func() {
		if restarts++; restarts == 2 {
			writeFile(t, path, linesOf(t, "o"))
		}
	}

	// Act
	_, err := tr.Poll()
	writeFile(t, path, linesOf(t, "oko"))
	result := polled(t, tr)

	// Assert
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("Poll error = %v, want the short read", err)
	}
	if got := errorsIn(t, sink); len(got) != 1 {
		t.Fatalf("errors = %v, want the wrong set recorded once", got)
	}
	if got := statement(t, result.Next); got != "[1]" {
		t.Fatalf("the retried advance says %s, want the lines the prefix holds", got)
	}
}

func TestAFailedReadOfTheStatedLinesIsRetriedAndNoViolation(t *testing.T) {
	broken := errors.New("input/output error")
	cases := []struct {
		name string
		// fail breaks the first poll's read of the lines, and mend undoes it.
		fail, mend func(t *testing.T, h *primerHandler, path string)
		want       error
	}{
		{name: "a failed read", want: broken,
			fail: func(_ *testing.T, h *primerHandler, _ string) { h.failure = broken },
			mend: func(_ *testing.T, h *primerHandler, _ string) { h.failure = nil }},
		{name: "a file that shrank since it was measured", want: io.ErrUnexpectedEOF,
			fail: func(t *testing.T, h *primerHandler, path string) {
				h.onRestart = func() { writeFile(t, path, "") }
			},
			mend: func(t *testing.T, h *primerHandler, path string) {
				h.onRestart = nil
				writeFile(t, path, linesOf(t, "kok"))
			}},
		{name: "a file that went away", want: os.ErrNotExist,
			fail: func(t *testing.T, h *primerHandler, path string) {
				h.onRestart = func() {
					if err := os.Rename(path, path+".away"); err != nil {
						t.Fatalf("moving the file away: %v", err)
					}
				}
			},
			mend: func(t *testing.T, h *primerHandler, path string) {
				h.onRestart = nil
				if err := os.Rename(path+".away", path); err != nil {
					t.Fatalf("moving the file back: %v", err)
				}
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			path := transcriptOf(t, "kok")
			tr, h, sink := primed(path, served(t, path, 2, 0))
			tc.fail(t, h, path)

			// Act
			_, err := tr.Poll()
			tc.mend(t, h, path)
			h.events = nil
			result := polled(t, tr)

			// Assert
			if !errors.Is(err, tc.want) {
				t.Errorf("Poll error = %v, want %v", err, tc.want)
			}
			if got := strings.Join(h.events, ","); got != "lines,handle" {
				t.Errorf("events of the retry = %s, want the lines read again", got)
			}
			if got := statement(t, result.Next); got != "[0 2]" {
				t.Errorf("the retried advance says %s, want [0 2]", got)
			}
			if got := errorsIn(t, sink); len(got) != 0 {
				t.Errorf("errors = %v, want none: a failed read proves nothing about the set", got)
			}
		})
	}
}

func TestAPrefixThatShrankIsNeverTakenForTheWholeSet(t *testing.T) {
	// Arrange
	path := transcriptOf(t, "oko")
	tr, h, _ := primed(path, servedWithout(t, path, 2))
	h.onRestart = func() { writeFile(t, path, linesOf(t, "o")) }

	// Act
	_, err := tr.Poll()

	// Assert
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("Poll error = %v, want the short read surfaced", err)
	}
	if slices.Contains(h.events, "handle") {
		t.Fatalf("events = %v, want nothing handled", h.events)
	}
}

// misplacingHandler is a Primer that names keep-alive lines of its own choosing.
type misplacingHandler struct {
	primerHandler
	names []int64
}

func (m *misplacingHandler) Handle(fr []Frame, ctx *Context) []*storev1.StoreEntry {
	entries := m.stubHandler.Handle(fr, ctx)
	ctx.KeepaliveLines = m.names
	return entries
}

func TestALineNamedOutsideItsBatchRejectsTheBatch(t *testing.T) {
	cases := []struct {
		name  string
		names []int64
	}{
		{name: "before the batch", names: []int64{0}},
		{name: "at the batch's end", names: []int64{3 * lineLength}},
		{name: "the same line twice", names: []int64{lineLength, lineLength}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			path := transcriptOf(t, "ooo")
			tr := New(path, JSONLCodec{}, &misplacingHandler{names: tc.names}, &Context{SessionID: "s1"}, testLog())
			tr.Restore(served(t, path, 1))

			// Act
			_, err := tr.Poll()

			// Assert
			if !errors.Is(err, ErrKeepaliveLineOutOfBatch) {
				t.Fatalf("Poll error = %v, want the batch rejected", err)
			}
		})
	}
}

// holdingPrimer is a Primer that defers a batch's last line once.
type holdingPrimer struct{ primerHandler }

func (h *holdingPrimer) Handle(fr []Frame, ctx *Context) []*storev1.StoreEntry {
	ctx.HeldOffset, ctx.HeldDeliveries = 0, 0
	if !ctx.HoldForced {
		last := fr[len(fr)-1]
		ctx.HeldOffset, ctx.HeldDeliveries = last.Offset, 1
		fr = fr[:len(fr)-1]
	}
	return h.primerHandler.Handle(fr, ctx)
}

func TestAHeldLineIsStatedOnceItIsConverted(t *testing.T) {
	// Arrange
	path := transcriptOf(t, "kk")
	tr := New(path, JSONLCodec{}, &holdingPrimer{}, &Context{SessionID: "s1"}, testLog())

	// Act
	first := polled(t, tr)
	firstSaid := statement(t, first.Next)
	tr.Commit(first)
	second := polled(t, tr)

	// Assert
	if firstSaid != "[0]" {
		t.Errorf("the advance to the held line says %s, want only the line before it", firstSaid)
	}
	if got := statement(t, second.Next); got != "[0 1]" {
		t.Errorf("the advance past the held line says %s, want both", got)
	}
}

func TestALineReaderReadsEachLineWhole(t *testing.T) {
	long := strings.Repeat("x", 3*lineReadBuffer) + "\n"
	text := "first\n" + long + "after\n" + strings.Repeat("y", 2*lineReadBuffer) + "\nlast\n"
	at := func(line string) int64 { return int64(strings.Index(text, line)) }
	cases := []struct {
		name  string
		lines []string
	}{
		{name: "the line at byte 0", lines: []string{"first\n"}},
		{name: "a line longer than the buffer", lines: []string{long}},
		{name: "lines that follow each other", lines: []string{"first\n", long, "after\n"}},
		{name: "a line past the buffered bytes", lines: []string{"after\n", "last\n"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			r := newLineReader("t.jsonl", strings.NewReader(text), int64(len(text)))
			for _, want := range tc.lines {
				// Act
				got, err := r.line(at(want))

				// Assert
				if err != nil || string(got) != want {
					t.Fatalf("line at %d = %d byte(s), %v; want the %d of it", at(want), len(got), err, len(want))
				}
			}
		})
	}
}

func TestALineThatHasNotEndedWhereTheReaderStartsIsAWrongLine(t *testing.T) {
	// Arrange
	r := newLineReader("t.jsonl", strings.NewReader("first\nsecond\n"), 9)

	// Act
	_, err := r.line(6)

	// Assert
	var impossible *StatedLineError
	if !errors.As(err, &impossible) || impossible.Offset != 6 {
		t.Fatalf("error = %v, want the line at 6 refused", err)
	}
}
