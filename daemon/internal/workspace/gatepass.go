package workspace

import (
	"context"
	"errors"
	"fmt"

	"zettel/daemon/internal/promptapi"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/logging/logsite"
)

// THE PROMPT QUEUE'S PASS OF A COLD GATE (promptqueue.GatePasser): `workspace
// pass-gate` made by the daemon for the prompts other workspaces' agents sent,
// which wait at the gate (owner ruling, 2026-11-25; promptqueue gatepass.go).
//
// A PASS IS ASKED ONLY OF A SERVED GATE, and a served gate is had only by
// waiting out the adoption (AwaitServedGate): at a handover the carried gate
// stands inside the adoption, before the rollout marks the workspace owned, so
// a pass asked for as it stood was refused not_yet_adopted and taken for one
// that had failed (2026-12-26 11:00:57Z).

// awaitServed waits, within the rollout's adoption bound, until this daemon
// has adopted WS or is known not to serve it, and answers whether it serves
// WS and whether there was an adoption to wait for.
func (v *verbs) awaitServed(ctx context.Context, ws ids.WorkspaceID) (served, waited bool, err error) {
	first, err := v.deps.Ownership.Standing(ctx, ws)
	if err != nil {
		return false, false, fmt.Errorf("read the serving standing of %s: %w", ws, err)
	}
	waited = first == StandingNotYetAdopted
	reached, err := v.deps.Ownership.AwaitAdopted(ctx, ws)
	if err != nil {
		return false, waited, fmt.Errorf("await the adoption of %s: %w", ws, err)
	}
	switch reached {
	case StandingOwned:
		return true, waited, nil
	case StandingTransferringAway:
		return false, waited, nil
	}
	return false, waited, fmt.Errorf("the adoption wait of %s ended at the standing %d", ws, reached)
}

// ServedGate is the cold gate of a workspace this daemon serves.
type ServedGate interface {
	// Pass answers the gate, when it stands, by the compaction PassColdGate
	// makes, and answers how that ended once its re-open settled.
	Pass(ctx context.Context) promptapi.GatePass
}

// AwaitServedGate implements Verbs.
func (v *verbs) AwaitServedGate(ctx context.Context, ws ids.WorkspaceID) (ServedGate, bool, error) {
	_, log, err := v.record(ctx, "AwaitServedGate", ws)
	if err != nil {
		return nil, false, err
	}
	served, waited, err := v.awaitServed(ctx, ws)
	if err != nil || !served {
		return nil, false, err
	}
	if waited {
		log.Info(opColdGate, "a prompt met the cold gate before this daemon adopted the workspace; the gate's pass waited for the adoption", nil)
	}
	return servedGate{v: v, ws: ws}, true, nil
}

// servedGate is the cold gate of a workspace this daemon has adopted.
type servedGate struct {
	v  *verbs
	ws ids.WorkspaceID
}

// Pass implements ServedGate.
func (g servedGate) Pass(ctx context.Context) promptapi.GatePass {
	outcome, answered, err := g.v.compactColdGate(ctx, "PassColdGateForPrompts", g.ws,
		logsite.Msg("an agent's prompt waits at the cold gate; it is passed by a compaction at once"))
	switch {
	case err != nil && (ctx.Err() != nil || gateNotPassable(err)):
		return promptapi.GatePass{End: promptapi.GatePassNone, Err: err}
	case err != nil:
		return promptapi.GatePass{End: promptapi.GatePassNotBegun, Err: err}
	case !answered:
		return promptapi.GatePass{End: promptapi.GatePassNone}
	}
	switch outcome.Outcome {
	case GateAnswerResumed:
		return promptapi.GatePass{End: promptapi.GatePassUp}
	case GateAnswerAbandoned:
		return promptapi.GatePass{End: promptapi.GatePassNone, Err: outcome.Err}
	case GateAnswerFailed:
		if !outcome.CompactionBegan {
			return promptapi.GatePass{End: promptapi.GatePassNotBegun, Err: outcome.Err}
		}
		return promptapi.GatePass{End: promptapi.GatePassFailed, Err: outcome.Err}
	}
	panic(undeclaredGateOutcome(outcome))
}

// gateNotPassable reports whether ERR, an answer refused before its re-open,
// says the gate is not this daemon's to pass now, which is no failure: the
// workspace left this daemon or was disabled since the pass was asked, or
// another answer took the gate first. EACH IS REFUSED BEFORE THE GATE IS
// TAKEN, so none stands it again to be passed in a loop.
func gateNotPassable(err error) bool {
	if _, refused := StandingRefusal(err); refused {
		return true
	}
	var refusal *Refusal
	return errors.As(err, &refusal) && (refusal.Arm == ArmNoColdGate || refusal.Arm == ArmWorkspaceDisabled)
}

const (
	// BriefColdGatePassFailed is the notice a workspace's agent is told when
	// the pass of a cold gate its prompt started compacted and failed.
	BriefColdGatePassFailed = "workspace-cold-gate-pass-failed"
	// BriefColdGatePassNotBegun is the notice when the pass failed before any
	// compaction began.
	BriefColdGatePassNotBegun = "workspace-cold-gate-pass-not-begun"
)

// TellColdGatePassFailed implements Verbs: SENDER's agent is
// told how PASS, the pass of WS's cold gate its prompt started, failed, and
// that its prompt waits at the gate for the user's answer. A notice that
// cannot be composed or queued is recorded at ERROR where it failed.
func (v *verbs) TellColdGatePassFailed(ctx context.Context, sender, ws ids.WorkspaceID, pass promptapi.GatePass) {
	_, log, err := v.owned(ctx, "TellColdGatePassFailed", sender)
	if err != nil {
		return
	}
	brief := BriefColdGatePassFailed
	if pass.End == promptapi.GatePassNotBegun {
		brief = BriefColdGatePassNotBegun
	}
	name := string(ws)
	if record, err := v.deps.DB.Workspace(ctx, ws); err == nil {
		name = record.Name
	} else {
		log.Error(opColdGate, "could not read the workspace whose cold gate pass failed; its sender is told its id", dlog.Context{"gated": string(ws), "cause": err.Error()})
	}
	notice, err := v.composeBrief(ctx, log, opColdGate, brief, map[string]string{"workspace": name, "why": pass.Err.Error()})
	if err != nil {
		return
	}
	turn, _, err := v.queueDeferredBrief(ctx, log, opColdGate, sender, notice, conversationv1.PromptOrigin_PROMPT_ORIGIN_DERIVED_WORKSPACE_NOTICE,
		"the sender's", "the failed cold gate pass's notice")
	if err != nil {
		return
	}
	log.Info(opColdGate, "told the sender its prompt's pass of the cold gate failed", dlog.Context{"gated": string(ws), "turn": string(turn), "pass": pass.End.String()})
}

// phaseSink is what takes each compaction phase the shim relays: a compaction
// that states a phase has begun, and OnPhase is told it. Nil when nobody asks
// for either.
func (r ColdResume) phaseSink() func(*conversationv1.SessionCompactionProgress) {
	if r.CompactionBegan == nil {
		return r.OnPhase
	}
	return func(progress *conversationv1.SessionCompactionProgress) {
		r.CompactionBegan.Store(true)
		if r.OnPhase != nil {
			r.OnPhase(progress)
		}
	}
}
