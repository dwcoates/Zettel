package promptapi

import (
	"errors"
	"fmt"

	"zettel/daemon/internal/ids"
)

// The fold's own refusals. The server maps each onto FoldHeldPromptError's arm
// of the same name (see the table in api.go).
var (
	// ErrNotAPrompt is a fold of a session act: an act is never folded.
	ErrNotAPrompt = errors.New("promptqueue: that entry is a session act, not a prompt")
	// ErrAboveNotAPrompt is a fold into a session act.
	ErrAboveNotAPrompt = errors.New("promptqueue: the entry ahead is a session act, not a prompt")
	// ErrAboveOtherAuthor is a fold into a prompt with another author.
	ErrAboveOtherAuthor = errors.New("promptqueue: the entry ahead has another author")
	// ErrThreadQuestion refuses a fold where either entry is a chat thread's
	// question: one turn is one question.
	ErrThreadQuestion = errors.New("promptqueue: a chat thread's question is never folded")
	// ErrAboveMoved is a fold naming an entry that is no longer the one
	// directly ahead. AboveMovedError carries it with the entry that is.
	ErrAboveMoved = errors.New("promptqueue: the entry named is no longer directly ahead")
)

// AboveMovedError is a fold refused because the entry the client named is no
// longer directly ahead of the folded prompt. It names the entry that is.
type AboveMovedError struct {
	// Current is the entry directly ahead now, empty when nothing is (the
	// folded prompt is first in the queue).
	Current ids.TurnID
}

// Error names the refusal and the entry that is ahead now.
func (e *AboveMovedError) Error() string {
	if e.Current == "" {
		return ErrAboveMoved.Error() + " (nothing stands ahead of it)"
	}
	return fmt.Sprintf("%s (turn %s is)", ErrAboveMoved.Error(), e.Current)
}

// Unwrap answers the sentinel, so `errors.Is(err, ErrAboveMoved)` holds.
func (e *AboveMovedError) Unwrap() error { return ErrAboveMoved }
