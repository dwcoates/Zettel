package tail

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"syscall"

	storev1 "zettel/proto/store/v1"
	"zettel/shim-claude-sidecar/internal/disk"
	"zettel/shim-claude-sidecar/internal/logging"
	"zettel/shim-claude-sidecar/internal/readmeter"
)

// MaxBatchBytes bounds one Poll's physical read, and so the bytes ONE store
// write carries: a huge appended chunk (or a full re-read after truncation) is
// drained across several bounded batches rather than one unbounded allocation
// (§7.2 "bounded reads").
//
// IT IS ALSO A BOUND ON HOW LONG ONE WRITE HOLDS THE STORE. Every batch is one
// store transaction on its single write slot, so a batch sized by what the file
// happened to hold was a write sized by the file: a 4 MiB read of a growing
// test log became one 4 MiB delta row, and a transcript's backlog one
// transaction of hundreds of rows (one such write held the store 163s on
// 2026-09-23 while every other writer waited). A file with more to say than
// one batch reports PollResult.More, and the reader polls it again on the same
// tick, so the bound costs latency nothing.
const MaxBatchBytes = 1 << 20

// MaxBatchFrames bounds how many frames ONE batch hands its handler, and so
// how many rows one store write carries. Frames past it are left unread: the
// cursor stops at the first of them and the next poll starts there.
const MaxBatchFrames = 128

// Tailer is the Layer-1 cursored reader for ONE file: on each Poll it stats the
// file, detects truncation/rotation, reads appended bytes (bounded), frames them
// via its codec, and hands them to its handler. It holds the committed cursor in
// memory; the caller commits a batch's advance only after the store acks it, so a
// crash re-reads and dedup absorbs the overlap (§7.3 exactly-once).
type Tailer struct {
	path      string
	codec     Codec
	handler   Handler
	ctx       *Context
	log       *logging.Bound
	maxRead   int
	maxFrames int

	// committed cursor state
	fileID  string
	offset  int64
	carry   []byte
	records int64

	// lastSize is the file's size as of the last SUCCESSFUL poll, and sized
	// says a poll ever observed one. Together with the committed offset they
	// answer the only question a vanished file leaves open: was there anything
	// past the offset that went with it? A tailer that never polled cannot
	// answer, which is why the boolean exists rather than a zero sentinel.
	lastSize int64
	sized    bool

	// heldThrough is where the last complete frame of the batch that held one
	// ended: a complete record past it is what the hold was waiting for. It
	// means something only while a frame is held (HoldStands).
	heldThrough int64

	// primed says a Primer handler knows everything the file said before the
	// committed position (Primer). It reads every byte after that point itself,
	// until the file starts over.
	primed bool
	// lines is where the keep-alive lines before the committed position begin,
	// nil when that is not known. stated is the set the store took from this
	// tailer's own last statement of one, nil when there is none to rely on
	// (keepalivelines.go).
	lines, stated *keepaliveSet
}

// New builds a Tailer over path with the given codec, handler, and attribution
// context. A recovered cursor (from the store) may be applied via Restore.
func New(path string, codec Codec, h Handler, ctx *Context, log *logging.Bound) *Tailer {
	if ctx == nil {
		ctx = &Context{Path: path}
	}
	ctx.Path = path
	log.With(logging.Context{Operation: "tailer-new", Path: path}).LogVerbose("constructing tailer codec={codec} handler={handler}", logging.Values{"codec": fmt.Sprintf("%T", codec), "handler": fmt.Sprintf("%T", h)})
	return &Tailer{path: path, codec: codec, handler: h, ctx: ctx, log: log, maxRead: MaxBatchBytes, maxFrames: MaxBatchFrames}
}

