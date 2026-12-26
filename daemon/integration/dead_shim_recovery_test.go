//go:build integration

package integration

import (
	"syscall"
	"testing"

	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/harness"

	"connectrpc.com/connect"
)

// dead_shim_recovery_test.go: a shim that dies ON ITS OWN, outside any
// stand-down, is brought back without the user doing anything, by the
// departure's own revival, on the same vendor session, with no fault left on
// the footer. The boot's bring-up of one that died with its daemon is
// TestCrashBootAdoptsARunningShimWithoutASecondSpawn's.

// deadShimRecords are the WARN-or-worse records a shim's own death writes on
// the way to its recovery, and they are REQUIRED (RequireWarnings), so the
// list cannot outlive the records. ONE DEATH IS ONE ERROR: the exit is decoded
// and recorded (exit), and the session's health opens its fault (open_fault).
// Everything else the death takes down -- the liveness stream and its redial,
// the standing watches, the link fault, a call in flight -- attributes to it at
// INFO (2026-10-06).
var deadShimRecords = []string{"daemon.shimclient.exit", "daemon.health.open_fault"}

// killShim SIGKILLs a fake shim outside every daemon verb and waits for the
// kernel to confirm it is gone.
func killShim(t *testing.T, f *fixture, shim *harness.ShimControl) {
	t.Helper()
	pid := shim.Info().PID
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill the fake shim %d: %v", pid, err)
	}
	f.d.AwaitProcessExit(pid)
}

// concludeFirstTurn runs one turn to its end, so the session has a
// conversation to resume.
func concludeFirstTurn(t *testing.T, f *fixture) {
	t.Helper()
	f.submit("do the thing", "k-dead-shim-first", conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT)
	f.shim.ExpectStartTurn()
	f.d.AwaitWorkspaceLogOperationCount(f.ws.GetDir(), harness.OpTurnOpened, 1)
	f.shim.PushAgentFrame(mainAgent, successFrame(mainAgent, nil))
	// THE DURABLE CLOSE, not the routing: the session watcher's `turn_ended`
	// is written before the prompt queue stamps the row, and a SIGKILL landing
	// between the two left the turn open for the next boot to close as an
	// orphan at WARN (`closed the in-flight turns of a workspace with no
	// session`).
	f.d.AwaitWorkspaceLogRecord(f.ws.GetDir(), "the first turn's durable close", func(r harness.LogRecord) bool {
		return r.Operation == harness.OpTurnEnded && r.Message == harness.TurnCloseStamped
	})
}

// footerSettled is a strip that is serving and idle, its cell drawing the one
// source an idle workspace draws: no cause of the death stands on it.
func footerSettled(v *frontendv1.FooterView) bool {
	idle := v.GetStrip().GetStatus().GetIdle()
	return idle != nil && idle.GetActivity().GetUsage() != nil
}

// footerDisconnected is a strip drawing a lost link.
func footerDisconnected(v *frontendv1.FooterView) bool {
	return v.GetStrip().GetStatus().GetZettelFault() != nil
}

// rosterLost is the workspace's roster row in a link-loss arm.
func rosterLost(f *fixture) func(*frontendv1.RosterPush) bool {
	return func(r *frontendv1.RosterPush) bool {
		row := rosterRow(r, f.ws.GetId())
		return row != nil && (row.GetDead() != nil || row.GetSevered() != nil)
	}
}

// rosterServing is the workspace's roster row out of every link-loss arm.
func rosterServing(f *fixture) func(*frontendv1.RosterPush) bool {
	return func(r *frontendv1.RosterPush) bool {
		row := rosterRow(r, f.ws.GetId())
		return row != nil && row.GetDead() == nil && row.GetSevered() == nil && row.GetInit() == nil
	}
}

// expectSessionHealthy asserts SessionHealth answers healthy: every link
// fault the death opened was closed by the healthy attach that followed it.
func expectSessionHealthy(t *testing.T, d *harness.Daemon, f *fixture) {
	t.Helper()
	resp, err := d.Client().SessionHealth(d.Ctx(), connect.NewRequest(&zettelv1.SessionHealthRequest{Workspace: f.ws}))
	if err != nil {
		t.Fatalf("SessionHealth = error %v, want a success", err)
	}
	if resp.Msg.GetSuccess().GetHealthy() == nil {
		t.Fatalf("SessionHealth after the recovery = %v, want healthy", resp.Msg)
	}
}

func TestAShimThatDiesOnItsOwnIsBroughtBackUnasked(t *testing.T) {
	t.Parallel()
	// Arrange: a session with one finished turn.
	f := newCanonical(t)
	f.d.RequireWarnings(deadShimRecords...)
	start := f.shim.ExpectStartSession()
	concludeFirstTurn(t, f)
	vendor := f.shim.Info().VendorSessionID
	footer := f.d.WatchFooter(f.ws)
	roster := f.d.WatchRoster()

	// Act: the shim dies on its own, and nobody does anything.
	killShim(t, f, f.shim)

	// Assert: a new shim resumes the same conversation, unasked.
	revived := f.d.ShimAt(f.d.SocketPath(f.ws) + ".ctl")
	// THE REVIVAL IS TAKEN ON THE DEATH ITSELF, not on a later prompt or a
	// periodic pass: the record is the decision, written as the departure is
	// handled. A wall-clock bound from the kill to the settled footer stood in
	// for this and failed whenever the host was saturated.
	f.d.AwaitWorkspaceLogRecord(f.ws.GetDir(), "the revival taken on the death", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.promptqueue.revive" && r.Message == "the shim died on its own; its session is brought back now"
	})
	resume := revived.ExpectStartSession()
	if got := resume.GetResume().GetVendorSessionId(); got != vendor || start.GetFresh() == nil {
		t.Fatalf("the revival's StartSession = %v, want a resume of the original vendor session %q", resume, vendor)
	}
	// Assert: the revived watcher RESUMES the feed it had, never replays it.
	f.d.AwaitWorkspaceLogRecord(f.ws.GetDir(), "the revival's resumed opening", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.workspace.bring_up" && r.Context["opening"] == "resumed" && r.Context["replays_history"] == false
	})
	// Assert: every surface settles with nothing standing on it, once the
	// death itself has been drawn.
	awaitFooter(t, f, footer, "the footer drawing the death", footerDisconnected)
	awaitRoster(t, f.d, roster, "the roster row drawing the death", rosterLost(f))
	awaitFooter(t, f, footer, "the footer idle with no fault", footerSettled)
	awaitRoster(t, f.d, roster, "the roster row serving again", rosterServing(f))
	expectSessionHealthy(t, f.d, f)
}
