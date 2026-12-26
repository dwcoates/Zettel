package shimapi

import (
	"errors"
	"time"
)

// DefaultKillGrace is how long a SIGTERMed shim has to exit before the
// SIGKILL. Bounded, because a wedged shim must not wedge the daemon's
// shutdown.
//
// IT IS THE SHIM'S OWN SINGLE-STAGE LAST RESORT PLUS A MARGIN, not a round
// number and not a guess. The shim's SIGTERM stand-down runs the teardown
// whose per-stage bound is `WATCHER_CONCLUSION_BUDGET_MS` (1s,
// agent-shim/claude/shim/src/engine/session.ts), so a grace at or below 1s
// would SIGKILL a shim that was still legitimately concluding one tail; 250ms
// on top of that is the margin. Against the measurement above, 1250ms is ~187x
// the Node shim's observed maximum and ~1760x the fake shim's, so nothing
// healthy is anywhere near it.
//
// IT DOES NOT COVER FOUR STAGES BACK TO BACK, and that is deliberate rather
// than an oversight. Every graceful path in this daemon sends SIGTERM only
// AFTER the `KillSession` rpc has already run that teardown -- the drain's
// sweep, the relaunch engine's stand-down, and `Fleet.KillSession` itself all
// ask before they signal -- so the SIGTERM handler is re-entering a teardown
// that has already concluded. The one path that signals without asking first
// (`abandonBringUp`) has no session to tear down at all.
const DefaultKillGrace = 1250 * time.Millisecond

// ErrSIGKILLed marks a graceful Kill whose caller's bound ended inside the
// grace: the SIGKILL has gone out, so the process is ending and only its reap
// is still owed. A caller reads it as a shim that is gone, never as one that
// may still run (workspace.Fleet's teardown records the session's end by it).
var ErrSIGKILLed = errors.New("the shim was SIGKILLed")

// EscalationBound is the room a caller must leave AFTER the grace for the
// SIGKILL to be delivered and its exit decode to land. SIGKILL is not
// negotiable and the reap that follows it is the kernel handing over a wait
// status already waiting to be read: measured sub-millisecond on every kill in
// this package's suite, so 250ms is two orders of magnitude of headroom.
const EscalationBound = 250 * time.Millisecond

// GracefulKillBound is the whole of a graceful Kill's worst case: the SIGTERM
// grace, then the SIGKILL and the reap after it. A caller whose own bound is
// smaller than this CANNOT observe the escalation -- it gives up at the exact
// moment the shim would have been SIGKILLed and reports a shim this daemon is
// still stopping as leaked. `DefaultStandBound` is derived from it for
// that reason.
const GracefulKillBound = DefaultKillGrace + EscalationBound

// DefaultAdoptBound is how long ONE adoption of an already-running shim may
// take before the caller stops waiting on it.
//
// AN ADOPTION THAT IS NOT BOUNDED NEVER ENDS. `bringUp` is a dial ladder with
// no attempt limit, and for an ADOPTED client the only two ways out besides
// success are the caller's context and `witnessAdoptedDeath` -- which
// concludes death only when the socket is gone AND the workspace lock reads
// FREE. A lock that reads HELD for a shim whose socket path is gone satisfies
// neither, so the ladder redials that forever, by design, in silence at DEBUG.
//
// Two runs of this have now been paid for. The boot sequence hit it first (a
// daemon that listened for ten hours with its accept queue at 128/128 and
// answered nothing) and bounded its own adoption. The fleet's did not, and the
// same shape then stranded a prompt: realtest 7's parent workspace took a
// prompt at 14:35:43, the queue held it under `session_starting` and started
// the background revival, the revival called Adopt, and between
// "adopting a running shim" and the three-minute give-up the workspace's log
// carried nothing at all -- no "adopted a running shim", no "adoption failed".
// A held prompt writes no `turns` row, so the harness polling `turns` saw
// nothing, and the fork that needed the parent's conversation had none.
//
// Sized as a small multiple of a healthy adoption, which is a local AF_UNIX
// connect plus the shim's first pushed diagnostics frame -- healthy or not,
// because an unhealthy arm is an ANSWER and adopts (awaitDiagnostics);
// milliseconds, and `shimsocket.DialTimeout` already bounds the connect at 2s.
// 10s is ~5x that one bounded connect, so a shim that is merely busy is still
// adopted and one that is unreachable costs a bounded wait and a loud refusal
// instead of a caller that never returns.
const DefaultAdoptBound = 10 * time.Second

// ErrStandDownOrdered marks a shim call that failed because THIS DAEMON had
// already asked the shim to stand down. It is the difference between a shim
// that broke and a shim that did what it was told: the call still fails and
// the error is still returned, but every consumer that reports the failure can
// tell which of the two it is looking at.
//
// MEASURED, realtest run 2026-09-13T16:20:34. A deploy's SIGTERM landed inside
// the boot's own bring-up, the drain force-stopped the workspace's shim, and
// the StartSession that was in flight to that shim came back `unavailable:
// unexpected EOF` -- recorded as an ERROR by the client, again by the fleet
// ("the StartSession call failed") and a third time by the boot ("an open
// workspace's session did not come up"), on three consecutive daemon
// generations, for a teardown the same process had ordered nine milliseconds
// earlier and recorded at info on the line above.
var ErrStandDownOrdered = errors.New("the shim was stood down by this daemon")

// ErrShimDied marks a shim call or stream open that failed because the shim
// process died under it. The failure is still returned with the transport
// error in its chain; the death itself is recorded once, by
// `daemon.shimclient.exit`.
var ErrShimDied = errors.New("the shim died")

// ErrStoreUnreachable marks a shim stream the shim ANSWERED with unavailable,
// at its open or mid-run: its one meaning in the shim's contract is that the shim's own
// read of the store gave up (service/failures.ts storeUnavailable). The shim
// is serving and its link is whole; the outage is the store's, and the shim
// records it once as its own store_unreachable session fault.
var ErrStoreUnreachable = errors.New("the shim answered that the store is unreachable")

// ErrShimUnreachable marks a shim call that never reached a shim: the dial
// of its socket failed (no socket at the path, or nobody listening on it).
// It is told apart from anything a shim answered, which crossed the wire, so
// a caller for whom an unreachable shim means "no session to act on now"
// reads it by type, never by its message (2026-11-21 12:56:28: a lead's
// effort was refused by a dial to a socket its replacement had removed).
// The failure is still returned with the transport error in its chain.
var ErrShimUnreachable = errors.New("the shim could not be reached at its socket")
