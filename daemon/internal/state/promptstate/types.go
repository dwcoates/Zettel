package promptstate

import (
	"fmt"
	"time"

	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
	conversationv1 "zettel/proto/conversation/v1"
)

// TurnResult is the roster's durable read of a workspace's last turn result.
type TurnResult struct {
	// End is the turn-end arm the last turn resolved to.
	End TurnResultEnd
}

// TurnResultEnd is a turn-end arm, spelled as the roster's status arm.
type TurnResultEnd string

// The turn-end arms a result can stand on. A closed set: a stored value
// outside it is a corrupt row.
const (
	TurnResultDone        TurnResultEnd = "done"
	TurnResultInterrupted TurnResultEnd = "interrupted"
	TurnResultFailed      TurnResultEnd = "turn_failed"
)

// Valid reports whether an end is one of the declared arms.
func (e TurnResultEnd) Valid() bool {
	switch e {
	case TurnResultDone, TurnResultInterrupted, TurnResultFailed:
		return true
	}
	return false
}

// OutputAddress is where a turn's output lands: the feed resolver draws every
// row of a turn recorded with it (Turn.Address) at it. A lease holder stands
// one for the turns it starts itself; every other turn has none and draws on
// the root feed.
type OutputAddress struct {
	// Feed is the feed rows land in.
	Feed feedid.Feed
	// Parent is the row they nest under, nil for top-level rows.
	Parent *feedid.Ref
}

// HeldPrompt is one parked submission. WSM is the ONE durable hold store.
//
// Two ORTHOGONAL facts describe a hold and each has its own column. The
// CLASSIFICATION is the judge's verdict on the prompt (five arms, one column);
// the HOLD KIND is a daemon-side condition unrelated to any verdict (three
// arms, a separate nullable column). Neither is derivable from the other, so
// neither is stored as a projection of the other.
type HeldPrompt struct {
	Workspace ids.WorkspaceID
	// Turn is the minted turn the prompt will run as when released.
	Turn ids.TurnID
	// ReheldFrom, when set, is the turn this hold holds the prompt AGAIN in
	// place of (a join the vendor gave back, a try it blocked). PutHeldPrompt
	// records the move (SuccessionReheld) in the hold's own transaction, so no
	// reader ever sees the new hold without the move. It is never read back:
	// a hold read from the store carries nil.
	ReheldFrom *ids.TurnID
	// Said is the WHOLE submission as the user composed it — text and any
	// attached images — kept as the serialized proto blob. A text-only record
	// would silently drop a pasted image, so there is no text column.
	Said *conversationv1.UserSaid
	// Origin is the prompt's origin, as conversation.v1.PromptOrigin names it.
	Origin string
	// SentBy is the workspace whose agent sent the prompt, set exactly when
	// Origin is PROMPT_ORIGIN_AGENT_SENT (sentby.go).
	SentBy *ids.WorkspaceID
	// Target, when set, is the bubble composer's addressed row.
	Target *feedid.Ref
	// Hold is the daemon-side condition holding the prompt, nil when no
	// condition does.
	Hold *HoldKind
	// ScheduleID is the drain schedule a HoldShutdown is waiting on, empty for
	// every other hold kind.
	ScheduleID string
	// Classification is the classifier's verdict, nil until judged.
	Classification *Classification
	// Tombstone is why it was retired, nil while it stands.
	Tombstone *Tombstone
	// QueuedAt is when it was submitted.
	QueuedAt time.Time
	// Delivery is how the prompt asked to be delivered. It is DURABLE because
	// every later decision about a standing hold -- an edit's re-judgement, a
	// restart's restore, a successor's adoption -- must honor it: a deferred
	// prompt is never classified and never interjected, whichever daemon holds
	// it and however often the hold is judged again.
	Delivery Delivery
	// Act, when set, makes the entry a held SESSION ACT rather than a prompt:
	// a model or permission-mode change queued behind the work ahead of it,
	// in order with the prompts around it, and never classified. Said is
	// then what the act is shown as. A context cut is not an Act: it is a
	// prompt whose text is the command, delivered as the cut it is.
	Act *HeldAct
	// Coalesced records that later prompts were folded into this one while it
	// was still queued, so the tray can say so.
	Coalesced bool
	// Ask is where a learn thread prompt's question was asked from, carried
	// until it is delivered (threads.go); nil for every other prompt.
	Ask *ThreadAsk
	// SentNow is the user's "Send now" on a prompt that could not go at once,
	// nil when none stands: the prompt goes the moment what it waits for
	// clears, ahead of every other held prompt but an interjection.
	SentNow *SentNow
	// GatePassSpent is that a pass of the cold gate made for the prompt began
	// its compaction and failed. PutHeldPrompt never writes it (wsm's
	// SpendGatePasses).
	GatePassSpent bool
}

