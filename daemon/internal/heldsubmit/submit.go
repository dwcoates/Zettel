// Package heldsubmit is the contract between the held-prompt ingress
// (heldingress), which finds the held prompts, and the server, which submits
// them: what is asked, what is answered, and each way a submission fails.
// Both import it, and neither imports the other.
package heldsubmit

import (
	"context"
)

// Submitter submits a held prompt exactly as SubmitPrompt submits a sent one,
// with the prompt's own reference in place of what is asked about, highlighted
// or selected now. It is the server's (server.Server.SubmitHeld), so the
// two share one body and cannot come to mean different things.
//
// Besides the prompt handler's and the queue's own errors it answers
// *LostReferenceError, ErrReferenceUnread, ErrAwaitingFirstAnswer,
// *NotTakenError and *HandOffFailedError.
type Submitter interface {
	SubmitHeld(ctx context.Context, p Prompt) (Answer, error)
}
