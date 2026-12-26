//go:build integration

package integration

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	workspacev1 "zettel/proto/workspace/v1"

	"zettel/daemon/integration/grantedclock"
	"zettel/daemon/integration/harness"
)

// prelaunchControlSocket names the control socket a relaunch's Nth prelaunch
// binds, matching internal/workspace/fleet_rollout.go's freshSocketPath
// naming (the base per-workspace socket, ".sock" trimmed, ".n<gen>.sock"
// appended) plus the ".ctl" control suffix every fake shim serves. gen is 1
// for a workspace's first bounce, 2 for its second, and so on.
func prelaunchControlSocket(d *harness.Daemon, ws *workspacev1.WorkspaceRef, gen int) string {
	base := strings.TrimSuffix(d.SocketPath(ws), ".sock")
	return base + ".n" + strconv.Itoa(gen) + ".sock.ctl"
}

// expectRPCCount asserts a shim's total receipt count for rpc is want once
// the daemon is idle: every call the daemon was going to make of the shim as a
// consequence of what the test did has been answered (Daemon.AwaitIdle), so
// the count can no longer move on its account. Unlike expectNoRPC, it can
// observe that a successor did not add a second stream to one the incumbent
// already opened.
func expectRPCCount(t *testing.T, s *harness.ShimControl, rpc string, want int) {
	t.Helper()
	expectRPCCountAfter(t, s.Daemon().AwaitIdle, s, rpc, want)
}

// expectRPCCountAfter is expectRPCCount once BARRIER answers: the barrier of
// whichever daemon serves the shim now, which after a handover is the
// successor, not the daemon that spawned it.
func expectRPCCountAfter(t *testing.T, barrier func() map[string]uint64, s *harness.ShimControl, rpc string, want int) {
	t.Helper()
	barrier()
	if got := s.Count(rpc); got != want {
		t.Fatalf("%s count = %d, want %d once the daemon is idle", rpc, got, want)
	}
}

// shortTimeout bounds a structural "is it already true" probe to a small
// window, so a violated invariant fails fast rather than after the whole
// test's deadline.
func shortTimeout(t *testing.T, parent context.Context, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := grantedclock.WithBound(parent, d)
	t.Cleanup(cancel)
	return ctx
}

// requireNoStrays fails, naming WHY, when any live process still names D's
// state directory. ONE READ, NEVER A POLL: every caller asserts after
// something that already awaited each process's exit event (ReapStrays, the
// daemon's own stand-down), and the listing skips a process that has
// exited, so anything it names is a leak rather than a slow reap.
func requireNoStrays(t *testing.T, d *harness.Daemon, why string) {
	t.Helper()
	if left := d.StrayPIDs(); len(left) > 0 {
		t.Fatalf("%d process(es) still name the state directory: %v; %s", len(left), left, why)
	}
}
