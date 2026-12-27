package tail

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"

	storev1 "zettel/proto/store/v1"
	"zettel/protohelpers/keepalivelines"
	"zettel/shim-claude-sidecar/internal/logging"
	"zettel/shim-claude-sidecar/internal/readmeter"
)

// keepalivelines.go — where a file's keep-alive lines begin (store.v1
// CursorKeepalive), so a restarted reader primes its handler from those lines
// and not from everything before its position.
//
// UNKNOWN IS NOT EMPTY. A tailer whose cursor was served without the set does
// not know it (a nil *keepaliveSet), and says nothing about it until it has read
// the whole prefix once.
//
// "UNCHANGED" IS SAID ONLY OF A SET THIS TAILER ITSELF HAD COMMITTED. A cursor
// it was handed may have been carried from an earlier spelling of the file's
// identity, under which the store keeps the set, so a tailer's first statement is
// always the whole set.

// keepaliveSet is where every keep-alive line before one position begins. It is
// never changed once made, so two results that hold the same one say the same.
type keepaliveSet struct {
	offsets []int64
	// wire is the set as a cursor carries it.
	wire *storev1.CursorKeepalive
}

// newKeepaliveSet makes the set of the lines that begin at offsets.
func newKeepaliveSet(offsets []int64) (*keepaliveSet, error) {
	lines, err := keepalivelines.Encode(offsets)
	if err != nil {
		return nil, err
	}
	return &keepaliveSet{offsets: offsets, wire: &storev1.CursorKeepalive{
		Statement: &storev1.CursorKeepalive_Lines{Lines: lines},
	}}, nil
}

// before is the part of the set before position. An unknown set stays unknown.
func (s *keepaliveSet) before(position int64) *keepaliveSet {
	if s == nil {
		return nil
	}
	kept := sort.Search(len(s.offsets), func(i int) bool { return s.offsets[i] >= position })
	if kept == len(s.offsets) {
		return s
	}
	part, err := newKeepaliveSet(s.offsets[:kept:kept])
	if err != nil {
		panic(fmt.Sprintf("tail: the first %d of a file's keep-alive lines are no valid set, though all of them are: %v", kept, err))
	}
	return part
}

// ErrKeepaliveLineOutOfBatch is returned when a handler names a keep-alive line
// outside the batch it was given, or names one twice. The set would say what
// this reader never read, so the batch is rejected as a producer defect.
var ErrKeepaliveLineOutOfBatch = errors.New("tail: handler named a keep-alive line outside the delivered batch")

// with is the set after a batch over [start,end) found the lines at `found`. A
// batch that found none leaves the same set, which is how "unchanged" is known.
func (s *keepaliveSet) with(found []int64, start, end int64) (*keepaliveSet, error) {
	if s == nil || len(found) == 0 {
		return s, nil
	}
	for _, offset := range found {
		if offset < start || offset >= end {
			return nil, fmt.Errorf("%w: line=%d batch=[%d,%d)", ErrKeepaliveLineOutOfBatch, offset, start, end)
		}
	}
	grown, err := newKeepaliveSet(append(s.offsets[:len(s.offsets):len(s.offsets)], found...))
	if err != nil {
		return nil, fmt.Errorf("%w: batch=[%d,%d): %w", ErrKeepaliveLineOutOfBatch, start, end, err)
	}
	return grown, nil
}

// noLines is the set of a file that starts over: known, and empty. A handler
// that is no Primer has no set.
func (t *Tailer) noLines() *keepaliveSet {
	if _, ok := t.handler.(Primer); !ok {
		return nil
	}
	none, err := newKeepaliveSet(nil)
	if err != nil {
		panic(fmt.Sprintf("tail: the empty set of keep-alive lines is not valid: %v", err))
	}
	return none
}

// StatedLineError is a stated keep-alive line that cannot be one. The set it came
// from is wrong, so nothing is concluded from it.
type StatedLineError struct {
	Offset int64
	Cause  error
}

func (e *StatedLineError) Error() string {
	return fmt.Sprintf("tail: the keep-alive line stated at offset %d is impossible: %v", e.Offset, e.Cause)
}

func (e *StatedLineError) Unwrap() error { return e.Cause }

// knownLines is the set before `start`: what the tailer knows, and where nothing
// stands before `start`, the empty set.
func (t *Tailer) knownLines(start int64) *keepaliveSet {
	if t.lines == nil && start <= 0 {
		return t.noLines()
	}
	return t.lines
}

