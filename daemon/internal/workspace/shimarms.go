package workspace

import (
	"errors"
	"fmt"

	shimv1 "zettel/proto/shim/v1"

	"zettel/daemon/internal/shimclient"
)

// The shim's own refusal arm names, spelled exactly as the shim.v1 failure
// oneofs spell them. They are constants because each one becomes a row in
// daemon/ERROR-ARMS.md and a verb's answer to the caller, and the three must
// not drift.
const (
	// ArmShimAnswerMismatch is an answer whose shape the shim rejected.
	ArmShimAnswerMismatch = "answer_mismatch"
	// ArmShimEffortNotLanded is SetSessionEffortFailure.not_landed: the change
	// waited for the turn's end and a later one, or a stand-down, came first.
	// Nobody refused the level.
	ArmShimEffortNotLanded = "not_landed"
	// ArmShimNotDeliverable is the SDK limit landed in landing 3: a prompt
	// addressed to a subagent has NO SDK ROUTE. It is answered honestly rather
	// than swallowed — the control is not hidden this wave, so the caller is
	// told the route does not exist.
	ArmShimNotDeliverable = "not_deliverable"
	// ArmShimAgentBusy is the shim's UpdateAgentFailure.agent_busy (landing 7):
	// the addressed subagent's OWN turn is already open, so the prompt has no
	// place to land. The daemon never judges a subagent's turn itself; it
	// relays the shim's verdict.
	ArmShimAgentBusy = "agent_busy"
	// ArmShimQueryRefusedToEnd is a session kill the vendor query would not
	// honor.
	ArmShimQueryRefusedToEnd = "query_refused_to_end"
	// ArmShimRefused is InterruptError.shim_refused: the shim would not perform
	// the kill and named no arm the contract carries — an unset kind oneof, or
	// a failure at the transport under it. It carries the shim's own words as
	// `detail`, and is the FALLTHROUGH, never a substitute for an arm the shim
	// did name.
	ArmShimRefused = "shim_refused"
)

// standingDowner is the slice of a shim client that says whether this daemon
// is standing it down (shimclient.Client.StandingDown).
type standingDowner interface {
	StandingDown() bool
}

// shimRefused is THE ONE READING of a shim verb's typed refusal: VERB refused
// with ARM and the shim's DETAIL, answered by CLIENT.
//
// A REFUSAL FROM A SHIM THIS DAEMON IS STANDING DOWN IS THE SHIM GOING, not
// the vendor's verdict: ending the session closes the vendor's query, and a
// call in flight is refused for it (2026-11-25 18:02:50, prod-mediator: a
// SetSessionEffort was answered vendor_refused "Query closed before response
// received" by the shim a skills_changed bounce was standing down). It is
// answered as shimclient.ErrStandDownOrdered, the same answer as a call the
// stand-down cut at the transport, with the refusal kept in the chain, so
// every caller that reads the arm (AsShimRefusal, ShimRefusal.Is) still
// reads it and every caller that reads the stand-down records it at INFO.
//
// KillSession's refusal never goes through here: the kill itself raises the
// latch, so its every refusal would read as the stand-down it is refusing.
func shimRefused(client standingDowner, verb, arm, detail string) error {
	refusal := &ShimRefusal{Verb: verb, Arm: arm, Detail: detail}
	if client.StandingDown() {
		return fmt.Errorf("%w: %w", shimclient.ErrStandDownOrdered, refusal)
	}
	return refusal
}

// refusedNoSession reports whether ERR is a shim's refusal because it holds
// no session, whatever verb was refused. THE ONE such check (shimarms_test.go
// holds every caller to it).
func refusedNoSession(err error) bool {
	var refusal *ShimRefusal
	return errors.As(err, &refusal) && refusal.Arm == ArmShimNoSession
}

// updateAgentArm names an UpdateAgent failure's arm.
func updateAgentArm(failure *shimv1.UpdateAgentFailure) string {
	switch failure.GetKind().(type) {
	case *shimv1.UpdateAgentFailure_UnknownAgent:
		return ArmShimUnknownAgent
	case *shimv1.UpdateAgentFailure_NoOpenAsk:
		return ArmShimNoOpenAsk
	case *shimv1.UpdateAgentFailure_AnswerMismatch:
		return ArmShimAnswerMismatch
	case *shimv1.UpdateAgentFailure_NothingRunning:
		return ArmShimNothingRunning
	case *shimv1.UpdateAgentFailure_NoSession:
		return ArmShimNoSession
	case *shimv1.UpdateAgentFailure_NotDeliverable:
		return ArmShimNotDeliverable
	case *shimv1.UpdateAgentFailure_AgentBusy:
		return ArmShimAgentBusy
	default:
		return ArmShimUnspecified
	}
}

// stopBashArm names a StopBash failure's arm.
func stopBashArm(failure *shimv1.StopBashFailure) string {
	switch failure.GetKind().(type) {
	case *shimv1.StopBashFailure_UnknownWork:
		return ArmShimUnknownWork
	case *shimv1.StopBashFailure_AlreadyEnded:
		return ArmShimAlreadyEnded
	default:
		return ArmShimUnspecified
	}
}

// killTurnArm names a KillTurn failure's cause.
func killTurnArm(failure *shimv1.KillTurnFailure) string {
	switch failure.GetCause().(type) {
	case *shimv1.KillTurnFailure_Live:
		return ArmShimTurnLive
	case *shimv1.KillTurnFailure_NotTheOpenTurn:
		return ArmShimNotTheOpenTurn
	case *shimv1.KillTurnFailure_NoTurnOpen:
		return ArmShimNoTurnOpen
	case *shimv1.KillTurnFailure_NoSession:
		return ArmShimNoSession
	default:
		return ArmShimUnspecified
	}
}

// killSessionArm names a KillSession failure's cause.
func killSessionArm(failure *shimv1.KillSessionFailure) string {
	switch failure.GetCause().(type) {
	case *shimv1.KillSessionFailure_Live:
		return ArmShimTurnLive
	case *shimv1.KillSessionFailure_NoSession:
		return ArmShimNoSession
	case *shimv1.KillSessionFailure_QueryRefusedToEnd:
		return ArmShimQueryRefusedToEnd
	default:
		return ArmShimUnspecified
	}
}

// The RollBackSession failure arms (shim.v1 RollBackSessionFailure.cause).
const (
	ArmShimPromptNotRecorded = "prompt_not_recorded"
)

// rollBackSessionArm names a RollBackSession failure's cause, and the vendor's
// own words when the arm carries them (a refusal's message, the reason files
// cannot be restored): those words are what the user is shown. The live_work
// cause never reaches it: rollBackSession answers that one as a
// *RollbackEndsWork, which carries the work.
func rollBackSessionArm(failure *shimv1.RollBackSessionFailure) (arm, vendor string) {
	switch cause := failure.GetCause().(type) {
	case *shimv1.RollBackSessionFailure_NoSession:
		return ArmShimNoSession, ""
	case *shimv1.RollBackSessionFailure_PromptNotRecorded:
		return ArmShimPromptNotRecorded, ""
	case *shimv1.RollBackSessionFailure_UnseenPrompt:
		return ArmShimUnseenPrompt, cause.UnseenPrompt.GetVendorPromptUuid()
	case *shimv1.RollBackSessionFailure_FilesNotRestorable:
		return ArmShimFilesNotRestorable, cause.FilesNotRestorable.GetVendorMessage()
	default:
		return ArmShimUnspecified, ""
	}
}
