// Package keepalivelines turns the offsets of a file's keep-alive lines into
// store.v1.CursorKeepaliveLines and back.
//
// THE SIDECAR AND THE STORE SHARE IT, so what one sends is judged by the rule
// the other reads it by: ascending, and before the cursor's own offset.
package keepalivelines

import (
	"fmt"

	storev1 "zettel/proto/store/v1"
)

// Encode states offsets as the message carries them. Offsets that are negative
// or not strictly ascending are refused: the message has no way to say them.
func Encode(offsets []int64) (*storev1.CursorKeepaliveLines, error) {
	lines := &storev1.CursorKeepaliveLines{}
	if len(offsets) == 0 {
		return lines, nil
	}
	lines.OffsetDeltas = make([]uint64, len(offsets))
	var before int64
	for i, offset := range offsets {
		if offset < 0 || (i > 0 && offset <= before) {
			return nil, fmt.Errorf("keepalivelines: offset %d at index %d does not follow %d; the lines of a file begin at ascending offsets", offset, i, before)
		}
		lines.OffsetDeltas[i] = uint64(offset - before)
		before = offset
	}
	return lines, nil
}

// Decode answers the offsets lines state, in ascending order and never nil.
//
// A line that begins at the offset of the one before it, or at or past `end`, is
// an error: `end` is the offset everything the set covers was read to.
func Decode(lines *storev1.CursorKeepaliveLines, end int64) ([]int64, error) {
	offsets := make([]int64, 0, len(lines.GetOffsetDeltas()))
	var before int64
	for i, delta := range lines.GetOffsetDeltas() {
		if i > 0 && delta == 0 {
			return nil, fmt.Errorf("keepalivelines: line %d begins at offset %d, where the line before it does", i, before)
		}
		// Compared as what is left before `end`, so no sum can overflow.
		if left := end - before; left <= 0 || delta >= uint64(left) {
			return nil, fmt.Errorf("keepalivelines: line %d begins %d byte(s) past offset %d, not before offset %d", i, delta, before, end)
		}
		before += int64(delta)
		offsets = append(offsets, before)
	}
	return offsets, nil
}
