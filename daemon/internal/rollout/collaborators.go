package rollout

import (
	"context"

	"zettel/daemon/internal/shimapi"
	shimv1 "zettel/proto/shim/v1"
)

// This file is what the package calls of the other components, each as an interface
// of the methods it calls and no others. cmd/zettel hands it the real ones
// (daemon/AGENTS.md, "The daemon's components and their boundaries").

// ShimClient is one shim connection as the controller asks it. Every verb of it
// is guarded against a second caller by the connection itself; which verb may
// run when is the lease, which is the caller's.
type ShimClient interface {
	// KillSession ends the session, gracefully unless forced.
	KillSession(ctx context.Context, req *shimv1.KillSessionRequest) (*shimv1.KillSessionResponse, error)
	// DescribeCarry asks which shape of session state this shim's build reads,
	// which a DetachSession of the shim it replaces is handed.
	DescribeCarry(ctx context.Context, req *shimv1.DescribeCarryRequest) (*shimv1.DescribeCarryResponse, error)
	// DetachSession asks the shim to let go of its session with everything
	// still running, for the next shim to attach to. A success leaves the shim
	// waiting to be hung up on: tell the session's watcher, then call HangUp.
	DetachSession(ctx context.Context, req *shimv1.DetachSessionRequest) (*shimv1.DetachSessionResponse, error)
	// HangUp arms the stand-down latch and closes every connection to the
	// shim. A shim that let its session go, or whose attach failed, exits on
	// it. A detached client does nothing: that process is a successor's.
	HangUp()
	// Exited yields exactly one ExitInfo when the process is gone, then
	// closes. It carries the exit decoding and the stderr ring as evidence.
	Exited() <-chan shimapi.ExitInfo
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
	// Kill stops the process, recording who asked and why. ctx bounds the
	// call's WAITS -- the SIGTERM grace and the wait for the exit decode --
	// and never the reap itself, which runs on the client's own goroutine. A
	// ctx that ends inside the grace ESCALATES to the SIGKILL rather than
	// leaving a signalled process standing, and says so in its error.
	Kill(ctx context.Context, attr shimapi.KillAttribution) error
	// PID is the supervised process's pid.
	PID() int
}
