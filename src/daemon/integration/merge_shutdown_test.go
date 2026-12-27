//go:build integration

package integration

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/harness"

	"connectrpc.com/connect"
)

// merge_shutdown_test.go is a merge running while its daemon goes away: taken
// over by the successor of a handover. What an orderly stop leaves is
// cmd/zettel's (TestTheMergeDrainFindsTheStateClientOpen) and internal/merge's
// (its drain and its recovery) to prove.

// firstRunHoldsGate writes a test gate whose FIRST run holds on a pipe until
// the test releases it (releaseHold on HOLD), and whose every later run
// passes. The run goes on on the test service through any stop of the merge,
// and the resumed merge watches it. The gate is checked in to REPO
// (Repo.WriteTestAllScript); it answers the file the first run creates as it
// begins holding, the pipe, and the file each run writes one line to as it
// starts.
func firstRunHoldsGate(t *testing.T, repo *harness.Repo) (started, hold, runs string) {
	t.Helper()
	gateDir := t.TempDir()
	started = filepath.Join(gateDir, "first-run")
	hold = filepath.Join(gateDir, "hold")
	runs = filepath.Join(gateDir, "runs")
	if err := syscall.Mkfifo(hold, 0o600); err != nil {
		t.Fatalf("making the gate's pipe: %v", err)
	}
	// THE HELD RUN ENDS WITH THE TEST, however the test ends. The gate runs
	// in its own process group, so a daemon the harness SIGKILLs at cleanup
	// leaves it holding on the pipe forever, reparented and outside every
	// stray sweep (its argv names this temp dir, not the state root). Opening
	// the pipe for writing and closing it hands the reader its EOF; with no
	// reader the open answers ENXIO at once and there is nothing to release.
	t.Cleanup(func() { releaseHold(t, hold) })
	body := "#!/bin/sh\n" +
		"echo \"run $*\" >> '" + runs + "'\n" +
		"if [ ! -f '" + started + "' ]; then : > '" + started + "'; cat '" + hold + "' > /dev/null; fi\n" +
		"echo 'daemon: passed in 1s'\nexit 0\n"
	repo.WriteTestAllScript(body)
	return started, hold, runs
}

// releaseStartedRun gives the gate's held run its EOF once that run has said it
// is about to hold. It opens the pipe BLOCKING, so it meets the run's own open
// however long after its word the run makes it: a release that found no reader
// yet would leave the run holding for good. It waits on D's context.
func releaseStartedRun(t *testing.T, d *harness.Daemon, path string) {
	t.Helper()
	released := make(chan error, 1)
	go func() {
		pipe, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err == nil {
			err = pipe.Close()
		}
		released <- err
	}()
	select {
	case err := <-released:
		if err != nil {
			t.Fatalf("releasing the gate's pipe %s: %v", path, err)
		}
	case <-d.Ctx().Done():
		t.Fatalf("releasing the gate's pipe %s: no run opened it: %v", path, d.Ctx().Err())
	}
}

// releaseHold gives a reader blocked on the pipe at path its EOF, and does
// nothing when no reader holds it.
func releaseHold(t *testing.T, path string) {
	t.Helper()
	fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ENXIO) {
		return
	}
	if err != nil {
		t.Errorf("releasing the gate's pipe %s: %v", path, err)
		return
	}
	if err := syscall.Close(fd); err != nil {
		t.Errorf("closing the gate's pipe %s: %v", path, err)
	}
}

