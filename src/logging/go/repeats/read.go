package repeats

// read.go -- WHAT A RECORD READ BACK STANDS FOR, for a reader that counts
// records (docs/developer/logging-contract.md "What a reader does with a count").

import (
	"bytes"
	"encoding/json"
	"time"
)

// repeatsKey is the context field no count record lacks; a context without it
// is not decoded to tell.
var repeatsKey = []byte(`"` + FieldRepeats + `"`)

// StandsFor answers how many records the one written at WRITTEN with CONTEXT
// stands for, and the instant they are credited at: one and WRITTEN, or a
// count's repeats and the last of them. It answers false for a count that
// names no repeats or no last one. A context that has some of a count's fields
// and not all of them is a call's own, which happens to use one of their
// names.
func StandsFor(written time.Time, context []byte) (records int64, at time.Time, ok bool) {
	if !bytes.Contains(context, repeatsKey) {
		return 1, written, true
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(context, &fields); err != nil {
		return 0, time.Time{}, false
	}
	_, first := fields[FieldFirstRepeat]
	last, second := fields[FieldLastRepeat]
	if fields[FieldRepeats] == nil || !first || !second {
		return 1, written, true
	}
	if json.Unmarshal(fields[FieldRepeats], &records) != nil || json.Unmarshal(last, &at) != nil {
		return 0, time.Time{}, false
	}
	return records, at, records > 0 && !at.IsZero()
}
