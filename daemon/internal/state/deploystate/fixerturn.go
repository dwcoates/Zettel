package deploystate

import (
	"errors"

	"zettel/daemon/internal/ids"
)

// FixerTurn is one brief the daemon gave a dispatched fixer: the turn it
// was submitted as, its text, and its prompt origin (the contract's
// conversation.v1.PromptOrigin value), so a turn a restart cut before it
// reached the queue is submitted again as it was.
type FixerTurn struct {
	ID     ids.TurnID
	Brief  string
	Origin int32
}

// Valid refuses a brief with no turn or no text.
func (t FixerTurn) Valid() error {
	if t.ID == "" || t.Brief == "" {
		return errors.New("wsm: a fixer's brief names its turn and its text")
	}
	return nil
}
