//go:build integration

package integration

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"zettel/daemon/integration/harness"
)

// TestADaemonStandsDownWhenWhatItOwnsOnDiskVanishes takes, from under a
// daemon serving a workspace, the whole state root it owns, and holds it to
// exiting on its own -- within ONE harness wait -- non-zero, with the loss
// named and its shim gone first.
//
// A daemon whose state root was deleted used to serve on indefinitely: the
// integration suite's own orphans, reparented to launchd with their roots
// gone, went on sweeping and retrying until someone killed them by hand.
//
// ONE LOSS: the root watch does not depend on which file went, and which loss
// the claim names is pinned per file by daemonaddr's TestVerify. This is also
// the suite's witness that a failed run exits non-zero.
func TestADaemonStandsDownWhenWhatItOwnsOnDiskVanishes(t *testing.T) {
	t.Parallel()
	const want = "is gone"
	// Arrange
	f := newOpened(t, harness.Opts{})
	shimPID := f.d.Shim(f.ws).Info().PID
	if shimPID == 0 {
		t.Fatalf("the served workspace's shim reports no pid")
	}
	f.d.ExpectWarnings("daemon.cmd.state_root")
	// The non-zero stand-down is the subject.
	f.d.ExpectFailedExit()

	// Act
	// ONE ATOMIC STEP takes the root: removing a tree the daemon still writes in
	// can fail half done.
	if err := os.Rename(f.d.StateDir, f.d.StateDir+".aside"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	code := f.d.AwaitExit()
	// NOTHING CAN ADOPT A SHIM WHOSE ROOT IS GONE, so the stand-down stops it:
	// its exit has landed by the time the daemon's has.
	harness.AwaitProcessExit(t, shortTimeout(t, f.d.Ctx(), 200*time.Millisecond), shimPID)

	// Assert
	stderr := f.d.Stderr()
	if code == 0 {
		t.Fatalf("the daemon exited 0 after losing its state root, want a non-zero stand-down\nstderr:\n%s", stderr)
	}
	if !strings.Contains(stderr, "stood down") || !strings.Contains(stderr, want) {
		t.Fatalf("the exit does not name the loss %q:\n%s", want, stderr)
	}
	// THE RECORD IS READ OFF THE TERMINAL MIRROR, because the run log went with
	// the root it lived in.
	if !hasStandDownRecord(stderr, want) {
		t.Fatalf("no ERROR daemon.cmd.state_root record naming %q:\n%s", want, stderr)
	}
}

// hasStandDownRecord reports whether the terminal mirror carries the ERROR
// stand-down record with a cause naming want.
func hasStandDownRecord(stderr, want string) bool {
	for _, line := range strings.Split(stderr, "\n") {
		var rec harness.LogRecord
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		cause, _ := rec.Context["cause"].(string)
		if rec.Level == "error" && rec.Operation == "daemon.cmd.state_root" && strings.Contains(cause, want) {
			return true
		}
	}
	return false
}