// Restore seeds the committed cursor from a recovered CursorState (§7.3 startup
// recovery). Only offset/carry/file_id are restored; the record counter resumes
// from 0 (progress counts are advisory, not durable).
func (t *Tailer) Restore(c *storev1.CursorState) {
	if c == nil {
		t.log.With(logging.Context{Operation: "tailer-restore", Path: t.path}).LogVerbose("no recovered cursor supplied", nil)
		return
	}
	t.fileID = c.GetFileId()
	t.offset = c.GetOffset()
	t.carry = append([]byte(nil), c.GetCarry()...)
	t.ctx.FileID = t.fileID
	t.restoreLines(c)
	t.log.With(logging.Context{Operation: "tailer-restore", Path: t.path, FileID: t.fileID, Offset: logging.Off(t.offset)}).
		LogVerbose("restored cursor carry_bytes={carry_length}", logging.Values{"carry_length": len(t.carry)})
}

// PollResult is one batch: the records to write plus the cursor advance to
// commit atomically with them. Changed is false when the batch is nothing to
// write: the file had no new bytes, or every frame it did have was deferred by
// the handler and so neither produced a record nor moved the cursor.
type PollResult struct {
	Entries []*storev1.StoreEntry
	Next    *storev1.CursorState
	Records int64
	Changed bool
	// From is where the batch was read from: the committed offset, or 0 for a
	// file that was replaced or cut short.
	From int64
	// LastTimestamp is the vendor's own `timestamp` on the last record of the batch
	// that carries one, as written; empty when none does.
	LastTimestamp string
	// More reports that the batch stopped at a BOUND (MaxBatchBytes or
	// MaxBatchFrames) with bytes still unread past its cursor, so the reader may
	// poll the file again at once rather than when it next changes. It is
	// never set for a batch the handler HELD a frame in: a hold waits for the
	// next line on purpose, and an immediate re-poll would force it early.
	More bool
	// Retired is the upsert keys the handler found this batch's records no
	// longer convert to (Context.Retired), in record order.
	Retired []string

	// lines is where the keep-alive lines before Next's position begin, nil when
	// that is not known or the handler is no Primer. primed is Tailer.primed once
	// this result is committed.
	lines  *keepaliveSet
	primed bool
}

// LastSize returns the file size seen by the last successful poll, and whether
// any poll ever saw one.
func (t *Tailer) LastSize() (int64, bool) { return t.lastSize, t.sized }

// FileID returns the tailer's last-known "volume:inode" identity (empty until first Poll).
func (t *Tailer) FileID() string { return t.fileID }

