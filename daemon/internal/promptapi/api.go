package promptapi

import (
	"errors"

	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/promptstage"
	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"
)

var (
	// ErrColdGate is a submission to a workspace whose session is PARKED AT
	// ITS COLD GATE. It is deliberately NOT ErrNoSession: a session exists —
	// the shim is up and serving, which is exactly why the gate could be
	// raised — and it takes no prompt until the user answers the gate in the
	// panel. The two were one answer until 2026-09-14, and every client
	// consequently told the user the wrong thing about a session that was up.
	ErrColdGate = errors.New("promptqueue: the session is parked at its cold gate")
)

// Submission is one prompt entering the queue.
type Submission struct {
	// WS is the workspace it belongs to.
	WS ids.WorkspaceID
	// Turn is the turn the daemon minted for it.
	Turn ids.TurnID
	// Said is the composed prompt — one canonical form client to daemon to
	// tray to shim to record.
	Said *conversationv1.UserSaid
	// Origin is the send site, REQUIRED: an UNSPECIFIED origin is refused at
	// submission, and the accepted value is persisted onto the turn via
	// StartTurn.
	Origin conversationv1.PromptOrigin
	// SentBy is the workspace whose agent sent the prompt, set exactly when
	// Origin is PROMPT_ORIGIN_AGENT_SENT: Submit refuses a submission breaking
	// either half. It rides the hold and the turn record (wsm), so the
	// recipient's feed heads the prompt with it.
	SentBy *ids.WorkspaceID
	// Target, when set, is the bubble composer's addressed feed row — the
	// prompt goes to THAT agent through UpdateAgent.prompt.
	Target *feedid.Ref
	// Delivery is how the prompt asked to be delivered (zettel.v1
	// SubmitPromptDelivery). A DEFERRED prompt held behind a running turn is
	// never classified, so it never interjects: it waits for the turn's end
	// and runs as its own turn. It is stored on the hold, so every later
	// judgement of the hold honors it.
	Delivery promptstate.Delivery
	// Act, when set, makes the submission a held SESSION ACT (a model or
	// permission-mode change) rather than a prompt: never classified, and run
	// as the act when what is ahead of it ends.
	Act *promptstate.HeldAct
	// Ask, when set, makes the submission a learn THREAD QUESTION: where it
	// was asked from rides the hold, and the turn it is delivered as records
	// the question whole (promptstate.ThreadQuestion), so the answer can be recorded in
	// learn. A thread question is never classified, never interjected and
	// never folded: one turn is one question.
	Ask *promptstate.ThreadAsk

	// Stages times the submission's way to its answer, nil for every one no
	// SubmitPrompt waits on. It belongs to the goroutine Submit runs on, so
	// whatever keeps the submission past Submit keeps it untimed
	// (promptqueue's underway.untimed).
	Stages *promptstage.Timer
}

// Disposition is what became of a submission. A hold is an ANSWER, not a
// failure.
type Disposition struct {
	// Delivered reports the prompt went to the shim at once.
	Delivered bool
	// Held is the DAEMON-SIDE condition it was parked under, nil when no such
	// condition applies.
	Held *promptstate.HoldKind
	// Classification is the verdict the prompt was parked under, nil when it
	// was not parked by one.
	//
	// SEAM ADDITION (recorded): the skeleton described a hold with `Held`
	// alone, but the two facts are orthogonal in wsm and a classification hold
	// carries no HoldKind at all — with `Held` as the only signal, a hold for
	// a running turn was indistinguishable from a delivery.
	Classification *promptstate.Classification
	// RefusedArm names the refusal when the submission was rejected outright
	// (the merge lease's refuse policy), empty otherwise.
	RefusedArm string
	// Waiting is the named wait a prompt delivered on arrival waits under,
	// nil when it went or is no such prompt (promptqueue/arrival.go). It is never held.
	Waiting *promptstate.ArrivalWaitReason
}

// Parked reports that the submission was held rather than delivered or
// refused. It is the one place the three-way answer is read off the fields, so
// no caller re-derives it.
func (d Disposition) Parked() bool {
	return !d.Delivered && d.RefusedArm == ""
}

// ColdGateRefusal is ErrColdGate carrying the GATE'S OWN sentence, which is
// what the `cold_gate` arm's `detail` field is filled from. It is a type
// rather than a wrapped error string so the arm carries the gate's account
// alone, never this package's name prefixed to it.
type ColdGateRefusal struct {
	// Detail is the standing gate's own account of what was refused cold.
	Detail string
}

// Error names the refusal, the gate's own sentence included.
func (e *ColdGateRefusal) Error() string {
	if e.Detail == "" {
		return ErrColdGate.Error()
	}
	return ErrColdGate.Error() + ": " + e.Detail
}

// Unwrap answers the sentinel, so `errors.Is(err, ErrColdGate)` holds.
func (e *ColdGateRefusal) Unwrap() error { return ErrColdGate }
