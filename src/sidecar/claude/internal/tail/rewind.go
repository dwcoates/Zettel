package tail

import (
	"encoding/json"
	"io"

	"zettel/shim-claude-sidecar/internal/backward"
	"zettel/shim-claude-sidecar/internal/logging"
)

// DefaultRewindWindow bounds the boot rewind's backward scan. One turn of a
// transcript is far smaller than this; the bound exists so the scan costs a
// constant, known amount however large the file has grown.
const DefaultRewindWindow = 4 << 20

// rewindPiece is how much of the window the scan reads first. The turn in
// progress mostly begins close before the cursor: over the 618 transcripts that
// had changed within an hour (2026-12-24), reading backward from this size read
// 168 MB where reading every window whole read 836 MB.
const rewindPiece = 64 << 10

// RewindToTurnStart moves the RESTORED cursor back to the first record of the
// in-progress turn. It is called at most ONCE per tailer, by the watch that
// built the tailer and before its first read.
//
// WHY A RESTORED CURSOR IS REWOUND AT ALL. The cursor is exactly-once for BYTES,
// but a converter's joins are in-memory and every tailer is built with a new
// converter, after a restart, a store outage or a rename alike: a tool result
// whose call an earlier converter read has no open call to settle, and the turn
// it belongs to is half-converted. Re-reading the in-progress turn re-warms those joins. It is
// free to do so because every record mints a DETERMINISTIC write_id from its
// source coordinates, so the re-emitted records are absorbed by the store as
// the same success arm rather than duplicated.
//
// IT IS ONE BOUNDED BACKWARD SCAN, NEVER A PER-RECORD SEARCH: at most
// `window` bytes ending at the committed offset are read, each once and from the
// cursor back only as far as the LAST record satisfying isTurnStart, which is the
// rewind target (lastTurnStart). When the
// window holds no turn start the cursor is left exactly where the store put it
// — reading from an arbitrary older position would be worse than not rewinding.
//
// THE STORE'S CURSOR ROW IS NOT REWRITTEN. Only this reader's in-memory
// position moves; the next successful batch advances the durable cursor
// normally.
func (t *Tailer) RewindToTurnStart(window int64, isTurnStart func(map[string]any) bool) bool {
	bound := t.log.With(logging.Context{Operation: "boot-rewind", Path: t.path, FileID: t.fileID, Offset: logging.Off(t.offset)})
	if isTurnStart == nil {
		panic("tail: RewindToTurnStart requires a turn-start predicate")
	}
	if t.offset <= 0 {
		bound.LogVerbose("no rewind: the file is already read from its start", nil)
		return false
	}
	if window <= 0 {
		window = DefaultRewindWindow
	}
	start := t.offset - window
	if start < 0 {
		start = 0
	}
	var target int64
	var found bool
	if err := withFile(t.path, func(f io.ReaderAt) (err error) {
		target, found, err = lastTurnStart(f, t.path, start, t.offset, rewindPiece, isTurnStart)
		return err
	}); err != nil {
		// A file that cannot be read here is not a reason to guess a position:
		// the cursor stays where the store put it and the ordinary poll path
		// reports the read failure with its own context.
		bound.With(logging.Context{Level: "warn"}).Log("no rewind: reading the rewind window failed: {cause}", logging.Values{"cause": err.Error()})
		return false
	}
	if !found {
		// BENIGN NORMAL RESUME — debug, not warn, matching the sibling no-rewind
		// outcome above (already read from start). No turn start in the window is
		// the deliberate, correct path: the store's cursor stands because reading
		// from an arbitrary older position would be worse. A rewind that actually
		// moves the cursor stays info below (it is a state change). This fires
		// for every such file at boot and flooded a cold re-scan's strict harvest at
		// warn for a decision that was correct.
		bound.LogVerbose(
			"no rewind: no turn start within the {buf_length}-byte window ending at offset {cursor_offset}; resuming at the store's cursor", logging.Values{"buf_length": t.offset - start, "cursor_offset": t.offset})
		return false
	}
	t.log.With(logging.Context{Operation: "boot-rewind", Path: t.path, FileID: t.fileID, Offset: logging.Off(target)}).Log(
		"rewound the restored cursor from offset {cursor_offset} to the in-progress turn's first record at offset {target}; its records re-emit with identical write_ids", logging.Values{"cursor_offset": t.offset, "target": target})
	t.offset = target
	// Every carried byte belongs to a line at or after the old offset, so it is
	// re-read whole by the rewound position.
	t.carry = nil
	t.records = 0
	t.lines = t.lines.before(target)
	return true
}

// lastTurnStart finds the offset of the LAST line within [start, end) of f, the
// open file at path, that satisfies isTurnStart. It reads backward from end,
// `piece` bytes first, and stops at the first turn start it meets, which is the
// last one (backward.Lines). A line that is no JSON object is passed over.
func lastTurnStart(f io.ReaderAt, path string, start, end, piece int64, isTurnStart func(map[string]any) bool) (target int64, found bool, err error) {
	read := func(buf []byte, off int64) error { return readFileAt(f, path, buf, off) }
	err = backward.Lines(read, start, end, piece, func(at int64, line []byte) (bool, error) {
		var obj map[string]any
		if json.Unmarshal(line, &obj) != nil || !isTurnStart(obj) {
			return false, nil
		}
		target, found = at, true
		return true, nil
	})
	return target, found, err
}

// IsUserPromptRecord reports whether a transcript record is the first record of
// a turn: a REAL user prompt (ruling R-S3), meaning a `type: "user"` line
// carrying PROSE that is neither a tool_result carrier nor a compaction summary.
//
// The distinctions are all structural rather than semantic:
//
//   - a tool_result carrier's content is an array whose blocks are typed
//     `tool_result`, while a real prompt is either a bare string or an array
//     carrying at least one text block;
//   - `isMeta` records are the harness's own bookkeeping;
//   - a COMPACTION SUMMARY is spelled `isCompactSummary: true`, and it is a
//     `user` record carrying prose in exactly the shape a prompt does. It is
//     the machine's own writing-down of the conversation so far, not a person
//     asking for something, and treating it as a turn start rewound the reader
//     to the summary line instead of to the prompt whose turn is genuinely
//     in progress — re-warming none of the joins the rewind exists for.
//
// A KEEP-ALIVE PROMPT DOES COUNT. It is a real user prompt with a marker in its
// first text block; the marker decides whether the turn's records are STORED,
// not whether a turn began.
func IsUserPromptRecord(obj map[string]any) bool {
	if kind, _ := obj["type"].(string); kind != "user" {
		return false
	}
	if meta, ok := obj["isMeta"].(bool); ok && meta {
		return false
	}
	if summary, ok := obj["isCompactSummary"].(bool); ok && summary {
		return false
	}
	message, ok := obj["message"].(map[string]any)
	if !ok {
		return false
	}
	switch content := message["content"].(type) {
	case string:
		return content != ""
	case []any:
		for _, raw := range content {
			block, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if kind, _ := block["type"].(string); kind == "text" {
				return true
			}
		}
		return false
	default:
		return false
	}
}
