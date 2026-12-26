// Package heldsubmit is the contract between the held-prompt ingress
// (heldingress), which finds the held prompts, and the server, which submits
// them: what is asked, what is answered, and each way a submission fails.
// Both import it, and neither imports the other.
package heldsubmit

import (
	"context"
	"errors"

	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/workspacestate"
	conversationv1 "zettel/proto/conversation/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/prompthandler"
)

// Prompt is one held prompt as its submission is tried again.
type Prompt struct {
	// Workspace is the workspace it was sent to.
	Workspace workspacestate.Workspace
	// Key is the idempotency key of its first try.
	Key string
	// Said is what the person said, without what it referred to.
	Said *conversationv1.UserSaid
	// Origin is its send site.
	Origin conversationv1.PromptOrigin
	// Delivery is how it asked to be delivered.
	Delivery promptstate.Delivery
	// Reference is what it referred to when it was sent; nil when the entry
	// names nothing.
	Reference *zettelv1.HostWorkspaceNextPromptReference
}

// Answer is what became of a held prompt that was accepted.
type Answer struct {
	// Outcome is the prompt handler's answer for a prompt the workspace itself
	// was given.
	Outcome prompthandler.Outcome
	// Revised reports that the prompt revises a response, so no turn was
	// minted.
	Revised bool
}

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

// LostReferenceError is a prompt whose reference can no longer be found, so it
// is not delivered: without the reference it would say something else.
type LostReferenceError struct {
	// Detail tells the person what is gone and what to do.
	Detail string
	// Cause is how it was found to be gone.
	Cause error
}

func (e *LostReferenceError) Error() string {
	return "heldsubmit: the prompt's reference can no longer be found: " + e.Cause.Error()
}

func (e *LostReferenceError) Unwrap() error { return e.Cause }

// ErrReferenceUnread is a prompt whose reference could not be looked for yet,
// because the conversation it is in cannot be read now.
var ErrReferenceUnread = errors.New("heldsubmit: the conversation the prompt's reference is in cannot be read yet")

// ErrAwaitingFirstAnswer is a chat thread's question sent while the thread's
// first is still being answered, so there is no answer to ask it of yet.
var ErrAwaitingFirstAnswer = errors.New("heldsubmit: the chat's first answer has not ended, so there is nothing to ask the question of yet")

// NotTakenError is a question about a card that the workspace answering the
// card's questions did not take for now.
type NotTakenError struct {
	// Reason is that workspace's refusal.
	Reason string
}

func (e *NotTakenError) Error() string {
	return "heldsubmit: the workspace answering the card's questions did not take this one: " + e.Reason
}

// HandOffFailedError is a question about a card whose hand-off to the workspace
// answering the card's questions failed. Handing it over again can make a
// workspace again, so the ingress spaces the tries out (paceHandOff).
type HandOffFailedError struct {
	// Cause is why it failed.
	Cause error
}

func (e *HandOffFailedError) Error() string {
	return "heldsubmit: the question could not be handed over: " + e.Cause.Error()
}

func (e *HandOffFailedError) Unwrap() error { return e.Cause }
