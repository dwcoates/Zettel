package sessionwatcher

import (
	"context"

	"zettel/daemon/internal/shimapi"
	conversationv1 "zettel/proto/conversation/v1"
	shimv1 "zettel/proto/shim/v1"
)

// This file is what the package calls of the other components, each as an interface
// of the methods it calls and no others. cmd/zettel hands it the real ones
// (daemon/AGENTS.md, "The daemon's components and their boundaries").

// Client is one shim connection as a watcher follows it.
type Client interface {
	// WatchSession opens the session frame stream. Its first diagnostics push
	// is the readiness signal, healthy or not. The FRAME is handed on whole:
	// a frame is either a SessionUpdate or the landing-7 re-announcement of
	// the session's own SessionStarted, and the consumer tells them apart.
	WatchSession(ctx context.Context) (Stream[*shimv1.WatchSessionResponse], error)
	// WatchAgent opens one agent's frame stream, opening with a catch-up page.
	WatchAgent(ctx context.Context, req *shimv1.WatchAgentRequest) (Stream[*shimv1.WatchAgentResponse], error)
	// WatchBash opens one detached shell's stream.
	WatchBash(ctx context.Context, work *conversationv1.DetachedWorkId) (Stream[*conversationv1.AgentBash], error)
	// Reaped answers the decoded exit WITHOUT consuming Exited, whose channel
	// carries exactly one value and is therefore owned by a single waiter. A
	// second party that needs the exit code as EVIDENCE — the watcher raising
	// the session's shim_died fault — reads it here instead of racing that
	// waiter for the value.
	Reaped() (shimapi.ExitInfo, bool)
	// Died answers whether the shim has died or is dying, with its exit
	// when the reap is in and an inferred exit naming its pid when the
	// process is exiting but not yet reaped. It reads the process's own
	// state and never waits: the kernel marks a process exiting before it
	// closes its sockets, so a break caused by the death always reads it.
	// It is how a consumer attributes a break to the death that caused it --
	// at INFO, since daemon.shimclient.exit records the death -- rather than
	// recording a second fault. False is a shim not dying: the break stays
	// the consumer's to report.
	Died() (shimapi.ExitInfo, bool)
	// StandingDown answers whether a KillSession or a DetachSession has been
	// asked of this shim.
	//
	// IT IS THE ONE PLACE THE DAEMON'S OWN TEARDOWN IS RECORDED, and every
	// route to ending a session -- `Fleet.KillSession`, the verbs' kill and
	// nuke, the rollout's stand-down, the drain's sweep -- reaches the shim
	// through the connection's `KillSession`, which latches it before the verb goes. A
	// consumer that reads it therefore cannot be bypassed by a caller that
	// forgot to announce the teardown out of band; a caller that forgot is
	// exactly how a deliberate stand-down came to be recorded as a transport
	// fault.
	//
	// The latch is one-way once ordered: a shim that ended its session is
	// never asked to un-end it, and a revival is a new process with a new
	// client. A KillSession or DetachSession the shim REFUSED leaves the latch as it was.
	StandingDown() bool
	// StandDownOrdered answers whether the stand-down is settled, not merely
	// asked: StandingDown without a KillSession still awaiting its answer. A
	// consumer that must not lose work to a refused stand-down (a watch's
	// open) reads it.
	StandDownOrdered() bool
	// Connectivity yields every link state change: dialing, connected,
	// redialing, dead. Redial is forever while the process lives.
	Connectivity() <-chan shimapi.LinkState
	// Connections counts the links established so far. It is advanced BEFORE
	// the LinkConnected that announces each one is published, so a consumer
	// that recorded the count when it opened its streams can tell, at the
	// moment those streams break, whether the link has already come back
	// since -- which a LinkConnected it consumed earlier cannot tell it.
	Connections() uint64
	// PID is the supervised process's pid.
	PID() int
}

// Stream is one server stream of a shim (shimclient.Stream, an alias of the
// same two methods, which is how a connection's streams are this package's
// too). Recv returns io.EOF only on a producer-side end, and this package
// decides whether that is a transport failure, because only it knows whether
// the stream should still be open.
type Stream[T any] = interface {
	// Recv blocks for the next frame.
	Recv() (T, error)
	// Close ends the stream from this side.
	Close()
}
