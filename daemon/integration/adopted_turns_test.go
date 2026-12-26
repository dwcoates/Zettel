//go:build integration

package integration

import (
	"testing"

	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/integration/harness"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/rollout"
)

// adopted_turns_test.go: at EVERY adoption the daemon compares the
// workspace's open turn rows with the adopted shim's own turn_in_flight. A row
// the shim no longer runs ended while no daemon was watching and is closed at
// INFO; the row the shim still runs stays open until its own terminal.
//
// Whichever route adopts the survivor, its open turn is reconciled by one
// shared path (sessionwatcher's reconcileOpenAtAttachLocked, then the prompt
// queue's lifecycle), unit-pinned for both outcomes in
// sessionwatcher/watcher_test.go and promptqueue/lifecycle_test.go. What stays
// here is a running turn carried across real processes.

// openTurnOn submits one prompt and waits for the daemon to open its turn,
// answering the turn's id.
func openTurnOn(t *testing.T, f *fixture, key string) ids.TurnID {
	t.Helper()
	resp := f.submit("work across the adoption", key, conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT)
	turn := resp.GetSuccess().GetTurn().GetTurn().GetValue()
	if turn == "" {
		t.Fatalf("SubmitPrompt = %v, want a minted TurnId", resp)
	}
	f.shim.ExpectStartTurn()
	f.d.AwaitWorkspaceLogOperationCount(f.ws.GetDir(), harness.OpTurnOpened, 1)
	return ids.TurnID(turn)
}

// awaitAdoptedTurnKept asserts from the workspace sink, which spans every
// daemon that served the workspace, that the adoption kept the running turn
// open; then it ends the turn on the shim and asserts its ordinary close.
func awaitAdoptedTurnKept(t *testing.T, d *harness.Daemon, f *fixture, turn ids.TurnID) {
	t.Helper()
	kept := d.AwaitWorkspaceLogRecord(f.ws.GetDir(), "the INFO record keeping the running turn open", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.sessionwatcher.turn_open_at_attach" && r.Level == "info" && r.Context["turn_id"] == string(turn)
	})
	// THE ADOPTER'S MAIN WATCH MUST BE SUBSCRIBED BEFORE THE TURN ENDS. The
	// keep record is written as the adopter takes the session facts, and the
	// main agent watch is dialed only after it; the fake shim delivers a
	// pushed frame to the streams subscribed at that moment and replays
	// nothing. It subscribes before it sends a stream's opening page, so the
	// page's record from the same daemon proves the end will be delivered.
	d.AwaitWorkspaceLogRecord(f.ws.GetDir(), "the adopter's main watch opening page", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.sessionwatcher.history_page" && r.PID == kept.PID
	})
	f.shim.PushAgentFrame(mainAgent, successFrame(mainAgent, nil))
	d.AwaitWorkspaceLogRecord(f.ws.GetDir(), "the kept turn's own completed close", func(r harness.LogRecord) bool {
		return r.Operation == harness.OpTurnEnded && r.Context["turn"] == string(turn) && r.Context["close"] == "completed"
	})
	for _, r := range harness.ReadCumulativeWorkspaceLog(t, f.ws.GetDir(), "daemon") {
		if r.Operation == "daemon.sessionwatcher.turn_ended_unobserved" && r.Context["turn_id"] == string(turn) {
			t.Fatalf("the running turn %s was closed as unobserved: %v", turn, r)
		}
	}
}

// expectNoWorkspaceWarnings fails on any WARN or ERROR any daemon wrote to
// the workspace's own sink. It covers a successor the harness did not start,
// whose run log no sweep reads.
func expectNoWorkspaceWarnings(t *testing.T, f *fixture) {
	t.Helper()
	for _, r := range harness.ReadCumulativeWorkspaceLog(t, f.ws.GetDir(), "daemon") {
		if r.Level == "warn" || r.Level == "error" {
			t.Fatalf("the workspace sink carries %s %s: %s %v", r.Level, r.Operation, r.Message, r.Context)
		}
	}
}

func TestTheBootAdoptionOfASurvivorReconcilesItsOpenTurn(t *testing.T) {
	t.Parallel()
	// Arrange: a turn in flight, then the daemon dies and the shim
	// survives it, as a crash leaves them.
	f := newOpened(t, harness.Opts{DurableState: true})
	f.shim.ExpectStartSession()
	turn := openTurnOn(t, f, "k-boot-adopt")
	info := f.shim.Info()
	f.d.Kill()
	// The outgoing daemon meant to preserve the session, so the
	// reconciliation records it PRESERVED rather than unaccounted for.
	writeIntentManifest(t, f.d, rollout.ManifestSession{
		Workspace: ids.WorkspaceID(f.ws.GetId()), Dir: f.ws.GetDir(), ShimPID: info.PID,
		VendorSessionID: info.VendorSessionID, Intent: rollout.IntentPreserve,
	})

	// Act: the successor boots and adopts the survivor.
	successor := harness.StartDaemon(t, f.d.SuccessorOpts())

	// Assert
	awaitAdoptedTurnKept(t, successor, f, turn)
	expectNoWorkspaceWarnings(t, f)
}

// TestTheTakeoversOrphanRecoveryReconcilesItsOpenTurn is the live deploy of
// 2026-09-24 15:07, end to end against real daemon processes, with a turn
// running.
//
// A joining successor boots on a READ-ONLY state handle and used to promote it
// only inside a per-workspace adoption. Handed nothing, it took over still
// unable to write: its orphan recovery adopted the running shims and then
// every serving claim was refused, `wsm: handle is read-only`.
//
// The arrangement: a session runs a turn on an incumbent; a successor joins it;
// the incumbent dies without writing a manifest (SIGKILL: the shim, in its own
// process group, survives holding its lock). The successor's takeover must
// recover that shim, watch its session, write its claim and carry its turn to
// the end.
func TestTheTakeoversOrphanRecoveryReconcilesItsOpenTurn(t *testing.T) {
	t.Parallel()
	// Arrange: a turn in flight on an incumbent a successor joined.
	f := newOpened(t, harness.Opts{DurableState: true})
	f.shim.ExpectStartSession()
	f.shim.ExpectWatchSession()
	turn := openTurnOn(t, f, "k-takeover")
	watchesBefore := f.shim.Count(harness.RPCWatchSession)
	successor := harness.StartDaemon(t, harness.Opts{
		StateDir: f.d.StateDir, Joining: f.d.Addr,
		ExtraEnv: []string{"ZETTEL_LOCK_DIR=" + f.d.LockDir},
	})

	// Act: the incumbent dies having handed nothing over.
	f.d.Kill()

	// Assert: the successor adopts the shim at its takeover and its claim is
	// written. The recovery's INFO follows the claim; a refused claim is an
	// ERROR the warning sweep reports.
	successor.AwaitLogRecord(successor.RunLogPath(), "the takeover's recovery of the unserved shim", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.rollout.orphans" && r.Message == "adopted a shim a gone daemon left running"
	})
	f.shim.AwaitCount(harness.RPCWatchSession, watchesBefore+1)
	awaitAdoptedTurnKept(t, successor, f, turn)
	expectNoWorkspaceWarnings(t, f)
}
