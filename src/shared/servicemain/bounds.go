package servicemain

import "time"

// THE BOUNDS BELOW BOUND THE SAME STEPS IN EVERY SERVICE. A stop's bounds are
// counted in the STEPS of the stop, each at the worst one step took on a
// loaded host (StepWorst): every step ends on its own event, so a healthy stop
// waits for none of them, and only a stop that is stuck reaches its bound.
//
// A BOUND ON A WHOLE STOP THAT IS SMALLER THAN ONE OF ITS STEPS JUDGES THE
// HOST. The loops were bounded at 100ms and then at 300ms, sized from an idle
// host and then from one child's worst time, and both fired in merge gates on
// services that were ending: 18 times on 2026-12-23 and 2026-12-24, for loops
// that run a child and for loops that run none.
//
// Every service's stop records its own times (`drain_us`, `loops_us` on its
// "stop steps ended" record), so the bounds are re-sized from real stops.

// StepWorst is the longest one step of a service's stop took under a merge
// gate's load: 351ms between two records the persistent-wifi service wrote
// one after the other as it stopped (2026-12-23 20:44:24; 288ms, 193ms and
// 180ms in three more of the 18 stops above). It is the host that holds the
// step, in a write or before a CPU, and no step of a stop is spared it.
const StepWorst = 351 * time.Millisecond

// drainSteps are the steps of a drain, one after the other: the handler in
// flight ends with its request's context, and writes its record.
const drainSteps = 2

// loopSteps are the steps of the longest loop's end, one after the other: its
// child in flight is killed, the child is reaped, what the child wrote is
// read back, the call's record is written, the loop's own record is written,
// and the loop's end is recorded (Serve).
const loopSteps = 6

// ShutdownGrace bounds the orderly drain of in-flight requests, in the
// service's own running time (WaitFor): a standing watch is one and ends with
// the drain, and the daemon opens it again; a sweep in flight is cut by its
// context. h2cserver.Server.Shutdown waits for every handler in flight within
// it and answers the context's error when one outlasts it, which the service
// logs as an error. It is about twice drainSteps steps at StepWorst. Idle worst
// 0.33ms over 50 drains on 2026-11-26. A request that runs long
// (persistent-wifi's UpdateMode joins a hotspot, healthy worst 14s plus 2.3s
// for the address) is cut by this bound.
const ShutdownGrace = 1500 * time.Millisecond

// ProbeTimeout bounds the dial that decides whether an existing socket has a
// live service behind it, when the service binds its own socket. The dial is
// one step, answered by the kernel, so it is about three times StepWorst. One
// that runs out refuses the bind (singletonsocket.ErrProbeUnanswered). Idle worst 24us over 300 dials on 2026-11-26.
const ProbeTimeout = time.Second

// LoopsGrace bounds a service's loops ending once it is told to stop, in the
// service's own running time (WaitFor), whether they run child processes or
// not. It is about 2.5 times loopSteps steps at StepWorst. With ShutdownGrace
// it stays well inside the 20s after which the service manager kills a service
// that has not stopped (SERVICE_STOP_SECONDS, tools/install/requirements.sh), so a loop
// that is stuck is named in the service's own record first. Idle worst 0.25ms
// over 200 stops on 2026-11-26.
const LoopsGrace = 5 * time.Second

// headerSteps are the steps of a request's headers arriving: the client writes
// them, and the service reads them.
const headerSteps = 2

// ReadHeaderTimeout bounds a client's request headers on a service's unix
// socket, at about 2.5 times headerSteps steps at StepWorst. The only caller is
// the local daemon, so this bound only ever ends a connection that is stuck.
// Worst 1.31ms over 300 fresh connections to the persistent-wifi service on
// 2026-11-26, under the test runner's CPU governor.
const ReadHeaderTimeout = 1750 * time.Millisecond