// restoreLines takes the set a recovered cursor carries, or leaves it unknown.
func (t *Tailer) restoreLines(c *storev1.CursorState) {
	t.lines, t.stated, t.primed = nil, nil, false
	if _, ok := t.handler.(Primer); !ok || c.GetKeepalive() == nil {
		return
	}
	if c.GetKeepalive().GetLines() == nil {
		t.refuseStatedLines(c.GetOffset(), errors.New("the cursor's keep-alive message carries no set of lines"))
		return
	}
	// Every line of the set was converted, so it lies before the first byte still
	// to be decoded, and the carry begins there.
	offsets, err := keepalivelines.Decode(c.GetKeepalive().GetLines(), c.GetOffset()-int64(len(c.GetCarry())))
	if err != nil {
		t.refuseStatedLines(c.GetOffset(), err)
		return
	}
	t.lines = &keepaliveSet{offsets: offsets, wire: c.GetKeepalive()}
}

// refuseStatedLines records a violated invariant, once, and forgets the set, so
// the handler is primed from the whole prefix: the full answer, not a guess.
func (t *Tailer) refuseStatedLines(offset int64, cause error) {
	t.lines = nil
	t.log.With(logging.Context{Operation: "keepalive-lines", Path: t.path, FileID: t.fileID, Offset: logging.Off(offset), Level: "error"}).
		Log("the keep-alive lines the cursor states cannot be this file's, so everything before its position is read instead: {cause}", logging.Values{"cause": cause.Error()})
}

// linesBefore answers where the keep-alive lines before `start` begin, the
// offset of the first byte this poll decodes, and leaves a Primer handler
// knowing them. restarted says the file starts over with this poll. A handler
// that is no Primer needs nothing, and has no set.
func (t *Tailer) linesBefore(start int64, restarted bool) (*keepaliveSet, error) {
	primer, ok := t.handler.(Primer)
	if !ok {
		return nil, nil
	}
	if t.primed && !restarted {
		return t.lines, nil
	}
	// NOT PRIMED UNTIL THIS SUCCEEDS, OR ITS RESULT IS COMMITTED. A poll that
	// starts the file over leaves the committed position where it was, and a
	// handler that has forgotten the file must be primed for that one again.
	t.primed = false
	primer.Restart()
	if restarted {
		return t.noLines(), nil
	}
	if start <= 0 {
		// Kept, so that a later poll knows the same set and can call it unchanged.
		t.lines = t.knownLines(start)
		return t.lines, nil
	}
	if t.lines != nil {
		err := t.primeLines(primer, start)
		var impossible *StatedLineError
		switch {
		case err == nil:
			t.primed = true
			return t.lines, nil
		case !errors.As(err, &impossible):
			return nil, err
		}
		t.refuseStatedLines(impossible.Offset, impossible)
		primer.Restart()
	}
	found, err := t.prime(primer, start)
	if err != nil {
		return nil, err
	}
	if t.lines, err = newKeepaliveSet(found); err != nil {
		return nil, fmt.Errorf("tail: the keep-alive lines found before byte %d of %s: %w", start, t.path, err)
	}
	t.primed = true
	return t.lines, nil
}

// primeLines hands a Primer the keep-alive lines the tailer knows, all of which
// begin before `start`.
func (t *Tailer) primeLines(primer Primer, start int64) error {
	f, err := os.Open(t.path)
	if err != nil {
		return fmt.Errorf("tail: opening %s to prime its handler with %d keep-alive line(s): %w", t.path, len(t.lines.offsets), err)
	}
	defer f.Close()
	if err := primer.PrimeLines(t.lines.offsets, newLineReader(t.path, f, start).line, t.ctx); err != nil {
		return fmt.Errorf("tail: priming the handler of %s with %d keep-alive line(s): %w", t.path, len(t.lines.offsets), err)
	}
	t.log.With(logging.Context{Operation: "tailer-prime", Path: t.path, FileID: t.fileID, Offset: logging.Off(start)}).
		LogVerbose("handed the handler the {lines} keep-alive line(s) before the first delivered frame", logging.Values{"lines": len(t.lines.offsets)})
	return nil
}

