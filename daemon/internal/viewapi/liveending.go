package viewapi

import (
	"zettel/daemon/internal/failureclass"
)

// THE LIVE TURN ENDING, as the desktop banner reads it. The feed is the one
// place that holds what a turn's end SAID — the green final answer's prose,
// the errored ending's headline — because it draws both. When a turn ends
// LIVE, the feed files that account under the turn; the prompt queue's turn
// end takes it (TakeTurnEnding) and hands it to the banner.
//
// ONLY THE LIVE PLANE FILES ONE. A history replay draws old endings through
// the same functions, and a banner for a turn that ended long ago is noise, so
// a replayed ending files nothing. The queue takes each ending once, which
// empties the entry; an ending nobody takes (a turn closed as orphaned by a
// boot, which raises no banner) stays until the workspace's state is dropped.

// TurnEnding is what a live turn's end said, for the desktop banner.
type TurnEnding struct {
	// Failure is the class of the failure the turn's terminal carried
	// (failureclass.NoFailure for a success, or for a close no terminal followed).
	// With the close it is ladder.ResolveTurnEnd's input, so the banner reads
	// the same table the roster does.
	Failure failureclass.FailureClass
	// Answer is the settled markdown of the green final-answer bubble the turn
	// concluded on. Empty when it concluded naming none.
	Answer string
	// Error is the errored ending's line: the drawn headline, then the
	// vendor's own sentence when one was recorded. Empty unless the ending is
	// errored.
	Error string
}
