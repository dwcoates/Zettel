//go:build integration

package integration

import (
	"testing"
	"time"
	"zettel/protohelpers/rosterwalk"

	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	shimv1 "zettel/proto/shim/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/harness"

	"connectrpc.com/connect"
)

// A BACKLOGGED WORKSPACE'S CACHE IS KEPT UNTIL IT LAPSES (owner request,
// 2026-10-13; docs/protobuf-design/backlogged-cache-lapse.md): hiding holds the
// shim's keep-alives, the held shim projects its lapse, the backlogged row counts
// down to it, and the session is stood down when it comes.

// backlogRow finds a workspace's row in the backlog.
func backlogRow(roster *frontendv1.RosterPush, id string) *frontendv1.RosterRow {
	for _, r := range rosterwalk.BacklogRows(roster.GetWorkspaces()) {
		if r.GetWorkspace().GetWorkspace().GetId() == id {
			return r
		}
	}
	return nil
}

// cacheLapse is the projection a shim states.
func cacheLapse(at time.Time, gatedTokens uint64) *conversationv1.SessionUpdate {
	lapse := &conversationv1.SessionCacheLapse{LapsesAtMs: at.UnixMilli()}
	if gatedTokens > 0 {
		lapse.AfterLapse = &conversationv1.SessionCacheLapse_Gated{Gated: &conversationv1.SessionCacheLapseGated{ContextTokens: gatedTokens}}
	} else {
		lapse.AfterLapse = &conversationv1.SessionCacheLapse_Ungated{Ungated: &conversationv1.SessionCacheLapseUngated{}}
	}
	return &conversationv1.SessionUpdate{Update: &conversationv1.SessionUpdate_CacheLapse{CacheLapse: lapse}}
}

// backloggedAndHeld opens a workspace and hides it. The daemon drives every
// keep-alive (2026-10-26), so a backlogged workspace is simply sent none: there is
// no cadence to wait on, and the hide is recorded before its call answers.
func backloggedAndHeld(t *testing.T) *fixture {
	t.Helper()
	f := newInGroup(t, groupBackloggedKeepalives)
	f.d.AwaitShimLoggedRequest(f.ws.GetDir(), harness.RPCStartSession, &shimv1.StartSessionRequest{})
	hide(t, f.d, f.ws)
	return f
}

// standDownWarnings are the records a stand-down's KillSession leaves, which
// the fake shim answers by exiting (as the idle sweep's own tests declare).
var standDownWarnings = []string{
	"daemon.shimclient.redial", "daemon.sessionwatcher.reopen", "daemon.health.open_fault", "daemon.sessionwatcher.link_fault",
	"daemon.sessionwatcher.watch_agent", "daemon.sessionwatcher.watch_session",
	"daemon.shimclient.exit", "daemon.shimclient.kill_session", "daemon.workspace.bring_up",
}

// hide moves a workspace into the backlog.
func hide(t *testing.T, d *harness.Daemon, ws *workspacev1.WorkspaceRef) {
	t.Helper()
	if _, err := d.Client().SetWorkspaceBacklogged(d.Ctx(), connect.NewRequest(&zettelv1.SetWorkspaceBackloggedRequest{
		Workspace: ws, Visibility: &zettelv1.SetWorkspaceBackloggedRequest_Hide{Hide: &zettelv1.SetWorkspaceBackloggedHide{}},
	})); err != nil {
		t.Fatalf("SetWorkspaceBacklogged(hide) = error %v", err)
	}
}

func TestABackloggedWorkspaceIsStoodDownAndStruckThroughWhenItsGatedCacheLapses(t *testing.T) {
	t.Parallel()
	// Arrange
	f := backloggedAndHeld(t)
	f.d.ExpectWarnings(standDownWarnings...)
	f.remoteControlOff()
	roster := f.d.WatchRoster()

	// Act: the projection names a lapse already come.
	f.d.OpenedShim(f.ws).PushSessionUpdate(cacheLapse(time.Now().Add(-time.Minute), 120_000))

	// Assert: the idle sweep's stand-down, graceful, and the row struck through.
	f.d.AwaitShimLoggedRequest(f.ws.GetDir(), harness.RPCHibernate, &shimv1.HibernateRequest{})
	killed := &shimv1.KillSessionRequest{}
	f.d.AwaitShimLoggedRequest(f.ws.GetDir(), harness.RPCKillSession, killed)
	if killed.GetForce() {
		t.Fatal("the lapsed workspace's KillSession was forced, want a graceful stand-down")
	}
	awaitRoster(t, f.d, roster, "the backlogged row struck through at its cold gate", func(r *frontendv1.RosterPush) bool {
		return backlogRow(r, f.ws.GetId()).GetColdGate() != nil
	})
}

// A CLOSED WORKSPACE GETS ONE LAST KEEP-ALIVE ROUND, THEN THE COLD GATE (owner
// request, 2026-10-17): closing leaves the session up, the daemon sends the
// one beat still owed, and the session is stood down when the lapse the shim
// projects comes, so reopening it meets the cold gate.