// Poll reads any appended bytes and returns the resulting batch WITHOUT mutating
// the committed cursor. The caller writes Entries+Next to the store, then calls
// Commit(result) on a successful ack.
//
// A POLL THAT FINDS NOTHING AND MOVES NOTHING IS NO EVENT, and records
// nothing: the sidecar polls every session's transcript on a timer, and the
// start-and-nothing pair it recorded on each was its most frequent record
// (2026-10-15). A poll that decodes bytes, or moves the cursor, is recorded.
func (t *Tailer) Poll() (PollResult, error) {
	fi, err := os.Stat(t.path)
	if err != nil {
		return PollResult{}, err
	}
	fileID, err := statID(t.path, fi)
	if err != nil {
		return PollResult{}, err
	}
	size := fi.Size()
	t.lastSize, t.sized = size, true

	offset, carry, records := t.offset, t.carry, t.records
	restarted := false
	switch {
	case t.fileID != "" && fileID != t.fileID:
		t.log.With(logging.Context{Operation: "rotation", Path: t.path, FileID: fileID, Offset: logging.Off(0)}).
			Log("file_id {previous_file_id} -> {file_id}, resetting cursor to 0", logging.Values{"previous_file_id": t.fileID, "file_id": fileID})
		offset, carry, records, restarted = 0, nil, 0, true
	case size < offset:
		// Unlike a rotation, a truncation destroys bytes IN PLACE: anything
		// appended past the committed offset before it is unrecoverable, and
		// everything re-read from 0 leans on store dedup not to duplicate.
		t.log.With(logging.Context{Operation: "truncation", Path: t.path, FileID: fileID, Level: "warn"}).Log("size {size} < offset {offset}, resetting cursor to 0; bytes past the committed offset are unrecoverable", logging.Values{"size": size, "offset": offset})
		offset, carry, records, restarted = 0, nil, 0, true
	}

	if size <= offset {
		// No new bytes; still surface the (possibly reset) cursor so file_id and
		// a truncation reset commit.
		result := PollResult{
			Next:    &storev1.CursorState{FileId: fileID, Path: t.path, Offset: offset, Carry: carry},
			Records: records,
			Changed: offset != t.offset || fileID != t.fileID,
			From:    offset,
			lines:   t.knownLines(offset - int64(len(carry))),
			primed:  t.primed && !restarted,
		}
		if restarted {
			result.lines = t.noLines()
		}
		t.ctx.FileID = fileID
		if result.Changed {
			t.StateLines(&result)
			t.log.With(logging.Context{Operation: "tailer-poll", Path: t.path, FileID: fileID, Offset: logging.Off(offset)}).
				LogVerbose("poll no-new-bytes size={size} cursor_changed={changed}", logging.Values{"size": size, "changed": result.Changed})
		}
		return result, nil
	}

	toRead := size - offset
	bounded := false
	if toRead > int64(t.maxRead) {
		toRead = int64(t.maxRead)
		bounded = true
	}
	buf := make([]byte, toRead)
	if err := readAt(t.path, buf, offset); err != nil {
		return PollResult{}, err
	}

	full := append(append([]byte(nil), carry...), buf...)
	frames, newCarry := t.codec.Decode(full, offset-int64(len(carry)))
	newOffset := offset + toRead
	if len(frames) > t.maxFrames {
		// THE BATCH STOPS AT THE FIRST FRAME PAST THE BOUND, and the cursor with
		// it: that frame's first byte is where the next poll starts, so nothing
		// is skipped and the carry — every byte of which follows the kept
		// frames — is re-read rather than carried.
		t.log.With(logging.Context{Operation: "tailer-bound", Path: t.path, FileID: fileID, Offset: logging.Off(frames[t.maxFrames].Offset)}).
			LogVerbose("batch bounded at {max_frames} of {frames_length} decoded frame(s); the rest are read by the next poll", logging.Values{"max_frames": t.maxFrames, "frames_length": len(frames)})
		newOffset = frames[t.maxFrames].Offset
		newCarry = nil
		frames = frames[:t.maxFrames]
		bounded = true
	} else if bounded {
		t.log.With(logging.Context{Operation: "tailer-bound", Path: t.path, FileID: fileID, Offset: logging.Off(newOffset)}).
			LogVerbose("batch bounded at {to_read} byte(s) with {unread} unread past it; the rest are read by the next poll", logging.Values{"to_read": toRead, "unread": size - newOffset})
	}
	for _, f := range frames {
		if f.Obj != nil {
			records++
		}
	}

	// Fill the counters the handler reports (totals through this batch).
	t.ctx.RecordsObserved = records
	t.ctx.BytesObserved = newOffset
	t.ctx.FileID = fileID
	// The tailer can re-read any byte it has not committed past, so it can hand
	// held frames back (Context, "the hold").
	t.ctx.Redelivers = true
	// A frame already held once is being REDELIVERED: this delivery is forced,
	// and the handler must convert it whatever the evidence.
	t.ctx.HoldForced = t.ctx.HeldDeliveries > 0
	forced := t.ctx.HoldForced
	start := offset - int64(len(carry))
	lines, err := t.linesBefore(start, restarted)
	if err != nil {
		return PollResult{}, err
	}
	// A batch's retirements are its own: a stale list from the last Handle
	// would retire rows on behalf of records this batch never converted.
	t.ctx.Retired, t.ctx.KeepaliveLines = nil, nil
	entries := t.handler.Handle(frames, t.ctx)
	retired, found := t.ctx.Retired, t.ctx.KeepaliveLines
	t.ctx.Retired, t.ctx.KeepaliveLines = nil, nil
	held := t.ctx.HeldDeliveries > 0
	t.heldThrough = newOffset - int64(len(newCarry))
	newOffset, newCarry, records, err = t.applyHold(frames, forced, start, newOffset, newCarry, records)
	if err != nil {
		return PollResult{}, err
	}

	if lines, err = lines.with(found, start, newOffset); err != nil {
		return PollResult{}, err
	}

	result := PollResult{
		Entries: entries,
		Next:    &storev1.CursorState{FileId: fileID, Path: t.path, Offset: newOffset, Carry: newCarry},
		Records: records,
		// A batch whose every frame was held moves neither the cursor nor the
		// store, so it is not a change to write: the next poll re-reads those
		// same bytes. Only when the first of them began in the carry does the
		// cursor move, back to that frame's first byte.
		Changed:       newOffset != t.offset || fileID != t.fileID || len(entries) > 0,
		From:          offset,
		LastTimestamp: lastTimestamp(frames, newOffset),
		More:          bounded && !held,
		Retired:       retired,
		lines:         lines,
		primed:        true,
	}
	if result.Changed {
		t.StateLines(&result)
	}
	t.log.With(logging.Context{Operation: "tailer-poll", Path: t.path, FileID: fileID, Offset: logging.Off(result.Next.GetOffset())}).
		LogVerbose("poll decoded frames={frames_length} entries={entries_length} read_bytes={to_read} carry_bytes={next_carry_length} held_deliveries={held_deliveries} changed={changed} more={more}", logging.Values{"frames_length": len(frames), "entries_length": len(entries), "to_read": toRead, "next_carry_length": len(result.Next.GetCarry()), "held_deliveries": t.ctx.HeldDeliveries, "changed": result.Changed, "more": result.More})
	return result, nil
}

