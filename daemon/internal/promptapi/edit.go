package promptapi

import (
	"fmt"

	"zettel/daemon/internal/ids"
	conversationv1 "zettel/proto/conversation/v1"
)

// Edit is one standing held-prompt edit, as the host view and the tray state
// it.
type Edit struct {
	// Turn is the held prompt being edited.
	Turn ids.TurnID
	// Said is the prompt's content as the edit began.
	Said *conversationv1.UserSaid
	// ID is this edit's own identity, distinct for every begin.
	ID uint64
}

// EditorProbe reports whether an editor — a host stream — stands for the
// workspace right now. It is evaluated UNDER the delivery lock, which is what
// makes a begin and the editor's departure commit against each other.
type EditorProbe func() bool

// BeingEditedError is a begin refused because an edit already stands on the
// workspace. It names the prompt that edit is on.
type BeingEditedError struct {
	// Turn is the prompt the standing edit is on.
	Turn ids.TurnID
}

// Error names the refusal and the prompt being edited.
func (e *BeingEditedError) Error() string {
	return fmt.Sprintf("%s (turn %s)", ErrBeingEdited.Error(), e.Turn)
}

// Unwrap answers the sentinel, so `errors.Is(err, ErrBeingEdited)` holds.
func (e *BeingEditedError) Unwrap() error { return ErrBeingEdited }
