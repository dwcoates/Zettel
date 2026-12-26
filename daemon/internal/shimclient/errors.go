package shimclient

import (
	"errors"
	"fmt"

	"connectrpc.com/connect"
)

// ErrNoProcess is returned by Kill on a client that supervises no child
// process of its own — an ADOPTED shim, whose pid the lock holder did not
// yield. The caller stops it through the shim's own KillSession verb instead.
var ErrNoProcess = errors.New("shimclient: no supervised process")

// InvalidRequestError is a base-function validation failure. It NAMES the
// field, so the refusal a caller relays says which one was wrong.
type InvalidRequestError struct {
	// Message is the proto message whose validation failed.
	Message string
	// Field is the offending field's path, e.g. "StartTurnRequest.turn.value".
	Field string
	// Reason states what was wrong with it.
	Reason string
}

func (e *InvalidRequestError) Error() string {
	return fmt.Sprintf("shimclient: invalid %s: %s: %s", e.Message, e.Field, e.Reason)
}

// invalid builds an InvalidRequestError for one field.
func invalid(message, field, reason string) error {
	return &InvalidRequestError{Message: message, Field: field, Reason: reason}
}

// OccupiedError refuses a second Occupy, NAMING the current holder so the
// refusal a caller surfaces says who has the guard.
type OccupiedError struct {
	// Holder is the occupant that already has the guard.
	Holder string
	// Requested is the holder that was refused.
	Requested string
}

func (e *OccupiedError) Error() string {
	return fmt.Sprintf("shimclient: occupied by %q; %q refused", e.Holder, e.Requested)
}

// SpecError refuses a spawn whose Spec is incomplete. The spawn contract has
// no optional parts.
type SpecError struct {
	// Field is the Spec field that was missing or unusable.
	Field string
	// Reason states what was wrong with it.
	Reason string
}

func (e *SpecError) Error() string {
	return fmt.Sprintf("shimclient: invalid Spec: %s: %s", e.Field, e.Reason)
}

// ErrShimReadyPipeClosed ends a bring-up whose shim closed its readiness pipe
// without the one byte that says it is listening, and did not die within the
// readiness bound. It is a spawn-contract violation, never a reason to poll.
var ErrShimReadyPipeClosed = errors.New("shimclient: the shim closed its readiness pipe without reporting it is listening")

// ErrShimReadyBound ends a bring-up whose shim neither reported itself
// listening nor died within ShimReadyBound.
var ErrShimReadyBound = errors.New("shimclient: the shim did not report it is listening within the readiness bound")

// errProcessDead ends a wait because the supervised process is gone. It is
// internal: callers learn of death through Exited and Connectivity.
var errProcessDead = errors.New("shimclient: process is dead")

// Detail renders a shim call failure's own words, without the transport's
// framing. A Connect error's Error() prefixes its code ("internal: ..."), and
// the code is the transport's business: a refusal relayed to a client carries
// what the SHIM said, so the caller reads the shim's account and not ours.
func Detail(err error) string {
	if err == nil {
		return ""
	}
	var cerr *connect.Error
	if errors.As(err, &cerr) {
		return cerr.Message()
	}
	return err.Error()
}
