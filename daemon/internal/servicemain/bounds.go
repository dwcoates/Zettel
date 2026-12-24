package servicemain

import "time"

// THE BOUNDS BELOW BOUND THE SAME STEPS IN EVERY SERVICE, measured first in the
// persistent-wifi service. They were sized first at five times an idle-host
// measurement, and that was too tight under the gate's load: a stop of the
// controller's loops ran past 2ms in a merge gate at 90% host load
// (2026-11-26), where the same stop took at worst 0.19ms over 12 services
// under the test runner's CPU governor. Until the loaded stops are measured
// they are 100ms: 5x of a 20ms stop, a stall the gate's load makes plausible
// and a stuck loop does not. Every service's stop records its own times
// (`drain_us`, `loops_us` on its "stop steps ended" record), so the bounds are
// re-sized from real stops under load.

// ShutdownGrace bounds the orderly drain of in-flight requests: a standing
// watch is one and ends with the drain, and the daemon opens it again; a sweep
// in flight is cut by its context. Idle worst 0.33ms over 50 drains on
// 2026-11-26 (see above for the loaded bound).
const ShutdownGrace = 100 * time.Millisecond

// ProbeTimeout bounds the dial that decides whether an existing socket has a
// live service behind it, when the service binds its own socket. Idle worst
// 24us over 300 dials on 2026-11-26 (see above for the loaded bound).
const ProbeTimeout = 100 * time.Millisecond

// StopGrace bounds a service's loops ending once it is told to stop, for loops
// that run no child process, in the service's own running time (WaitFor). Idle
// worst 0.25ms over 200 stops over the persistent-wifi loop's fakes and 0.19ms
// over 12 real services on 2026-11-26 (see above for the loaded bound).
const StopGrace = 100 * time.Millisecond

// ChildWorst is the longest one child process of a service's loop took under a
// merge gate's load: 119ms over 29 git calls (median 9ms, p90 36ms) in an
// integration run of TestTheReaperRemovesALandedIdleWorktreeAndKeepsTheRest on
// 2026-11-30, the run where StopGrace fired for the resources service.
const ChildWorst = 119 * time.Millisecond

// ChildStopGrace bounds the stop of loops that run child processes, in the
// service's own running time (WaitFor). Such a loop ends at its next step once
// its context is cancelled, but a child in flight ends only once it is killed
// and reaped, which under load takes as long as the child does: so the bound
// is about 2.5 times ChildWorst. The resources service's reaper runs git, and
// the persistent-wifi service reads the network with the host's own tools.
const ChildStopGrace = 300 * time.Millisecond

// ReadHeaderTimeout bounds a client's request headers on a service's unix
// socket. The headers arrive inside a fresh connection's first exchange (worst
// 1.31ms over 300 fresh connections to the persistent-wifi service on
// 2026-11-26, under the test runner's CPU governor), and under a gate's load a
// stall of tens of milliseconds is plausible, so 100ms is five times a 20ms
// stall. The only caller is the local daemon, so this bound only ever ends a
// connection that is stuck.
const ReadHeaderTimeout = 100 * time.Millisecond