// prime hands a Primer the file's bytes before `start`, and answers where the
// keep-alive lines among them begin.
func (t *Tailer) prime(primer Primer, start int64) ([]int64, error) {
	f, err := os.Open(t.path)
	if err != nil {
		return nil, fmt.Errorf("tail: opening %s to prime its handler with the %d byte(s) before the first delivered frame: %w", t.path, start, err)
	}
	defer f.Close()
	prefix := &countingReader{r: readmeter.Reader(t.path, io.NewSectionReader(f, 0, start))}
	t.ctx.KeepaliveLines = nil
	err = primer.Prime(prefix, t.ctx)
	found := t.ctx.KeepaliveLines
	t.ctx.KeepaliveLines = nil
	if err == nil && prefix.n != start {
		// The file shrank since it was measured. What was read is not the whole
		// prefix, so the lines found in it are not the whole set.
		err = fmt.Errorf("the prefix ended after %d byte(s): %w", prefix.n, io.ErrUnexpectedEOF)
	}
	if err != nil {
		return nil, fmt.Errorf("tail: priming the handler of %s with the %d byte(s) before the first delivered frame: %w", t.path, start, err)
	}
	t.log.With(logging.Context{Operation: "tailer-prime", Path: t.path, FileID: t.fileID, Offset: logging.Off(start)}).
		LogVerbose("handed the handler the {start} byte(s) before the first delivered frame", logging.Values{"start": start})
	return found, nil
}

// StateLines says on a result's cursor what is known of the keep-alive lines
// before it: the set, or that it is the one this tailer last had committed. An
// unknown set is not mentioned.
//
// Poll does it for every result that changes something. A caller that writes one
// that changes nothing calls it first, because every written cursor owes the
// store what is known.
func (t *Tailer) StateLines(r *PollResult) {
	if r.lines == nil {
		return
	}
	if r.lines == t.stated {
		r.Next.Keepalive = &storev1.CursorKeepalive{Statement: &storev1.CursorKeepalive_Unchanged{Unchanged: &storev1.CursorKeepaliveUnchanged{}}}
		return
	}
	r.Next.Keepalive = r.lines.wire
	// The store may take this statement and its answer be lost. Until the result
	// is committed there is then no set to call unchanged.
	t.stated = nil
}

// commitLines follows a committed result. The result's cursor then carries the
// set itself, as the store would serve it, because the reader keeps that cursor
// to resume the file from within this process.
func (t *Tailer) commitLines(r PollResult) {
	if r.Next.GetKeepalive() != nil {
		t.stated = r.lines
	}
	t.lines, t.primed = r.lines, r.primed
	if r.lines != nil {
		r.Next.Keepalive = r.lines.wire
	}
}

// lineReadBuffer is how much is read at a time while reading single lines. The
// lines of one keep-alive stand together, so a read serves several, and what it
// takes past the last one is wasted.
const lineReadBuffer = 8 << 10

// lineReader reads single lines of a file, all before `end`, by where they begin.
type lineReader struct {
	path string
	src  io.ReaderAt
	end  int64
	buf  *bufio.Reader
	// next is the offset of the next byte buf yields.
	next int64
}

func newLineReader(path string, src io.ReaderAt, end int64) *lineReader {
	return &lineReader{path: path, src: src, end: end, buf: bufio.NewReaderSize(nil, lineReadBuffer), next: -1}
}

// line reads the line that begins at offset, with its newline. A line that has
// not ended at `end` is a StatedLineError. A file that ends before `end` shrank
// since it was measured, which is a failed read like any other.
func (r *lineReader) line(offset int64) ([]byte, error) {
	if skip := offset - r.next; skip >= 0 && skip <= int64(r.buf.Buffered()) {
		if _, err := r.buf.Discard(int(skip)); err != nil {
			return nil, fmt.Errorf("tail: passing over %d buffered byte(s) of %s: %w", skip, r.path, err)
		}
	} else {
		r.buf.Reset(readmeter.Reader(r.path, io.NewSectionReader(r.src, offset, r.end-offset)))
	}
	line, err := r.buf.ReadBytes('\n')
	r.next = offset + int64(len(line))
	switch {
	case err == nil:
		return line, nil
	case errors.Is(err, io.EOF) && r.next == r.end:
		return nil, &StatedLineError{Offset: offset, Cause: fmt.Errorf("it has not ended at offset %d, where this reader starts", r.end)}
	case errors.Is(err, io.EOF):
		return nil, fmt.Errorf("tail: %s ended at offset %d inside the line at %d: %w", r.path, r.next, offset, io.ErrUnexpectedEOF)
	default:
		return nil, fmt.Errorf("tail: reading the line at offset %d of %s: %w", offset, r.path, err)
	}
}

// countingReader counts the bytes read through it.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