// SentNow is a "Send now" waiting on what keeps the prompt from going.
type SentNow struct {
	// At is when the user pressed it.
	At time.Time
	// WaitsFor says what keeps the prompt, as the held card draws it.
	WaitsFor string
}

// HeldAct is a session act held in the queue.
type HeldAct struct {
	// Kind is ActModel or ActPermissionMode.
	Kind string
	// Value is the model or the permission mode the act sets.
	Value string
}

// The held act kinds.
const (
	ActModel          = "model"
	ActPermissionMode = "permission_mode"
)

// Delivery is how a held prompt asked to be delivered: zettel.v1's
// SubmitPromptDelivery, as the queue stores it.
type Delivery int

// The deliveries.
const (
	// DeliveryOrdinary is the ordinary delivery: classified against the
	// running turn, which may interject it.
	DeliveryOrdinary Delivery = iota
	// DeliveryDeferred runs as its own turn after the running one: never
	// classified, never interjected.
	DeliveryDeferred
	// DeliveryNow goes past every held prompt, never classified: whatever
	// holds it, it is held already pressed "Send now" (SentNow), so it goes
	// as a released held prompt does.
	DeliveryNow
)

// HoldKind is a DAEMON-SIDE condition holding a prompt, independent of any
// classification verdict.
type HoldKind int

// The hold kinds.
const (
	// HoldShutdown holds for the shutdown drain's lease.
	HoldShutdown HoldKind = iota
	// HoldReconnect holds while the session is not up: coming up, being
	// retried, or down until a restart. A failed bring-up never drops it.
	// ITS STORED VALUE IS 1 AND MUST STAY SO: held_prompts.hold_kind persists
	// the integer, and the rename from session_starting kept it.
	HoldReconnect
	// HoldBuildRefresh holds across a build-staleness bounce.
	HoldBuildRefresh
	// HoldMerge holds while a merge of the workspace drives its session. It
	// is bound to the merge it waits on (bindMergeHold): recording one keeps
	// the merge's requester open once it lands.
	HoldMerge
)

// ClassificationArm is the classifier's verdict on a held prompt: ONE column
// with five arms, mirroring frontend.v1's held-prompt verdict oneof. Interject
// and failure are arms of this one fact, never separate booleans that could
// disagree with it.
type ClassificationArm int

// The classification arms.
const (
	// ArmClassifying is awaiting the classifier's verdict.
	ArmClassifying ClassificationArm = iota
	// ArmInterject interrupts the running turn.
	ArmInterject
	// ArmHoldForTurnEnd waits for the running turn to end.
	ArmHoldForTurnEnd
	// ArmUninterruptibleTurn waits because the running turn refuses interrupts;
	// Command names the session command that made it uninterruptible.
	ArmUninterruptibleTurn
	// ArmClassificationError is the verdict after the classifier failed. It
	// has NO PRODUCER: the prompt queue resolves every failure to
	// ArmHoldForTurnEnd. It is kept, with its tray projection, because
	// removing error coverage needs the owner's sign-off.
	ArmClassificationError
	// ArmAfterToolCall reaches the running turn at its next tool boundary:
	// nothing is interrupted, and the prompt is folded into the turn after
	// the call in flight returns.
	ArmAfterToolCall
)

