package displaystate

import (
	"fmt"
)

// SelectionWrite says what a Select writes when the workspace is not
// current already.
type SelectionWrite int

const (
	// SelectRecording makes the workspace current and stamps its
	// last-selected instant (SetCurrent).
	SelectRecording SelectionWrite = iota
	// SelectKeepingHistory makes the workspace current and keeps the instant
	// as a recency walk's landing (SetCurrentKeepingLastSelected).
	SelectKeepingHistory
)

// String names the write for the record.
func (w SelectionWrite) String() string {
	switch w {
	case SelectRecording:
		return "recording"
	case SelectKeepingHistory:
		return "keeping_history"
	}
	panic(fmt.Sprintf("wsm: unknown selection write %d", int(w)))
}
