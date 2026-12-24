//go:build integration

package integration

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"connectrpc.com/connect"
	_ "modernc.org/sqlite"

	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/harness"
	"zettel/daemon/internal/daemonaddr"
	"zettel/daemon/internal/stateroot"
)

// THE 2026-09-27 INCIDENT'S RESTART, END TO END.
//
// master landed a state layout bump and the deploy handed the daemon over to a
// successor that exited refusing the older layout, so five workspaces were
// transferred to a dead address and their quiesce holds outlived every daemon
// after it. A breaking layout is a restart now, which the test below stages
// with real daemon processes. NO MIGRATION RUNS HERE: the staged build only
// answers that its layout is the next one, by a breaking step, and the
// replacement the incumbent spawns is the incumbent's own program. The
// migration is internal/wsm's to prove. The handover's own refusals are unit-pinned in
// internal/rollout (TestASuccessorThatDiesBeforeItIsReadyIsHandedNothing) and
// a dead daemon's holds in internal/boot
// (TestTheBootReleasesALeaseItsOwnerLeftBehind).

// stateDB answers the daemon's state database path.
func stateDB(t *testing.T, d *harness.Daemon) string {
	t.Helper()
	layout, err := stateroot.Root(d.StateDir, "")
	if err != nil {
		t.Fatalf("stateroot.Root: %v", err)
	}
	return layout.DB()
}

// rawStateDB opens the state database beside the daemon that serves it, with
// no layout check and no migration.
func rawStateDB(t *testing.T, d *harness.Daemon) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", stateDB(t, d)+"?_pragma=busy_timeout(5000)&_pragma=synchronous(OFF)")
	if err != nil {
		t.Fatalf("open the state database: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close the state database: %v", err)
		}
	})
	return db
}

// heldLeases answers every lease row in the state database.
func heldLeases(t *testing.T, d *harness.Daemon) []string {
	t.Helper()
	rows, err := rawStateDB(t, d).QueryContext(context.Background(), `SELECT id || ' ' || workspace_id || ' holder=' || holder FROM leases`)
	if err != nil {
		t.Fatalf("read the leases: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("scan a lease: %v", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the leases: %v", err)
	}
	return out
}

func TestALayoutChangeRestartsTheDaemonAndItsReplacementServes(t *testing.T) {
	t.Parallel()
	// Arrange
	selfRepo, d := drainSelfRepoDaemon(t)
	f := drainOpenWorkspace(t, d)
	f.shim.ExpectStartSession()
	f.shim.ExpectWatchSession()
	daemonStream := d.WatchDaemonStream()
	before, err := os.ReadFile(d.AddrFile())
	if err != nil {
		t.Fatalf("read daemon.addr: %v", err)
	}
	incumbent := harness.AddrAdvertisement(string(before))

	// Act
	began := time.Now()
	drainTriggerDeploy(t, d, selfRepo, harness.DeployStaleDaemonNewLayout)

	// Assert: a plain bounce is announced -- no successor is listening.
	announced := harness.AwaitView(t, d.Ctx(), daemonStream, "shutdown_announced", func(r *zettelv1.WatchDaemonResponse) bool {
		return r.GetShutdownAnnounced() != nil
	}).GetShutdownAnnounced()
	if announced.Address != nil || announced.GetCause().GetSelfMergeRollout() == nil {
		t.Fatalf("shutdown_announced = %v, want a self-merge rollout with no successor address", announced)
	}
	// Assert: the incumbent exits in order, and a replacement takes the claim.
	if code := d.AwaitExit(); code != 0 {
		t.Fatalf("the incumbent's exit code = %d, want an orderly 0", code)
	}
	replacement := awaitNewAdvertisement(t, d, incumbent)
	health, err := drainDial(replacement).DaemonHealth(d.Ctx(), connect.NewRequest(&zettelv1.DaemonHealthRequest{}))
	if err != nil || health.Msg == nil {
		t.Fatalf("DaemonHealth on the replacement = (%v, %v), want it serving", health, err)
	}
	// Assert: the replacement found the workspace in the state the incumbent
	// left and adopted its running shim: it watches the session there, and
	// started no other on it. No hold outlived the incumbent.
	watched, cancel := d.WaitCtx()
	defer cancel()
	harness.AwaitLogRecordFor(t, watched, harness.WorkspaceLogPath(f.ws.GetDir(), "shim"), "the replacement watching the session on the running shim", func(r harness.LogRecord) bool {
		return r.Operation == "shim.fake."+harness.RPCWatchSession && recordedAt(t, r).After(began)
	})
	if got := f.shim.Count(harness.RPCStartSession); got != 1 {
		t.Fatalf("StartSession was called %d times across the restart, want the original 1", got)
	}
	if leases := heldLeases(t, d); len(leases) != 0 {
		t.Fatalf("leases after the restart = %v, want none", leases)
	}
}

// awaitNewAdvertisement waits for daemon.addr to name an advertiser other
// than OLD's, following the file's changes, and answers the replacement's own
// private address: every daemon advertises the one shared address, so the
// replacement is the advertiser that changed.
func awaitNewAdvertisement(t *testing.T, d *harness.Daemon, old daemonaddr.Advertisement) string {
	t.Helper()
	return d.AwaitAdvertisement(fmt.Sprintf("a replacement for pid %d", old.PID), func(ad daemonaddr.Advertisement) bool {
		return ad.Address != "" && ad.PIDKnown && ad.PID != old.PID
	}).Daemon()
}