// Classification is the classifier's verdict on a held prompt.
type Classification struct {
	// Arm is the verdict.
	Arm ClassificationArm
	// Reason is the judge's stated reason, kept as evidence.
	Reason string
	// Command is the recognized session command that made the running turn
	// uninterruptible. It is set only on ArmUninterruptibleTurn and is
	// UNSPECIFIED otherwise.
	Command conversationv1.SessionCommand
	// At is when the verdict landed.
	At time.Time
	// Turn is the running turn the verdict judged, when it judged one: an
	// ArmUninterruptibleTurn verdict names the context cut it waits behind,
	// and is retired when that turn ends (RetireVerdictsJudgedAgainst).
	Turn ids.TurnID
}

// Tombstone is why a held prompt was retired.
type Tombstone struct {
	// Kind names the retirement ("delivered", "dropped", "session_deleted").
	Kind string
	// At is when it was retired.
	At time.Time
}

// Coalescence is one held prompt folded into another standing in the same
// queue: INTO keeps its place and identity and takes SAID, and FROM is retired.
type Coalescence struct {
	// Into is the hold that takes the merged content and keeps its place.
	Into ids.TurnID
	// From is the hold folded into it, retired by the same transaction.
	From ids.TurnID
	// Said is INTO's whole content after the merge.
	Said *conversationv1.UserSaid
	// Retired is FROM's tombstone.
	Retired Tombstone
	// DiscardVerdict clears INTO's verdict with the merge, as an edit's
	// replacement does, because it was about the words the merge replaced.
	// False keeps it.
	DiscardVerdict bool
}

// Turn is a turn's durable record: the origin that survives a restart, the
// displaced capture a merge takes, and the idempotency claim.
type Turn struct {
	ID        ids.TurnID
	Workspace ids.WorkspaceID
	// Text is the submission's full text.
	Text string
	// Origin is the prompt's origin.
	Origin string
	// SentBy is the workspace whose agent sent the turn's prompt, set exactly
	// when Origin is PROMPT_ORIGIN_AGENT_SENT (sentby.go).
	SentBy *ids.WorkspaceID
	// Address is where the turn's output lands, nil for the root feed.
	Address *OutputAddress
	// Displaced marks a turn captured by a lease holder for exactly-once
	// resubmission at release.
	Displaced bool
	// StartedAt is when the turn was opened.
	StartedAt time.Time
	// ClosedAt is when it closed, nil while it runs.
	ClosedAt *time.Time
	// Close is how it ended, nil while it runs.
	Close *TurnClose
	// Question is a learn thread turn's question and origin (threads.go); nil
	// for every other turn.
	Question *ThreadQuestion
}

// TurnClose is how a turn ended.
type TurnClose int

// The turn closes.
const (
	// CloseCompleted is an ordinary agent-side completion.
	CloseCompleted TurnClose = iota
	// CloseFailed is an agent-side failure.
	CloseFailed
	// CloseKilled is a user interrupt.
	CloseKilled
	// CloseOrphaned is a close written for a turn that had no terminal when the
	// daemon reconciled.
	CloseOrphaned
	// CloseAgentDied is a turn the agent process (its shim) cut by dying on its
	// own: nobody ordered the death, and no terminal will ever arrive for it.
	CloseAgentDied
	// CloseFolded is a prompt the vendor folded into the running turn at a tool
	// boundary (conversation.v1.AgentPrompt.folded_into): it was delivered and
	// answered, but as part of that turn, so its own turn never ran and no
	// ending of its own is drawn.
	CloseFolded
	// CloseWithdrawn is a prompt sent to join the running turn that the vendor
	// gave back before taking it in, because an ask opened first
	// (conversation.v1.SessionJoinWithdrawn): its turn never ran, no ending of
	// its own is drawn, and the prompt is held again under a new turn.
	CloseWithdrawn
)

