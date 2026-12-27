package workspaceapi

import (
	"errors"
	"fmt"

	"zettel/daemon/internal/promptapi"
)

const (
	// ArmShimUnknownAgent is an agent the shim does not know: the addressed row
	// is stale.
	ArmShimUnknownAgent = "unknown_agent"
	// ArmShimNoOpenAsk is an answer to an ask the shim has already closed.
	ArmShimNoOpenAsk = "no_open_ask"
	// ArmShimNothingRunning is a stop with nothing to stop.
	ArmShimNothingRunning = "nothing_running"
	// ArmShimNoSession is a shim verb against a session that is not up.
	ArmShimNoSession = "no_session"
	// ArmShimQueryDead is StartTurnFailure.query_dead: the session's vendor
	// query is gone for good and the daemon restarts the session for it. The
	// queue holds the prompt for that (promptqueue.ErrShimQueryDead).
	ArmShimQueryDead = "query_dead"
	// ArmShimUnknownWork is a detached shell the shim does not know.
	ArmShimUnknownWork = "unknown_work"
	// ArmShimAlreadyEnded is a detached shell that has already finished.
	ArmShimAlreadyEnded = "already_ended"
	// ArmShimTurnLive is a kill the shim refused because the turn is still
	// live. KillTurn no longer produces it (an unforced kill spares detached
	// work); KillSession still does.
	ArmShimTurnLive = "live"
	// ArmShimNotTheOpenTurn is a kill naming a turn that is not the open one.
	ArmShimNotTheOpenTurn = "not_the_open_turn"
	// ArmShimNoTurnOpen is a kill with no turn open.
	ArmShimNoTurnOpen = "no_turn_open"
	// ArmShimModelNotInCatalog is SetSessionModelFailure.model_not_in_catalog:
	// the shim's own catalog does not carry the model. The daemon's own
	// `SetModelError` spells the SAME condition `not_in_catalog`, so the rpc
	// handler RENAMES this arm onto that one rather than let the shim's
	// spelling answer as an unlanded arm.
	ArmShimModelNotInCatalog = "model_not_in_catalog"
	// ArmShimCold is SetSessionModelFailure.cold: the switch would discard a
	// warm cache above the threshold the daemon stated. `SetModelError` spells
	// it with the SAME name (landing 10), so it relays by name; the daemon's
	// own policy keeps it from arising (see sender.SetModel), and the
	// remediation menu (pay | clear | compact) is the cold gate row's.
	ArmShimCold = "cold"
	// ArmShimAskOpen is StartTurnFailure.ask_open: a prompt sent to join the
	// running turn while an ask blocks the vendor. The queue keeps it held for
	// the running turn's end (promptqueue.ErrAskOpen).
	ArmShimAskOpen = "ask_open"
	// ArmShimPromptRecorded is StartTurnFailure.prompt_recorded: the vendor's
	// transcript already records the turn's prompt, so the shim never pushes it
	// again (promptqueue.ErrPromptRecorded).
	ArmShimPromptRecorded = "prompt_recorded"
	// ArmShimNoTurnToJoin is StartTurnFailure.no_turn_to_join: a prompt sent
	// to join the running turn while no turn is open on the shim to join. The
	// queue keeps it held for the running turn's end
	// (promptqueue.ErrNoTurnToJoin).
	ArmShimNoTurnToJoin = "no_turn_to_join"
	// ArmShimUnspecified is a failure whose kind oneof is unset, which is
	// illegal on the wire and is surfaced rather than guessed at.
	ArmShimUnspecified = "unspecified"
)

// ShimRefusal is one shim verb's TYPED refusal, carried up to the verb that
// asked so the caller learns WHICH refusal it was rather than a sentence.
//
// It exists because the shim's failure oneofs are the only place that
// distinguishes "the row you clicked is stale" from "the SDK has no route for
// this at all", and collapsing both into one error string would have the verbs
// answer every shim refusal identically.
type ShimRefusal struct {
	// Verb is the shim verb that refused.
	Verb string
	// Arm is the failure oneof's arm name.
	Arm string
	// Detail is the shim's own sentence, kept as evidence.
	Detail string
}