// TestAMergeRunningThroughAHandoverResumesInTheSuccessorAndLands covers the
// rolling deploy, the most common restart of all: the incumbent's transfer of
// the workspace suspends its merge mid-gate, and the successor that adopts the
// workspace resumes THAT merge at its recorded step, under the same lease --
// its bubble's identity -- and lands it. NO RUN OF THE GATE IS REPEATED: the one
// the incumbent started goes on on the test service through the handover, and
// the resumed merge watches that very run (internal/merge/gateservice.go). The
// gate is two runs of its script, the rule suites and then the rest, and the
// handover falls in the first.
func TestAMergeRunningThroughAHandoverResumesInTheSuccessorAndLands(t *testing.T) {
	t.Parallel()
	// Arrange: a merge held inside its test gate.
	repo := harness.NewRepo(t)
	started, hold, runs := firstRunHoldsGate(t, repo)
	repo.DeploysAsZettel()
	// The handover chains a second real daemon's boot onto this one's context.
	d := harness.StartDaemon(t, harness.Opts{DurableState: true, Timeout: harness.HandoverChainTimeout})
	repoRef := mergeRepositoryRef(t, d, repo)
	f := mergeCreateChild(t, d, repoRef, "handed", "do the handed thing", nil)
	harness.CommitWork(t, f.ws.GetDir())
	if _, err := d.Client().FinishWorkspace(d.Ctx(), connect.NewRequest(harness.FinishRequest(f.ws))); err != nil {
		t.Fatalf("FinishWorkspace = error %v, want the deploy enqueued", err)
	}
	d.AwaitFileExists(started)
	var lease string
	d.WithDB(func(db *sql.DB) {
		if err := db.QueryRow("SELECT id FROM leases WHERE workspace_id = ?", f.ws.GetId()).Scan(&lease); err != nil {
			t.Fatalf("reading the merge's lease: %v", err)
		}
	})
	daemonStream := d.WatchDaemonStream()

	// Act: a deploy of a newer daemon hands every workspace over.
	d.StageDeployBuild(harness.DeployStaleDaemon)
	if _, err := d.Client().Deploy(d.Ctx(), connect.NewRequest(&zettelv1.DeployRequest{})); err != nil {
		t.Fatalf("Deploy = error %v, want the handover accepted", err)
	}
	announced := harness.AwaitView(t, d.Ctx(), daemonStream, "shutdown_announced", func(r *zettelv1.WatchDaemonResponse) bool {
		return r.GetShutdownAnnounced() != nil
	}).GetShutdownAnnounced()
	harness.AwaitView(t, d.Ctx(), f.host, "transferred", func(r *zettelv1.WatchHostWorkspaceResponse) bool {
		return r.GetTransferred() != nil
	})
	// THE RENDEZVOUS COMPLETES ON BOTH PARTICIPANTS' CALLS, so the two are
	// made together, as the editor and the webview make them.
	successor := drainDial(announced.GetAddress())
	if o := adoptBothParticipants(d, successor, f.ws); o.hostErr != nil || o.webErr != nil {
		t.Fatalf("AdoptHostWorkspace = %v, AdoptWebWorkspace = %v; want the successor to adopt the workspace", o.hostErr, o.webErr)
	}

	// Assert: the incumbent suspended the merge for the transfer, the
	// successor resumed it at its tests under the same lease, and it landed.
	d.AwaitLogRecord(d.RunLogPath(), "the merge's suspension for the transfer", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.merge.transfer" && r.Context["step"] == "tests"
	})
	resumed := d.AwaitRunLogRecordFromAnyProcess("the successor's resume", func(r harness.LogRecord) bool {
		return r.PID != d.PID() && r.Operation == "daemon.merge.recover" && strings.Contains(r.Message, "resumes at the step it recorded")
	})
	if resumed.Context["step"] != "tests" || resumed.Context["lease"] != lease {
		t.Fatalf("the successor's resume record is %v, want step tests under lease %s", resumed.Context, lease)
	}
	releaseStartedRun(t, d, hold)
	d.AwaitRunLogRecordFromAnyProcess("the successor's landing", func(r harness.LogRecord) bool {
		return r.PID != d.PID() && harness.IsLandingDeployed(r)
	})
	// Assert: the successor watched the incumbent's run of the rule suites to
	// its end and ran only the rest itself. A repeated run would have passed
	// too, so only the runs' count tells.
	ran, err := os.ReadFile(runs)
	if err != nil {
		t.Fatalf("read the gate's runs: %v", err)
	}
	if got := strings.Split(strings.TrimSpace(string(ran)), "\n"); len(got) != 2 || got[0] == got[1] {
		t.Fatalf("the gate ran %d times, want the incumbent's run of the rule suites carried over and one run of the rest:\n%s", len(got), ran)
	}
}
