package promptstate

import (
	"errors"
	"fmt"
	"time"

	"zettel/daemon/internal/ids"
	conversationv1 "zettel/proto/conversation/v1"
)

// ArrivalWaitReason is why a prompt delivered on arrival cannot go yet, and so
// which event ends its wait. Its stored values are persisted and never reused.
type ArrivalWaitReason int

// The arrival wait reasons. Each names the event that ends it.
const (
	ArrivalWaitUnspecified ArrivalWaitReason = iota
	// WaitSession: the workspace's session does not serve (no shim, no
	// started session, no watcher, a hibernation being revived, the shim
	// refusing the turn for having no session). Ended by the session coming
	// up (promptqueue's session-up release).
	WaitSession
	// WaitColdGate: the session is parked at its cold gate, which a prompt
	// never answers. Ended by the user's answer to the gate.
	WaitColdGate
	// WaitBounce: the workspace's shim is being replaced (a bounce's drain, a
	// restart lease). Ended by the replacement's session coming up.
	WaitBounce
	// WaitShutdown: the daemon is draining to exit (the drain lease). Ended
	// by the successor daemon's boot, which drives every stored wait.
	WaitShutdown
	// WaitMerge: a merge drives the workspace's session under its lease.
	// Ended by the lease's release.
	WaitMerge
	// WaitTurnEnd: a turn runs that takes no join (a context cut, a turn the
	// vendor started on its own, an ask blocking the vendor). Ended by that
	// turn's end.
	WaitTurnEnd
	// WaitVendor: the vendor refuses the session that is up (a usage limit, a
	// billing or authentication refusal, a retry). Ended by the vendor
	// serving the session again.
	WaitVendor
	// WaitShimCall: a shim call that opens no turn is in flight, and the
	// queue makes one call at a time. Ended by the call's settle.
	WaitShimCall
	ArrivalWaitSentinel
)

// String names the reason in records.
func (r ArrivalWaitReason) String() string {
	switch r {
	case WaitSession:
		return "session"
	case WaitColdGate:
		return "cold_gate"
	case WaitBounce:
		return "bounce"
	case WaitShutdown:
		return "shutdown"
	case WaitMerge:
		return "merge"
	case WaitTurnEnd:
		return "turn_end"
	case WaitVendor:
		return "vendor"
	case WaitShimCall:
		return "shim_call"
	}
	return fmt.Sprintf("arrival_wait_reason(%d)", int(r))
}

// Valid reports whether the reason is a declared one.
func (r ArrivalWaitReason) Valid() bool {
	return r > ArrivalWaitUnspecified && r < ArrivalWaitSentinel
}

// ArrivalWait is one prompt delivered on arrival that waits, under its named
// reason, for the event that ends the wait.
type ArrivalWait struct {
	// Workspace is the workspace the prompt is addressed to.
	Workspace ids.WorkspaceID
	// Turn is the turn minted for the prompt; it names the wait.
	Turn ids.TurnID
	// Said is the prompt.
	Said *conversationv1.UserSaid
	// Origin is the prompt's origin, as conversation.v1.PromptOrigin spells it.
	Origin string
	// SentBy is the workspace whose agent sent it, set exactly when Origin is
	// PROMPT_ORIGIN_AGENT_SENT.
	SentBy *ids.WorkspaceID
	// QueuedAt is when the prompt first arrived. A wait recorded again under
	// a new reason keeps it.
	QueuedAt time.Time
	// Reason is why it cannot go yet.
	Reason ArrivalWaitReason
	// Why is the reason in words, for the record.
	Why string
	// GatePassSpent is that a pass of the cold gate made for the prompt began
	// its compaction and failed. PutArrivalWait never writes it (wsm's
	// SpendGatePasses).
	GatePassSpent bool
}

// ErrNotDeliveredOnArrival is a wait recorded for a prompt whose origin is
// held, not delivered on arrival.
var ErrNotDeliveredOnArrival = errors.New("wsm: only a prompt delivered on arrival waits under an arrival wait")

// ErrHeldOnArrival is a hold recorded for a prompt delivered on arrival, which
// is never held.
var ErrHeldOnArrival = errors.New("wsm: a prompt delivered on arrival is never held")