// lastTimestamp is the `timestamp` of the last frame before end that carries one.
// A held frame is past end: it is delivered again, and belongs to that batch.
func lastTimestamp(frames []Frame, end int64) string {
	for _, f := range slices.Backward(frames) {
		if stamp, _ := f.Obj["timestamp"].(string); stamp != "" && f.Offset < end {
			return stamp
		}
	}
	return ""
}

// ErrHoldOutOfBatch is returned when a handler holds an offset outside the
// batch it was just given. Honoring it would rewind the cursor over records
// already converted, or leave it ahead of the frame it claims to hold; both
// silently lose or duplicate records, so the batch is REJECTED as a producer
// defect rather than obeyed or quietly ignored.
var ErrHoldOutOfBatch = errors.New("tail: handler held an offset outside the delivered batch")

// applyHold rolls the batch's cursor advance back to the offset the handler
// held, so the committed cursor NEVER moves past a frame that was not
// converted. The held bytes are re-read (and redelivered) on the next poll, and
// a restart from the committed cursor re-reads them too — which is the whole
// point: an unsettled record survives a crash mid-hold.
//
// THE HOLD IS BOUNDED TO ONE REDELIVERY. `forced` is the state the handler was
// given: on a forced delivery the record's meaning is as settled as it will
// ever get, so a hold that survives it is refused and the cursor advances past
// the frame. A record held forever is a record never stored.
//
// The batch begins at `start`, where the carried bytes do: the held frame may be
// the line the carry began, and the cursor then goes back to that line's first
// byte.
//
// The carry is dropped with the rewind: a carried byte is either consumed by a
// frame of this batch or part of the held frame, which is re-read whole.
func (t *Tailer) applyHold(frames []Frame, forced bool, start, newOffset int64, newCarry []byte, records int64) (int64, []byte, int64, error) {
	if t.ctx.HeldDeliveries <= 0 {
		return newOffset, newCarry, records, nil
	}
	held := t.ctx.HeldOffset
	if held < start || held >= newOffset {
		t.log.With(logging.Context{Operation: "hold-out-of-batch", Path: t.path, Level: "error", Offset: logging.Off(held)}).Log(
			"handler held offset {held} outside this batch's [{batch_start},{new_offset}); the batch is rejected as a producer defect", logging.Values{"held": held, "batch_start": start, "new_offset": newOffset})
		t.ctx.HeldOffset, t.ctx.HeldDeliveries, t.ctx.HoldForced = 0, 0, false
		return 0, nil, 0, fmt.Errorf("%w: held=%d batch=[%d,%d)", ErrHoldOutOfBatch, held, start, newOffset)
	}
	if forced {
		// The redelivery already happened and the handler held again. The bound
		// is the whole reason the hold is safe, so it is enforced here rather
		// than trusted to the handler.
		t.log.With(logging.Context{Operation: "hold-exhausted", Path: t.path, Level: "warn", Offset: logging.Off(held)}).Log(
			"handler held offset {held} again on its forced redelivery; the hold is refused and the cursor advances to {new_offset}", logging.Values{"held": held, "new_offset": newOffset})
		t.ctx.HeldOffset, t.ctx.HeldDeliveries, t.ctx.HoldForced = 0, 0, false
		return newOffset, newCarry, records, nil
	}
	for _, f := range frames {
		if f.Obj != nil && f.Offset >= held {
			records--
		}
	}
	// Re-report the totals as of the rewind, so the next Handle sees the counts
	// for what has actually been converted.
	t.ctx.RecordsObserved, t.ctx.BytesObserved = records, held
	t.log.With(logging.Context{Operation: "tailer-hold", Path: t.path, Offset: logging.Off(held)}).Log(
		"held deliveries={held_deliveries} rewinding cursor from={new_offset} to={held}; the next delivery is forced", logging.Values{"held_deliveries": t.ctx.HeldDeliveries, "new_offset": newOffset, "held": held})
	return held, nil, records, nil
}

