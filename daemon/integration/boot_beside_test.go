//go:build integration

package integration

import (
	"context"
	"database/sql"
	"syscall"
	"testing"
	"time"

	"connectrpc.com/connect"

	"zettel/daemon/internal/state/sessionstate"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/harness"
	"zettel/daemon/internal/daemonaddr"
	"zettel/daemon/internal/wsm"
)

// elderState is what an older daemon has in the state database that a daemon
// booting beside it must leave alone.
type elderState struct {
	// serving is the instance the workspace's serving row names.
	serving string
	// lease is the workspace's lease, empty for none.
	lease string
	// aloneThrough is the layout the file says a daemon was alone at: the
	// statement that lets stored rows take forms an older build cannot read.
	aloneThrough sql.NullInt64
	// owed is whether the file still lacks the constraint step's refusals,
	// which the older build may never meet.
	owed bool
	// layout is the layout through which every step has run.
	layout int
}

// owedConstraint is the layout whose step, a constraint, the test puts back as
// owed. A CONSTRAINT IS THE STEP TO REWIND, because it alone promises to run
// twice as it runs once (wsm's TestAConstraintStepRunsTwiceAsItRunsOnce): what it
// refuses is taken out of the file and the step puts it back.
const owedConstraint = 251

// owedTriggers are the refusals that step makes.
var owedTriggers = []string{"workspaces_repository_lead_stays_open_on_insert", "workspaces_repository_lead_stays_open_on_update"}

func readElderState(t *testing.T, db *sql.DB, ws string) elderState {
	t.Helper()
	var got elderState
	if err := db.QueryRowContext(context.Background(), `
SELECT COALESCE((SELECT serving_instance FROM workspaces WHERE id = ?1), ''),
       COALESCE((SELECT id FROM leases WHERE workspace_id = ?1), ''),
       (SELECT alone_through FROM layout WHERE id = 1),
       (SELECT version FROM layout WHERE id = 1),
       NOT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'trigger' AND name IN (?2, ?3))`,
		ws, owedTriggers[0], owedTriggers[1]).Scan(&got.serving, &got.lease, &got.aloneThrough, &got.layout, &got.owed); err != nil {
		t.Fatalf("read the state database: %v", err)
	}
	return got
}