// Is matches promptqueue.ErrShimHasNoSession for a StartTurn the shim refused
// because it holds no session: the queue holds that prompt under the
// reconnect hold rather than retiring it, and promptqueue.ErrShimQueryDead for
// one refused because its vendor query is dead, held the same way until the
// daemon has restarted the session. It matches promptqueue.ErrAskOpen
// for a join the shim refused because an ask blocks the vendor: the queue
// keeps that prompt held for the running turn's end, and
// promptqueue.ErrNoTurnToJoin for a join the shim refused because no turn is
// open there to join, which the queue holds the same way. It matches
// promptqueue.ErrPromptRecorded for a start or a join whose prompt the vendor
// already recorded: the queue retires that entry as delivered.
func (r *ShimRefusal) Is(target error) bool {
	if r.Verb != "StartTurn" {
		return false
	}
	switch target {
	case promptapi.ErrShimHasNoSession:
		return r.Arm == ArmShimNoSession
	case promptapi.ErrShimQueryDead:
		return r.Arm == ArmShimQueryDead
	case promptapi.ErrAskOpen:
		return r.Arm == ArmShimAskOpen
	case promptapi.ErrNoTurnToJoin:
		return r.Arm == ArmShimNoTurnToJoin
	case promptapi.ErrPromptRecorded:
		return r.Arm == ArmShimPromptRecorded
	default:
		return false
	}
}

// KillRefusedLive reports that this refusal is a KillTurn the shim declined
// because the turn is still LIVE. The shim no longer produces it: an unforced
// kill interrupts the synchronous turn and leaves detached work running. So
// one arriving is a CONTRACT BREACH, and the prompt queue matches it
// structurally (via a package-local interface) to name the breach rather than
// bury it among ordinary refusals.
func (r *ShimRefusal) KillRefusedLive() bool {
	return r.Verb == "KillTurn" && r.Arm == ArmShimTurnLive
}

// KillFoundNoTurnOpen reports that this refusal is a KillTurn that found no
// turn open: the turn it named had already ended, or had closed leaving only
// detached work, which an unforced kill never stops. For an interjection that
// is an expected race, not a fault — the turn ended on its own — and the
// prompt queue matches it structurally to narrate it at info.
func (r *ShimRefusal) KillFoundNoTurnOpen() bool {
	return r.Verb == "KillTurn" && r.Arm == ArmShimNoTurnOpen
}

// KillRefusedNotTheOpenTurn reports that this refusal is a KillTurn naming a
// turn that is not the shim's open one. For an interjection whose turn has
// since ended and been followed by the next, that is an expected race, and the
// prompt queue matches it structurally to tell it from a real disagreement.
func (r *ShimRefusal) KillRefusedNotTheOpenTurn() bool {
	return r.Verb == "KillTurn" && r.Arm == ArmShimNotTheOpenTurn
}

// Error renders the verb, the arm and the shim's own words, because the
// evidence is the point.
func (r *ShimRefusal) Error() string {
	if r.Detail == "" {
		return fmt.Sprintf("shim %s refused: %s", r.Verb, r.Arm)
	}
	return fmt.Sprintf("shim %s refused: %s: %s", r.Verb, r.Arm, r.Detail)
}

// AsShimRefusal reports whether err is a typed shim refusal, which is how a
// verb decides between propagating a named arm and reporting a transport
// failure.
func AsShimRefusal(err error) (*ShimRefusal, bool) {
	var refusal *ShimRefusal
	if errors.As(err, &refusal) {
		return refusal, true
	}
	return nil, false
}

// Benign reports whether this refusal is a DOMAIN OUTCOME rather than a
// failure: the thing the caller asked to stop was already not running. Those
// answer as success — "nothing running" is an answer — so a verb never turns
// one into a refusal.
func (r *ShimRefusal) Benign() bool {
	switch r.Arm {
	case ArmShimNothingRunning, ArmShimAlreadyEnded, ArmShimNoTurnOpen:
		return true
	default:
		return false
	}
}

// GoneFromTheSweep reports whether this refusal means the swept item is no
// longer there to stop: the shim has forgotten the agent or the shell run
// entirely. It is DISTINCT from Benign, which is the answer a SINGLE addressed
// stop gives its caller — an addressed row the shim has forgotten is a stale
// row the caller clicked, and it is told so by name.
//
// A FAN-WIDE sweep never addresses a specific item, so it has no such row to
// report on: it walks the freeness read's snapshot, and an item the shim has
// already dropped between that read and the stop is exactly the state the
// caller asked for. Answering it with a per-agent arm the Interrupt contract
// does not carry (endpoint_interrupt.proto's InterruptError has no
// `unknown_agent`) would fail a stop that in fact succeeded.
func (r *ShimRefusal) GoneFromTheSweep() bool {
	switch r.Arm {
	case ArmShimUnknownAgent, ArmShimUnknownWork:
		return true
	default:
		return r.Benign()
	}
}

const (
	ArmShimUnseenPrompt       = "unseen_prompt"
	ArmShimVendorRefused      = "vendor_refused"
	ArmShimFilesNotRestorable = "files_not_restorable"
)
