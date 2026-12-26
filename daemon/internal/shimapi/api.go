package shimapi

import (
	"time"
)

// LinkState is the daemon-to-shim hop of connectivity truth.
type LinkState int

// The link states. They are the keys of render-colors.json's
// topbar_connectivity table.
const (
	// LinkDialing is a connection being established for the first time.
	LinkDialing LinkState = iota
	// LinkConnected is a serving connection.
	LinkConnected
	// LinkRedialing is a broken connection to a still-running process, being
	// retried forever with backoff.
	LinkRedialing
	// LinkDead is a connection whose process is gone. Redial stops here,
	// because the evidence — not a retry count — decided.
	LinkDead
)

// ExitInfo is a dead shim's decoded exit plus the evidence kept for it.
type ExitInfo struct {
	// PID is the process that exited.
	PID int
	// Code is the exit status, when it exited normally.
	Code int
	// Signal is the signal that killed it, empty when none did.
	Signal string
	// Stderr is the captured stderr ring buffer: the failure evidence.
	Stderr string
	// Attribution is the kill this daemon asked for, nil when the process died
	// on its own. This is how a supervised kill is told from a crash.
	Attribution *KillAttribution
	// Inferred reports that NO wait status was ever observed and the departure
	// was CONCLUDED from evidence — a refused socket over a free workspace
	// lock, or a socket already gone when the daemon went to stop it.
	//
	// It exists because an adopted shim is not this daemon's child, so there is
	// no exit to decode and Code carries the sentinel -1 rather than a status.
	// Read as a status, that sentinel says "signalled death" about a shim this
	// daemon asked to leave and that left exactly as asked. Nothing else may
	// set it: an inferred departure NOBODY asked for is still a death, and
	// still loud.
	Inferred bool
	// At is when this client concluded the process was gone: the wait status
	// was read, or the departure was inferred. Nothing the process wrote can
	// be later than it, which is what lets a bring-up account for the last
	// writer of the process's transcript.
	At time.Time
}

// KillAttribution records who asked for a kill and why, so a supervised stop
// is never misread as a crash.
type KillAttribution struct {
	// Actor names the asking component ("workspace.kill", "rollout.relaunch",
	// "drain").
	Actor string
	// Reason is the human-readable cause.
	Reason string
	// Force reports whether the kill skipped the graceful path.
	Force bool
}

// shimTeardownWorstCase is the whole of the shim's own graceful teardown, as
// the shim states it: the teardown spends at most FIVE of its per-stage
// `WATCHER_CONCLUSION_BUDGET_MS` budgets back to back (1s each,
// agent-shim/claude/shim/src/engine/session.ts) -- the vendor's interrupt and
// per-task stops, the message loop's end, the book-head read, the tails' end
// and the bash tails -- and that teardown runs INSIDE the `KillSession` rpc the
// stand bound below covers. It was FOUR until the vendor's half was bounded
// (2026-10-02): unbounded, a stuck vendor kept a forced KillSession from ever
// answering.
const shimTeardownWorstCase = 5 * time.Second

// standBoundMargin is what separates the stand bound from the sum of the two
// promises nested inside it. MEASURED, the whole daemon-side stop takes 9ms p50
// and 15ms max across 104 e2e runs, so this is not headroom anything healthy
// consumes -- it exists so that a shim spending its own last resort in full,
// and a kill spending its grace in full, still both land INSIDE this bound
// rather than exactly on it.
const standBoundMargin = 500 * time.Millisecond

// DefaultStandBound is how long the idle sweep gives ONE shim round trip --
// the Hibernate directive, or the graceful KillSession that follows its ack --
// before it gives that workspace up for this pass.
//
// THE SWEEP RUNS ON THE DRAIN LOOP'S OWN GOROUTINE, so an unbounded call there
// is not one wedged workspace, it is the whole controller: no later pass, no
// other workspace, and no standing schedule ever fires again.
//
// IT IS A SUM OF WHAT IT CONTAINS, not a round number chosen alongside them.
// The graceful `KillSession(..., false)` this bounds is two stops in sequence,
// and both are inside it:
//
//   - the shim's own teardown, inside the rpc: shimTeardownWorstCase, 5s;
//   - the process stop that follows it: shimclient.GracefulKillBound, the
//     SIGTERM grace (1.25s) plus the SIGKILL and the reap (250ms);
//   - standBoundMargin, 500ms, so both land inside this rather than on it.
//
// IT USED TO BE 5s WHILE THE KILL GRACE WAS ALSO 5s, set independently, and
// that is a bound that can never observe what it contains: the daemon gave up
// on the workspace at the exact moment the shim would have been SIGKILLed and
// reported a shim it was still stopping as leaked. Two equal numbers are two
// different promises colliding, never a nesting.
//
// `now` FORCES, so a forced Kill skips the SIGTERM wait and pays only the
// escalation half of GracefulKillBound. The graceful path (the idle sweep's
// `KillSession(..., false)`) is the one that pays the grace, and it is the one
// this is sized for.
const DefaultStandBound = shimTeardownWorstCase + GracefulKillBound + standBoundMargin

// State is what a probe could determine.
type State int

// The probe states. "Could not tell" is never read as free.
const (
	// StateUnknown means the probe failed for a reason other than the lock
	// being held — a missing directory, a permission error. Never read as
	// free.
	StateUnknown State = iota
	// StateFree means the probe took and released the lock: no live shim holds
	// this conversation.
	StateFree
	// StateHeld means the probe got EWOULDBLOCK: a live shim holds it. A fresh
	// daemon boot reads this as "a surviving shim owns this conversation",
	// even before that shim dials in.
	StateHeld
)

// String names the state for a log record.
func (s State) String() string {
	switch s {
	case StateFree:
		return "free"
	case StateHeld:
		return "held"
	default:
		return "unknown"
	}
}
