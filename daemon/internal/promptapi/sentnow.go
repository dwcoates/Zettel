package promptapi

// A "SEND NOW" THAT CANNOT GO AT ONCE WAITS, AND SAYS WHAT IT WAITS FOR
// (owner ruling, 2026-11-10: "Send now" means send now). Release accepts the
// press and marks the prompt sent now, DURABLY (promptstate.SentNow), naming what
// keeps it. The mark does two things:
//
//   - THE POP TAKES IT FIRST (nextDeliverable): a turn end, a session coming
//     up, a bounce's finish or a merge's end delivers the marked prompt ahead
//     of every other held one but the head an interjection installed.
//   - EVERY RELEASE OF THE DELIVERY LOCK TAKES IT AGAIN (replaySentNow): each
//     blocker a waiting press names clears under that lock (a shim call's
//     settle, a turn starting, the interjection ahead of it going), so the
//     decision that cleared it is the one that sends the prompt, on the same
//     path a fresh press takes (decideRelease). Nothing waits on a timer.
//
// Being durable, the mark survives a restart and a handover: the successor
// reads it with the hold.

// ReleaseRefusal is why a release was refused: the
// zettel.v1.UpdateHeldPromptReleaseRefused arm, by its proto name.
type ReleaseRefusal string

// The causes a release is refused for, one per
// zettel.v1.UpdateHeldPromptReleaseRefused arm.
const (
	// RefusedBeingEdited: the prompt is open in the editor's input, and
	// sending it would discard the edit.
	RefusedBeingEdited ReleaseRefusal = "being_edited"
	// RefusedBehindEdit: a prompt queued ahead of it is being edited, and an
	// edit keeps everything after it in order.
	RefusedBehindEdit ReleaseRefusal = "behind_edit"
	// RefusedColdGate: the session is parked at its cold gate, which only the
	// user's answer decides.
	RefusedColdGate ReleaseRefusal = "cold_gate"
	// RefusedSessionRefused: the session refused the prompt into the running
	// turn; it waits for that turn's end.
	RefusedSessionRefused ReleaseRefusal = "session_refused"
)

// ReleaseRefusedError is a refused release and its cause. It answers
// errors.Is against ErrReleaseRefused.
type ReleaseRefusedError struct {
	Cause ReleaseRefusal
}

func (e *ReleaseRefusedError) Error() string {
	return ErrReleaseRefused.Error() + ": " + string(e.Cause)
}

// Is makes a ReleaseRefusedError an ErrReleaseRefused.
func (e *ReleaseRefusedError) Is(target error) bool { return target == ErrReleaseRefused }
