package workspaceapi

import (
	"context"
	"errors"
	"fmt"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/networkapi"
	"zettel/daemon/internal/state/workspacestate"
)

// PendingCreateID is a pending create's identity
// (zettel.v1.PendingCreateRef.id).
type PendingCreateID string

// NetworkWaitError is a create held until the network is restored. It is the
// create's ANSWER, never its failure: no create-failure report is made, and a
// caller says the create waits.
type NetworkWaitError struct {
	// ID is the held create.
	ID PendingCreateID
	// Evidence is what decided the network was down.
	Evidence networkapi.Evidence
}

func (e *NetworkWaitError) Error() string {
	return fmt.Sprintf("the create %s waits for the network (%s)", e.ID, e.Evidence)
}

// IsNetworkWait reports whether ERR is a create held for the network.
func IsNetworkWait(err error) bool {
	var wait *NetworkWaitError
	return errors.As(err, &wait)
}

// RequesterTurnWaitError is a create held until its requesting workspace's
// turn ends: the requester forked its own conversation from inside that
// conversation's first turn, which has nothing finished to carry yet. Like
// NetworkWaitError it is the create's ANSWER, never its failure.
type RequesterTurnWaitError struct {
	// ID is the held create.
	ID PendingCreateID
	// Requester is the workspace whose turn the create waits for.
	Requester ids.WorkspaceID
}

func (e *RequesterTurnWaitError) Error() string {
	return fmt.Sprintf("the create %s waits for the turn of its requester %s to end", e.ID, e.Requester)
}

// IsRequesterTurnWait reports whether ERR is a create held for its
// requester's turn.
func IsRequesterTurnWait(err error) bool {
	var wait *RequesterTurnWaitError
	return errors.As(err, &wait)
}

// CreateTicket is one caller's place in a pending create: the create it made,
// or the one it joined.
type CreateTicket struct {
	id     PendingCreateID
	spec   CreateSpec
	joined bool
	run    func(ctx context.Context) (workspacestate.Workspace, error)
}

// NewCreateTicket is the ticket of a request, SPEC, that made pending create ID
// or, when JOINED, joined it. RUN runs that create to its answer (Run).
func NewCreateTicket(spec CreateSpec, id PendingCreateID, joined bool, run func(ctx context.Context) (workspacestate.Workspace, error)) *CreateTicket {
	return &CreateTicket{id: id, spec: spec, joined: joined, run: run}
}

// Spec is the request the ticket was entered with, its reporter included.
func (t *CreateTicket) Spec() CreateSpec { return t.spec }

// Joined reports whether the request joined a create already pending.
func (t *CreateTicket) Joined() bool { return t.joined }

// ID is the pending create the ticket names. EVERY TICKET NAMES ONE
// (NewCreateTicket), so a ticket with none is a defect in whoever minted it.
func (t *CreateTicket) ID() PendingCreateID {
	if t.id == "" {
		panic("workspace: a create ticket names no pending create")
	}
	return t.id
}

// Run runs the create the ticket names to its answer: the workspace, its
// failure, or a *NetworkWaitError or *RequesterTurnWaitError once it is held.
// A ticket with no create to run is a defect in whoever minted it.
func (t *CreateTicket) Run(ctx context.Context) (workspacestate.Workspace, error) {
	if t.run == nil {
		panic("workspace: a create ticket names no pending create")
	}
	return t.run(ctx)
}

// CreatePanicError is a create that PANICKED: the panic, trapped at the
// create's undo points (trapCreatePanic), as the create's error, so its undo
// runs and its pending create is answered failed. RunCreate then records it
// and panics again with Value; every caller joined to the create is answered
// with this error.
type CreatePanicError struct {
	// Value is what the create panicked with.
	Value any
	// Stack is the panicking goroutine's stack, taken where it was trapped.
	Stack []byte
}

func (e *CreatePanicError) Error() string {
	return fmt.Sprintf("the create panicked: %v", e.Value)
}
