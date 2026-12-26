package promptapi

import (
	"fmt"
)

// A PROMPT IS HELD FOR A COLD GATE IF AND ONLY IF THE GATE STANDS (owner
// ruling, 2026-12-22; docs/design/protobuf-design/cold-gate-answer-holds.md). No
// stored hold says "cold gate": a prompt at a parked session waits on the
// session (promptstate.HoldReconnect), as any prompt whose session is not up does, and
// is DRAWN at the gate exactly while the gate stands (publishTray). So a gate
// that is gone, however it went, holds nothing: what waited is delivered once
// the session is up, and nothing here asks how the gate went.
//
// THE ONE EXCEPTION IS CLEAR, the gate's big red button: it DISCARDS what
// waits, before the session is brought back. The gate's answer calls
// ColdGateAnswered before it starts the re-open, and the re-open is the only
// thing that raises the session-up release, so a discarded prompt is never
// delivered by the release the answer itself causes.

// GateFate is what a cold gate's answer does to the prompts held at it.
type GateFate int

// The fates.
const (
	// GateDiscard discards them (the clear answer).
	GateDiscard GateFate = iota + 1
	// GateSend sends them once the remediated session is up (the pay and
	// compact answers).
	GateSend
)

// String names a fate, for logs.
func (f GateFate) String() string {
	switch f {
	case GateDiscard:
		return "discard"
	case GateSend:
		return "send"
	default:
		return fmt.Sprintf("gate_fate(%d)", int(f))
	}
}