// TestABootBesideALivingDaemonLeavesWhatItHoldsUntilItEnds is the defect of
// 2026-12-23 with real daemons: a daemon hands over and goes on serving a
// workspace busy on it, its successor dies alone, and the next daemon to start
// joins nothing and takes the free boot claim. It must not take itself for the
// last one: the older daemon's serving row, its lease, its running shim and
// the shapes its build expects stay as they are until it ends, and are dealt
// with then.
func TestABootBesideALivingDaemonLeavesWhatItHoldsUntilItEnds(t *testing.T) {
	t.Parallel()
	// Arrange: a workspace whose shim has not answered the delivery of a
	// prompt, so its transfer waits and the outgoing daemon keeps serving it.
	elder := harness.StartDaemon(t, harness.Opts{DurableState: true, Timeout: harness.HandoverChainTimeout})
	f := drainOpenWorkspace(t, elder)
	f.shim.ExpectStartSession()
	f.shim.ExpectWatchSession()
	host := elder.WatchHost(f.ws)
	harness.AwaitHostView(t, elder.Ctx(), host, "the fresh host push")
	// IT HAS RUN A TURN, which holds its idle session up (sessionstate.ShimIdleHold). One
	// that ran none is parked by the daemon that adopts it the moment it is taken,
	// under a lease of that daemon's own, before the test can read what is left.
	roster := elder.WatchRoster()
	if ran := f.submit("the turn before", "k-before", conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT); ran.GetSuccess() == nil {
		t.Fatalf("SubmitPrompt = %v, want the turn accepted", ran)
	}
	f.shim.ExpectStartTurn()
	f.shim.PushAgentFrame(mainAgent, successFrame(mainAgent, nil))
	awaitRoster(t, elder, roster, "the workspace's turn ended", func(r *frontendv1.RosterPush) bool {
		return rosterRow(r, f.ws.GetId()).GetDone() != nil
	})
	f.shim.HoldTurns()
	submitted := make(chan struct{})
	go func() {
		defer close(submitted)
		// The older daemon is killed under this call, so its answer says
		// nothing: the delivery it holds open is the whole point.
		_, _ = elder.Client().SubmitPrompt(elder.Ctx(), connect.NewRequest(&zettelv1.SubmitPromptRequest{
			Workspace: f.ws, Said: said("busy across the handover"), IdempotencyKey: "k-beside",
			Origin: conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT,
		}))
	}()
	t.Cleanup(func() { <-submitted })
	f.shim.AwaitCount(harness.RPCStartTurn, 2)

	// Arrange: the older daemon hands over, and its successor is killed alone.
	elder.StageDeployBuild(harness.DeployStaleDaemon)
	if _, err := elder.Client().Deploy(elder.Ctx(), connect.NewRequest(&zettelv1.DeployRequest{})); err != nil {
		t.Fatalf("Deploy = error %v, want the handover accepted", err)
	}
	successor := elder.AwaitAdvertisement("the successor taking over", func(ad daemonaddr.Advertisement) bool {
		return ad.PIDKnown && ad.PID != elder.PID()
	})
	elder.AwaitRunLogRecordFromAnyProcess("the successor's takeover settling", func(r harness.LogRecord) bool {
		return r.PID == successor.PID && r.Message == takeoverSettledMessage
	})
	if err := syscall.Kill(successor.PID, syscall.SIGKILL); err != nil {
		t.Fatalf("kill the successor: %v", err)
	}
	elder.AwaitProcessExit(successor.PID)

	// Arrange: the older daemon holds a lease on its workspace, and the file
	// owes a step only the last daemon may run and does not say that a daemon
	// was ever alone at this layout.
	db := rawStateDB(t, elder)
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{sql: `INSERT INTO leases (id, workspace_id, holder, policy, acquired_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT(workspace_id) DO NOTHING`,
			args: []any{"5e1de47001d5e1de", f.ws.GetId(), int(sessionstate.HolderRestart), int(sessionstate.PolicyHold), time.Now().UnixNano()}},
		{sql: `DROP TRIGGER ` + owedTriggers[0]},
		{sql: `DROP TRIGGER ` + owedTriggers[1]},
		{sql: `UPDATE layout SET version = ?, additive_through = ?, alone_through = NULL WHERE id = 1`, args: []any{owedConstraint - 1, wsm.LayoutVersion}},
	} {
		if _, err := db.ExecContext(context.Background(), statement.sql, statement.args...); err != nil {
			t.Fatalf("arrange the state database: %s: %v", statement.sql, err)
		}
	}
	before := readElderState(t, db, f.ws.GetId())
	if before.serving == "" || before.lease == "" || !before.owed {
		t.Fatalf("arranged %+v, want a serving row, a lease and an owed step for the new daemon to leave alone", before)
	}
	watches := f.shim.Count(harness.RPCWatchSession)

	// Act: an ordinary boot, which joins nothing.
	beside := harness.StartDaemon(t, elder.SuccessorOpts())
	beside.AwaitLogRecord(beside.RunLogPath(), "the takeover beside the older daemon settling", func(r harness.LogRecord) bool {
		return r.Message == takeoverSettledMessage
	})

	// Assert: it serves, and everything the older daemon holds is as it was.
	if got := readElderState(t, db, f.ws.GetId()); got != before {
		t.Fatalf("the older daemon's state beside the new one = %+v, want %+v", got, before)
	}
	if got := f.shim.Count(harness.RPCWatchSession); got != watches {
		t.Fatalf("the older daemon's shim was watched %d times, want the %d from before the boot", got, watches)
	}

	// Act: the older daemon ends.
	elder.Kill()
	f.shim.ReleaseTurns()

	// Assert: its shim is adopted, its hold is let go, and the file says the new
	// daemon is alone on it.
	for what, message := range map[string]string{
		"the ended daemon's hold released":    "released a restart hold that no running daemon would have released",
		"the statement that it is alone":      "this daemon is the only one on the state database; stored data takes the forms only its layout and newer ones read",
		"the last daemon's work taken on now": "every older daemon has ended; this daemon now does what only the last daemon may",
	} {
		beside.AwaitLogRecord(beside.RunLogPath(), what, func(r harness.LogRecord) bool { return r.Message == message })
	}
	f.shim.AwaitCount(harness.RPCWatchSession, watches+1)
	after := readElderState(t, db, f.ws.GetId())
	if after.serving == before.serving || after.serving == "" || after.lease != "" || after.owed ||
		after.layout != wsm.LayoutVersion || after.aloneThrough.Int64 != int64(wsm.LayoutVersion) {
		t.Fatalf("the state once the older daemon ended = %+v, want the workspace served by the new daemon, no lease, nothing owed, and alone through layout %d", after, wsm.LayoutVersion)
	}
}

// takeoverSettledMessage is the record a takeover writes once every adoption
// and bring-up it started has finished (internal/rollout/adopt.go).
const takeoverSettledMessage = "the takeover settled: every adoption and session bring-up it started has finished"