// HoldStands reports that a frame is held and that nothing has been written
// which could settle it: no complete record follows it yet. The held frame's
// one redelivery is forced whatever the evidence, so a change that brought none
// (a record still being written, a touched file) must not use it up. A file
// that was replaced, was cut short or cannot be read answers false, and the
// poll that follows states what became of it.
func (t *Tailer) HoldStands() bool {
	if t.ctx.HeldDeliveries <= 0 {
		return false
	}
	fi, err := os.Stat(t.path)
	if err != nil {
		return false
	}
	if fileID, err := statID(t.path, fi); err != nil || fileID != t.fileID {
		return false
	}
	unread := fi.Size() - t.heldThrough
	if unread < 0 || unread > int64(t.maxRead) {
		return false
	}
	if unread == 0 {
		return true
	}
	buf := make([]byte, unread)
	if err := readAt(t.path, buf, t.heldThrough); err != nil {
		return false
	}
	frames, _ := t.codec.Decode(buf, t.heldThrough)
	return len(frames) == 0
}

// Commit advances the committed cursor to a polled result (call only after the
// store has durably accepted the batch).
func (t *Tailer) Commit(r PollResult) {
	t.log.With(logging.Context{Operation: "tailer-commit", Path: t.path}).LogVerbose("commit requested next_present={has_next} records={records}", logging.Values{"has_next": r.Next != nil, "records": r.Records})
	if r.Next != nil {
		t.fileID = r.Next.GetFileId()
		t.offset = r.Next.GetOffset()
		t.carry = append([]byte(nil), r.Next.GetCarry()...)
		t.commitLines(r)
	}
	t.records = r.Records
	t.log.With(logging.Context{Operation: "tailer-commit", Path: t.path, FileID: t.fileID, Offset: logging.Off(t.offset)}).
		LogVerbose("cursor committed carry_bytes={carry_length}", logging.Values{"carry_length": len(t.carry)})
}

// readAt reads len(buf) bytes at off from path.
func readAt(path string, buf []byte, off int64) error {
	return withFile(path, func(f io.ReaderAt) error { return readFileAt(f, path, buf, off) })
}