// Failed reports whether the close is the turn failing: its own failure, or
// the agent process dying under it.
func (c TurnClose) Failed() bool { return c == CloseFailed || c == CloseAgentDied }

// RecordedClose is a turn's durable close: how, and when.
type RecordedClose struct {
	How TurnClose
	At  time.Time
}

// DisplacedClaim is what ClaimDisplacedTurn took.
type DisplacedClaim struct {
	// Claimed is true for the one caller that took the displaced mark.
	Claimed bool
	// Closed is true when the claim also closed the turn, which was still open
	// (as CloseOrphaned: no terminal was ever seen for it).
	Closed bool
}

// ClaimStanding is what an idempotency claim found standing on its key.
type ClaimStanding int

// The claim standings.
const (
	// ClaimMinted is a first claim: the key is now bound to the offered turn,
	// unaccepted until the queue takes the submission.
	ClaimMinted ClaimStanding = iota
	// ClaimAccepted is a key whose submission the queue ACCEPTED (delivered or
	// durably held). Only this standing refuses a retry as a duplicate.
	ClaimAccepted
	// ClaimRedriven is a key whose earlier submission never reached
	// acceptance: its handler blocked, errored, was cancelled, or its process
	// died mid-submit. The retry is driven under the turn the claim was
	// ALREADY bound to, never the offered one, so a shim that did accept that
	// turn answers the repeat as a no-op.
	ClaimRedriven
)

// String renders a claim standing for a log record.
func (c ClaimStanding) String() string {
	switch c {
	case ClaimMinted:
		return "minted"
	case ClaimAccepted:
		return "accepted"
	case ClaimRedriven:
		return "redriven"
	default:
		return fmt.Sprintf("claim_standing(%d)", int(c))
	}
}

// IdempotencyClaim is what ClaimIdempotencyKey found and did.
type IdempotencyClaim struct {
	// Standing says which of the three answers this is.
	Standing ClaimStanding
	// Turn is the turn the key is bound to once the claim commits: the offered
	// turn for ClaimMinted, the first submission's turn for ClaimRedriven and
	// ClaimAccepted.
	Turn ids.TurnID
	// Evidence names the durable record that made an unstamped claim
	// ClaimAccepted in this transaction (EvidenceHeld, EvidenceTerminal);
	// empty for a claim that was already stamped, and for the other standings.
	Evidence string
	// Reopened reports that a ClaimRedriven cleared the turn's orphaned or
	// agent-died close, so the retry runs it as an open turn again.
	Reopened bool
}

// The durable evidence that makes an unstamped claim accepted.
const (
	// EvidenceHeld is a held_prompts row under the claimed turn.
	EvidenceHeld = "held_prompt"
	// EvidenceTerminal is the claimed turn's row closed by a vendor terminal.
	EvidenceTerminal = "turn_terminal"
)

// OrphanReport is what CloseOrphans closed, in one transaction.
type OrphanReport struct {
	// Turns are the turns closed (store.CloseOrphans).
	Turns []ids.TurnID
	// How is each closed turn's close: killed for a turn cut under its
	// session, orphaned for one whose submission was never accepted.
	How map[ids.TurnID]TurnClose
	// At is the instant stamped on every close.
	At time.Time
}

// OrphanCut says whether CloseOrphans owes the turns it closes a resumption.
type OrphanCut int

const (
	// ResumeCut owes each closed turn its resumption: Zettel, not the
	// user, took the session away under it, and the next serving session
	// continues it.
	ResumeCut OrphanCut = iota
	// LeaveCut owes nothing: the user ended the session (KillWorkspace).
	LeaveCut
)
