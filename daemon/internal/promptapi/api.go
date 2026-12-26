package promptapi

import (
	"context"
	"errors"
	"fmt"

	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/promptstage"
	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"
	zettelv1 "zettel/proto/zettel/v1"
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

var (
	// ErrFeedNotInWorkspace is an echoed FeedId belonging to another workspace.
	ErrFeedNotInWorkspace = errors.New("prompthandler: the addressed feed belongs to another workspace")
	// ErrDuplicateSubmission is a retried request whose idempotency key is
	// already claimed. The claim answers with the turn already minted
	// (DuplicateSubmission), so the retry is not a second turn.
	ErrDuplicateSubmission = errors.New("prompthandler: that idempotency key already claimed a turn")
)

// DuplicateSubmission is the ErrDuplicateSubmission Submit answers, naming the
// turn the key was claimed for, so a caller repeating a request can await that
// turn. A key accepted by a command, a typed answer or a hand-off
// (Handler.HandOff) has no such turn to await.
type DuplicateSubmission struct {
	Turn ids.TurnID
}

func (d *DuplicateSubmission) Error() string { return ErrDuplicateSubmission.Error() }

func (d *DuplicateSubmission) Unwrap() error { return ErrDuplicateSubmission }

// InFlightError answers a held prompt's re-drive (WithHeldRedrive) of a key
// whose earlier submission is still running in this process. Every other
// submission, another caller's re-drive included, waits for the running one
// instead.
type InFlightError struct {
	// Done closes when the running submission has ended.
	Done <-chan struct{}
}

func (e *InFlightError) Error() string {
	return "prompthandler: the idempotency key's earlier submission is still running"
}

// stagesKey is the context key of the submission's stage timer.
type stagesKey struct{}

// WithStages hands the submission made with the answered context STAGES, the
// timer of the SubmitPrompt call that waits on it. ONE SUBMISSION TAKES IT
// (TakeStages): it is off the context everything the submission calls is
// handed, so no other submission can be timed by it.
func WithStages(ctx context.Context, stages *promptstage.Timer) context.Context {
	return context.WithValue(ctx, stagesKey{}, stages)
}

// TakeStages answers ctx's timer, nil when it carries none, and ctx without it.
func TakeStages(ctx context.Context) (*promptstage.Timer, context.Context) {
	stages, ok := ctx.Value(stagesKey{}).(*promptstage.Timer)
	if !ok || stages == nil {
		return nil, ctx
	}
	return stages, WithStages(ctx, nil)
}

// Recognition is what the daemon made of a submission.
type Recognition int

// The recognitions.
const (
	// RecognizedNone is an ordinary prompt: forward it to the queue.
	RecognizedNone Recognition = iota
	// RecognizedPanel is a command the daemon answers itself with a panel.
	RecognizedPanel
	// RecognizedRefused is a command the daemon recognizes and neither answers
	// nor forwards (`/agents`, `/help`, and any unsupported command).
	RecognizedRefused
	// RecognizedAct is a command the daemon carries down the queue's ONE
	// delivery path as a session act (`/clear`, `/compact`, `/model <arg>`).
	//
	// SEAM ADDITION (recorded): the skeleton had three recognitions, but the
	// session-acting commands are neither a panel nor a refusal nor an
	// ordinary prompt, and the two context cuts DO mint a turn while a model
	// change does not. See the report's escalation on the response arm.
	RecognizedAct
	// RecognizedAskAnswer is a plain user send made while an ask stands on the
	// addressed feed: it was delivered as that ask's typed answer and minted
	// no turn (zettel.v1.SubmitPromptAskAnswered).
	RecognizedAskAnswer
)

// Outcome is SubmitPrompt's answer, before it is encoded into the response
// oneof. Exactly one of the shapes is populated.
type Outcome struct {
	// Recognition says which shape this is.
	Recognition Recognition
	// Turn is the minted turn, set when Recognition is RecognizedNone and when
	// a RecognizedAct is a context cut (which the vendor runs as a turn).
	Turn ids.TurnID
	// Panel is the answered panel, set when Recognition is RecognizedPanel. It
	// is ALSO mirrored into the root feed as a non-durable row.
	Panel *zettelv1.SubmitPromptCommandPanel
	// RefusedCommand is the literal command as typed, set when Recognition is
	// RecognizedRefused. Its refusal card is mirrored into the root feed too.
	RefusedCommand string
	// Act is the session act a RecognizedAct submitted, for the record.
	Act Act
	// Disposition is the queue's answer for a forwarded prompt.
	Disposition Disposition
}

// Submitter is the ONE submission path into a workspace's session, as every
// package that submits on the daemon's own behalf holds it: a detached
// merge's handback, a retarget's notice, a merge queue subscription's notice.
// Each holds this interface rather than declaring its own copy of the
// signature, so no producer can drift from the handler it is handed
// (daemon/submitter_shape_test.go fails on a hand-rolled copy).
type Submitter interface {
	// Submit runs one submission: recognize it, mirror what it produced into
	// the root feed, and forward an ordinary prompt to the queue. origin is
	// REQUIRED — an UNSPECIFIED origin is refused here, before anything is
	// minted or mirrored. sentBy is the workspace whose agent sent the prompt,
	// set exactly when origin is PROMPT_ORIGIN_AGENT_SENT; a submission
	// breaking either half is refused (ErrSenderMismatch). delivery is how the prompt asked to be delivered
	// (zettel.v1 SubmitPromptDelivery; promptstate.DeliveryOrdinary for an absent
	// field) and is carried to the queue, which stores it on any hold. feed,
	// when set, addresses a subagent bubble's composer; recognition is
	// unchanged either way.
	//
	// Every submission holds its idempotency key while it runs and records it
	// accepted once it is done, a recognized command included, so another try
	// of one send waits for the first and is then ErrDuplicateSubmission.
	Submit(ctx context.Context, ws ids.WorkspaceID, said *conversationv1.UserSaid, idempotencyKey string, origin conversationv1.PromptOrigin, sentBy *ids.WorkspaceID, delivery promptstate.Delivery, target *feedid.Ref) (Outcome, error)
}

// PanelFunc resolves one recognized panel command for a workspace.
type PanelFunc func(ctx context.Context, ws ids.WorkspaceID, command conversationv1.SessionCommand) (*zettelv1.SubmitPromptCommandPanel, error)

var (
	// ErrMerging is a submission that arrived AFTER a merge began. It is
	// refused outright rather than held: a merged workspace closes, so work a
	// post-merge-start prompt produced would be orphaned.
	ErrMerging = errors.New("promptqueue: a merge is in flight for this workspace")
	// ErrWorkspaceDisabled is a submission to a disabled workspace, which
	// accepts no prompt from anyone until it is enabled.
	ErrWorkspaceDisabled = errors.New("promptqueue: the workspace is disabled and accepts no prompts")
	// ErrHoldsChanged is a rollback whose planned held prompts are no longer
	// the ones standing: the plan no longer describes what would be dropped,
	// so nothing was performed.
	ErrHoldsChanged = errors.New("promptqueue: the held prompts changed since the rollback was planned")
	// ErrNoSession is a submission to a workspace with no live shim. It is
	// only ever MATCHED (errors.Is): every refusal is a *NoSessionError, which
	// carries the daemon's account of why.
	ErrNoSession = errors.New("promptqueue: the workspace has no session to submit to")
	// ErrShimHasNoSession is the SHIM's own refusal of a delivery because it
	// holds no session (StartTurnFailure.no_session). The sender's typed
	// refusal answers errors.Is against it. A delivery refused so is HELD
	// under the reconnect hold rather than lost (feed_held.proto,
	// HeldPromptReconnectHold).
	ErrShimHasNoSession = errors.New("promptqueue: the shim holds no session")
	// ErrAskOpen is the SHIM's own refusal of a prompt sent to join the
	// running turn because an ask blocks the vendor (StartTurnFailure.ask_open):
	// the vendor would take the prompt in only once the user answered. The
	// sender's typed refusal answers errors.Is against it, and the prompt stays
	// held for the running turn's end.
	ErrAskOpen = errors.New("promptqueue: an ask blocks the vendor")
	// ErrPromptRecorded is the SHIM's own refusal of a delivery whose prompt
	// the vendor's transcript already records (StartTurnFailure.prompt_recorded):
	// pushed again, the vendor would drop it and its turn would never end. The
	// prompt was delivered and answered when it was first sent, so the entry is
	// retired as delivered and its turn closed; nothing is started.
	ErrPromptRecorded = errors.New("promptqueue: the vendor already recorded the turn's prompt")
	// ErrShimQueryDead is the SHIM's own refusal of a delivery because its
	// vendor query is gone for good (StartTurnFailure.query_dead): a query only
	// being replaced is waited for inside the shim. Nothing in the shim brings
	// a lost query back, so the daemon restarts the session for the death
	// (daemon/AGENTS.md, "A dead vendor query is restarted by the daemon"). The
	// sender's typed refusal answers errors.Is against it, and like a
	// no_session refusal it is HELD under the reconnect hold, which the
	// restarted session's coming up releases.
	ErrShimQueryDead = errors.New("promptqueue: the shim's vendor query is dead")
	// ErrNoSuchHold names a turn the queue holds nothing under.
	ErrNoSuchHold = errors.New("promptqueue: no hold stands under that turn")
	// ErrAlreadyDelivered is an action on a hold that already went to the shim.
	ErrAlreadyDelivered = errors.New("promptqueue: that hold was already delivered")
	// ErrBeingDelivered is an action on a hold whose delivery call to the
	// shim is in flight (call.go): it is neither held nor delivered yet, and
	// once the call settles it is either delivered or back in the tray.
	ErrBeingDelivered = errors.New("promptqueue: that hold is being delivered to the shim")
	// ErrReleaseRefused is a release refused because sending would lose the
	// user's work or answer what only the user can. It is answered only as a
	// ReleaseRefusedError, which carries the cause (sentnow.go).
	ErrReleaseRefused = errors.New("promptqueue: this hold cannot be released through")
	// ErrNotHeld is an edit of a prompt that WAS held and no longer is: it
	// was dropped.
	ErrNotHeld = errors.New("promptqueue: that prompt is no longer held")
	// ErrBeingEdited is a begin while an edit already stands on the
	// workspace, or a fold naming the prompt an edit stands on.
	// BeingEditedError carries it with the turn being edited.
	ErrBeingEdited = errors.New("promptqueue: a held prompt is already being edited on this workspace")
	// ErrNotEditing is a commit or cancel naming a prompt no edit stands on.
	ErrNotEditing = errors.New("promptqueue: no edit stands on that prompt")
	// ErrNoEditor is a begin with no editor's host stream to edit in.
	ErrNoEditor = errors.New("promptqueue: no editor is attached to this workspace")
)

// NoSessionError is ErrNoSession with the daemon's account of why the
// workspace has no session it could act on (SubmitPromptError.no_session's
// detail): no revival is wired, the revival did not bring it back, or the
// session came up without its watcher. errors.Is(err, ErrNoSession) holds.
type NoSessionError struct {
	// Cause is the account, one plain clause.
	Cause string
}

// Error is the sentinel's sentence with the cause after it.
func (e *NoSessionError) Error() string { return ErrNoSession.Error() + ": " + e.Cause }

// Is makes a *NoSessionError match ErrNoSession.
func (e *NoSessionError) Is(target error) bool { return target == ErrNoSession }

const (
	// ActClear is /clear: the context cut with nothing left in its place.
	ActClear = "clear"
	// ActCompact is /compact: the context cut that summarizes.
	ActCompact = "compact"
	// ActSetModel is a model change, from /model <arg> or from the picker.
	ActSetModel = "set_model"
)

// Act is a session-level action that travels the same one delivery path as a
// prompt, so it cannot overtake a queued prompt.
type Act struct {
	// Kind names it: ActClear, ActCompact, ActSetModel, ActSetPermissionMode.
	Kind string
	// Value is the act's argument — the model id, the permission mode — empty
	// for the argument-less acts.
	Value string
	// Turn is the turn a context-cutting act runs as, minted by the caller so
	// SubmitPrompt can acknowledge it. Empty means the queue mints one, which
	// is what the picker-driven setter acts do.
	//
	// SEAM ADDITION (recorded): /clear and /compact reach the vendor as turns,
	// and SubmitPromptSuccess.turn is what the composer matches its own row
	// against.
	Turn ids.TurnID
	// Origin is the send site of a context-cutting act, which is delivered as
	// a turn and so needs the same durable origin a prompt does. It is unused
	// by the two setter acts.
	//
	// SEAM ADDITION (recorded): /clear and /compact reach the vendor as
	// StartTurn calls, and StartTurn.origin is required.
	Origin conversationv1.PromptOrigin
	// AwaitApplied makes SubmitSessionAct answer only once the session has
	// applied the act, not once it is held: a caller that acts on the switch
	// having been made waits out the work ahead of it (actwait.go). The
	// picker's acts leave it false and answer at once.
	AwaitApplied bool
}

// The typed refusals this package answers with. Each is a fact about the
// SUBMISSION, never about the queue's contents: a hold is an answer, not one of
// these.
//
// THE SERVER MAPS THESE ONTO THE LANDED ERROR ARMS, one for one, and this is
// the one place the mapping is written down:
//
//	ErrMerging           → SubmitPromptError.merging
//	ErrWorkspaceDisabled → SubmitPromptError.workspace_disabled
//	ErrNoSession         → SubmitPromptError.no_session
//	ErrColdGate          → SubmitPromptError.cold_gate
//	ErrNoSuchHold        → UpdateHeldPromptError.no_such_hold
//	ErrAlreadyDelivered  → UpdateHeldPromptError.already_delivered
//	ReleaseRefusedError  → UpdateHeldPromptError.release_refused, its Cause the nested arm
//	ErrNoSuchHold        → EditHeldPromptError.no_such_hold
//	ErrNotHeld           → EditHeldPromptError.not_held
//	ErrAlreadyDelivered  → EditHeldPromptError.already_delivered
//	ErrBeingEdited       → EditHeldPromptError.being_edited
//	ErrNotEditing        → EditHeldPromptError.not_editing
//	ErrNoEditor          → EditHeldPromptError.no_editor
//	ErrNoSuchHold        → FoldHeldPromptError.no_such_hold
//	ErrNotHeld           → FoldHeldPromptError.not_held
//	ErrNotAPrompt        → FoldHeldPromptError.not_a_prompt
//	ErrAboveMoved        → FoldHeldPromptError.above_moved (AboveMovedError)
//	ErrAboveNotAPrompt   → FoldHeldPromptError.above_not_a_prompt
//	ErrAboveOtherAuthor  → FoldHeldPromptError.above_other_author
//	ErrBeingEdited       → FoldHeldPromptError.being_edited (BeingEditedError)
var (
	// ErrShimDied is a delivery that failed because the shim DIED under it:
	// the session read live when the prompt arrived, and the shim was gone
	// by the time StartTurn reached it. The sender's error answers errors.Is
	// against it. Like a no_session refusal it is HELD under the reconnect
	// hold, never refused: the death starts the session's revival, whose
	// coming up delivers it.
	ErrShimDied = errors.New("promptqueue: the shim died under the delivery")
	// ErrShimStoodDown is a delivery that failed because THIS DAEMON stood
	// the shim down under it (a kill, a close or a forget whose teardown
	// reached the shim while StartTurn was in flight). The sender's error
	// answers errors.Is against it. Like a death it is HELD under the
	// reconnect hold, never refused: the prompt waits for the session's next
	// coming up, and the teardown decides whether there is one.
	ErrShimStoodDown = errors.New("promptqueue: this daemon stood the shim down under the delivery")
	// ErrSessionNotWatched is a delivery the sender would not send because no
	// watch stands to see the turn: the session's watcher is gone, or closed
	// while the turn waited for its main watch. A turn sent then writes frames
	// nothing receives, so, like a no_session refusal, it is HELD under the
	// reconnect hold, and the session's next coming up delivers it.
	ErrSessionNotWatched = errors.New("promptqueue: no watch stands to see the turn")
	// ErrPromptNotRecorded is a rewind of a turn whose prompt the vendor
	// never recorded (shim.v1 RollBackSessionPromptNotRecorded): there is
	// nothing in the vendor conversation to cut.
	ErrPromptNotRecorded = errors.New("promptqueue: the vendor never recorded the prompt")
	// ErrWouldEndWork is a rewind not made because it would end live
	// background work, which nobody is there to agree to (shim.v1
	// RollBackSessionLiveWork): the vendor conversation is whole.
	ErrWouldEndWork = errors.New("promptqueue: the rewind would end live background work")
)

// The session-act kinds the one delivery path carries. They are constants
// because internal/workspace spells the same two at its call sites and the two
// spellings must not drift.
const (
	// ActSetPermissionMode is a permission-mode change.
	ActSetPermissionMode = "set_permission_mode"
)

// GatePass is how one pass of a cold gate ended.
type GatePass struct {
	End GatePassEnd
	// Err is why the session did not come up: set on GatePassNotBegun and
	// GatePassFailed, and on a GatePassNone that something cut or refused.
	Err error
}

// GatePassEnd is an end a pass of a cold gate comes to.
type GatePassEnd int

const (
	// GatePassUp: the compaction ran and the session came up.
	GatePassUp GatePassEnd = iota + 1
	// GatePassNone: nothing failed and no session came up. No gate stood, the
	// gate was no longer this daemon's to pass, or the pass was cut (the
	// daemon's exit, the shim's handover).
	GatePassNone
	// GatePassNotBegun: the pass failed before any compaction began.
	GatePassNotBegun
	// GatePassFailed: the compaction began, and it or the re-open after it
	// failed.
	GatePassFailed
)

// String names the end in records.
func (e GatePassEnd) String() string {
	switch e {
	case GatePassUp:
		return "up"
	case GatePassNone:
		return "none"
	case GatePassNotBegun:
		return "not_begun"
	case GatePassFailed:
		return "failed"
	}
	panic(fmt.Sprintf("promptqueue: undeclared gate pass end %d", int(e)))
}

// SentBy is the workspace whose agent sent a prompt, as the shim declares it
// to the vendor (shim.v1 StartTurnSentBy): the prompt reaches the recipient's
// agent as that workspace's message, declaring the SENDER's own permission
// mode, never the recipient's.
type SentBy struct {
	// Workspace is the sending workspace. Never empty.
	Workspace ids.WorkspaceID
	// Name is the sending workspace's name, "" when the daemon can no longer
	// name it (a sender forgotten since it sent).
	Name string
	// PermissionMode is the sending workspace's recorded permission mode, ""
	// when the daemon holds no session record for it.
	PermissionMode string
}
