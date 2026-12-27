package hostapi

import (
	"fmt"
)

// Decision is what Post decided for one banner before composing it.
type Decision int

const (
	// Dispatched is a banner being composed and posted on its own goroutine.
	// What the platform's program then does is recorded, never answered.
	Dispatched Decision = iota
	// EditorFocused is a banner not posted because Emacs is focused.
	EditorFocused
	// NoProgram is a banner not posted because no banner program could be
	// resolved (Deps.BackendErr says why).
	NoProgram
	// StandingDown is a banner not posted because the daemon is standing down.
	StandingDown
)

// String names the decision for the record.
func (d Decision) String() string {
	switch d {
	case Dispatched:
		return "dispatched"
	case EditorFocused:
		return "editor_focused"
	case NoProgram:
		return "no_program"
	case StandingDown:
		return "standing_down"
	}
	return fmt.Sprintf("Decision(%d)", int(d))
}