// withFile hands read the open file at path, and closes it after.
func withFile(path string, read func(f io.ReaderAt) error) (err error) {
	f, openErr := os.Open(path)
	if openErr != nil {
		return openErr
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("tail: close %s after reading it: %w", path, closeErr))
		}
	}()
	return read(f)
}

// readFileAt reads len(buf) bytes at off from f, the open file at path, and
// counts them. Bytes past the file's end are left as they are.
func readFileAt(f io.ReaderAt, path string, buf []byte, off int64) error {
	n, err := f.ReadAt(buf, off)
	readmeter.Add(path, n)
	if err != nil && err != io.EOF {
		return fmt.Errorf("tail: reading %d bytes at %d from %s: %w", len(buf), off, path, err)
	}
	return nil
}

// statID returns the "volume:inode" identity used to detect rotation. The
// volume is named by volumeKey, which keeps it the same across reboots.
func statID(path string, fi os.FileInfo) (string, error) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		// Fallback (non-unix): size+mtime is a coarse identity. The sidecar only
		// targets unix, so this path is effectively unreachable.
		return fmt.Sprintf("nosys:%d:%d", fi.Size(), fi.ModTime().UnixNano()), nil
	}
	volume, err := volumeKey(path, st)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s:%d", volume, uint64(st.Ino)), nil
}

// inodeOf answers the inode an identity names: what follows its last colon,
// in this spelling and in every earlier "<volume>:<inode>" one.
func inodeOf(fileID string) (string, bool) {
	i := strings.LastIndexByte(fileID, ':')
	if i < 0 || i == len(fileID)-1 {
		return "", false
	}
	return fileID[i+1:], true
}

// Rekey answers the identity a stored cursor's file holds NOW, when that is a
// different spelling of the same file: `path` still names a file whose inode is
// the one `fileID` names, but its volume is spelled differently. That is a
// cursor written under an earlier spelling of the volume — darwin's st_dev,
// which moved at every reboot — and the position it holds is still this
// file's. Anything else (the file gone, a different inode, the identity
// unchanged) is not a re-keying, and ok is false.
func Rekey(fileID, path string) (current string, ok bool, err error) {
	inode, parsed := inodeOf(fileID)
	if !parsed {
		return "", false, nil
	}
	current, err = Identity(path)
	if err != nil {
		if disk.Gone(err) {
			return "", false, nil
		}
		return "", false, err
	}
	if current == fileID {
		return "", false, nil
	}
	if now, _ := inodeOf(current); now != inode {
		return "", false, nil
	}
	return current, true, nil
}

// Handler returns the handler this tailer drives, so the reader can ask it for
// something only a converter can spell (a LOST run's terminal, say).
func (t *Tailer) Handler() Handler { return t.handler }

// Offset returns the committed read position.
func (t *Tailer) Offset() int64 { return t.offset }

// Context returns the attribution the tailer hands its handler on every batch.
// It is the reader's own statement of whose work this file is, exposed so the
// seam's callers can assert what was resolved rather than re-deriving it.
func (t *Tailer) Context() *Context { return t.ctx }

// Identity answers a path's stable file identity — the same "volume:inode"
// spelling a tailer stamps onto CursorState.file_id.
//
// IT IS EXPORTED SO THERE IS ONE SPELLING. The cursor's identity is what
// survives the vendor's renames, so the reader has to be able to ask a path for
// it before it has a tailer — and a second, privately-computed spelling of the
// same thing is exactly how a cursor stops matching the file it belongs to.
func Identity(path string) (string, error) {
	fileID, _, err := Examine(path)
	return fileID, err
}

// Examine answers a path's identity (Identity) and the stat it was read from,
// for a caller that also needs the file's size or mtime and must not pair one
// file's identity with another's size.
func Examine(path string) (string, os.FileInfo, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", nil, fmt.Errorf("tail: reading the identity of %s: %w", path, err)
	}
	fileID, err := statID(path, fi)
	if err != nil {
		return "", nil, err
	}
	return fileID, fi, nil
}
