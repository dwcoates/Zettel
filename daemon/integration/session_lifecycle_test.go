//go:build integration

package integration

import (
	"testing"
	"time"

	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/harness"

	"connectrpc.com/connect"
)

// startRaw opens the fixture's workspace and starts its session through the
// restart verb (an open starts no shim, owner ruling 2026-10-28), answering
// the restart's own outcome. It does not attach to the fake's control socket,
// for a shim that never opens one.
func (f *fixture) startRaw() (*zettelv1.RestartWorkspaceResponse, error) {
	f.t.Helper()
	opened, err := f.d.Client().OpenWorkspace(f.d.Ctx(), connect.NewRequest(&zettelv1.OpenWorkspaceRequest{Workspace: f.ws}))
	if err != nil || opened.Msg.GetSuccess() == nil {
		f.t.Fatalf("OpenWorkspace = (%v, %v), want a success", opened, err)
	}
	resp, err := f.d.Client().RestartWorkspace(f.d.Ctx(), connect.NewRequest(&zettelv1.RestartWorkspaceRequest{Workspace: f.ws}))
	if err != nil {
		return nil, err
	}
	return resp.Msg, nil
}

// TestCrashBootAdoptsARunningShimWithoutASecondSpawn is a boot after a crash:
// the daemon was SIGKILLed, so it handed nothing over and wrote no intent
// manifest. One workspace's shim survived it, its turn still running, and is
// adopted as it stands; the other's shim died with the daemon, and its
// conversation is brought back unasked. What each workspace is owed is a case
// of its own.
func TestCrashBootAdoptsARunningShimWithoutASecondSpawn(t *testing.T) {
	t.Parallel()
	// Arrange: a workspace mid-turn, and one whose only turn ended.
	survivor := newOpened(t, harness.Opts{DurableState: true})
	dead := drainOpenWorkspace(t, survivor.d)
	survivor.shim.ExpectStartSession()
	dead.shim.ExpectStartSession()
	concludeFirstTurn(t, dead)
	turn := openTurnOn(t, survivor, "k-boot-adopt")
	survivorPID, deadSession := survivor.shim.Info().PID, dead.shim.Info().VendorSessionID
	watchesBefore := survivor.shim.Count(harness.RPCWatchSession)
	if watchesBefore == 0 {
		t.Fatal("the fake reports no WatchSession opens before the crash, want at least one from the first daemon")
	}

	// Act: the daemon and one shim are killed, the other keeps its locks, and
	// a successor boots with the streams a running Emacs and page hold.
	survivor.d.Kill()
	killShim(t, dead, dead.shim)
	d := harness.StartDaemon(t, survivor.d.SuccessorOpts())
	for _, f := range []*fixture{survivor, dead} {
		f.d, f.host, f.web = d, d.WatchHost(f.ws), d.WatchWeb(f.ws)
	}

	t.Run("the surviving shim is adopted, never spawned again", func(t *testing.T) {
		shim := d.ShimAt(d.SocketPath(survivor.ws) + ".ctl")
		if got := shim.Info().PID; got != survivorPID {
			t.Fatalf("the successor talks to pid %d, want the SAME surviving fake pid %d (adoption, no second spawn)", got, survivorPID)
		}
		// The daemon's own record of opening the watch is the synchronization
		// point: the adoption runs at boot, off the rpc path. The fake's
		// recorder is a second observer that nothing orders with it.
		d.AwaitWorkspaceLogOperationCount(survivor.ws.GetDir(), "daemon.sessionwatcher.watch_session", 1)
		shim.AwaitCount(harness.RPCWatchSession, watchesBefore+1)
	})
	t.Run("the adopted turn stays open until its own end", func(t *testing.T) {
		awaitAdoptedTurnKept(t, d, survivor, turn)
		expectNoWorkspaceWarnings(t, survivor)
	})
	// A SESSION THE SUCCESSOR ADOPTED IS ACCOUNTED FOR BY ITS ADOPTION, so the
	// missing manifest is recorded at INFO and opens no bounce_unknown. A
	// session the boot could not adopt keeps its bounce_unknown, which is
	// pinned where it can be staged (internal/rollout
	// TestNoManifestLeavesAnOpenBounceUnknownOnlyForASessionNobodyAdopted).
	t.Run("the missing manifest leaves no session unaccounted for", func(t *testing.T) {
		awaitRunLogWithin(t, d, "the adopted survivor accounted for", func(r harness.LogRecord) bool {
			return r.PID == d.PID() && r.Operation == "daemon.rollout.reconcile" && r.Level == "info" &&
				r.Message == "sessions survived a bounce that wrote no intent manifest; this boot adopted every one, which accounts for it"
		})
		// The reconcile is one synchronous boot step and the record above is
		// its summary, so everything it wrote is on disk by now.
		for _, r := range d.RunLog() {
			if r.Context["kind"] == "bounce_unknown" || r.Message == "a session's bounce disposition needs a human" {
				t.Fatalf("record %+v: an adopted workspace must record no bounce_unknown at all", r)
			}
		}
	})
	t.Run("the dead shim's conversation is brought back, unasked and with no fault left", func(t *testing.T) {
		footer, roster := d.WatchFooter(dead.ws), d.WatchRoster()
		if got := d.ShimAt(d.SocketPath(dead.ws) + ".ctl").ExpectStartSession().GetResume().GetVendorSessionId(); got != deadSession {
			t.Fatalf("the boot's StartSession resumed %q, want the original vendor session %q", got, deadSession)
		}
		d.AwaitWorkspaceLogRecord(dead.ws.GetDir(), "the boot's session up", func(r harness.LogRecord) bool {
			return r.PID == d.PID() && r.Operation == "daemon.workspace.bring_up" && r.Message == "the session is up"
		})
		awaitFooter(t, dead, footer, "the footer idle with no fault", footerSettled)
		awaitRoster(t, d, roster, "the roster row serving", rosterServing(dead))
		expectSessionHealthy(t, d, dead)
	})
}

func TestRestartWorkspaceReapsTheOldShimBeforeResumingOnTheNew(t *testing.T) {
	t.Parallel()
	// Arrange
	f := newCanonicalMain(t)
	// The sweep covers every test; the declared records are evidence of a KillSession the fake shim answers by exiting, the shim death the stand-down drives, the shim link it severs.
	f.d.ExpectWorkspaceRestartWarnings()
	f.shim.ExpectStartSession()
	oldPID := f.shim.Info().PID

	// Act: a restart is immediate, with nothing to wait on.
	resp, err := f.d.Client().RestartWorkspace(f.d.Ctx(), connect.NewRequest(&zettelv1.RestartWorkspaceRequest{Workspace: f.ws}))
	if err != nil || resp.Msg.GetSuccess() == nil {
		t.Fatalf("RestartWorkspace = (%v, %v), want a success", resp, err)
	}

	// Assert: the resume reaches the NEW shim.
	resume := f.d.ShimAt(prelaunchControlSocket(f.d, f.ws, 1)).ExpectStartSession()
	if resume.GetResume() == nil {
		t.Fatalf("StartSession on the prelaunched shim = %v, want a resume source", resume)
	}

	// Assert: by the time that resume arrived, the old process was ALREADY
	// gone. internal/rollout/relaunch.go's standDown passes the reap gate
	// (<-exited) before Install and Resume are ever called, so this is a
	// near-instant confirmation of an already-settled fact, not a wait.
	harness.AwaitProcessExit(t, shortTimeout(t, f.d.Ctx(), 200*time.Millisecond), oldPID)
}
