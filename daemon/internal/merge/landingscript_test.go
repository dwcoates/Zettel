package merge

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/recordlock"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/mergestate"
)

// Records of a landing left running.
const (
	landingLateRecord  = "the remediation's direct landing outlived its bound; it is left running, and the finish runs again once it ended"
	landingOverRecord  = "the direct landing left running ended; the merge queue lead's finish runs again"
	landingStillRecord = "the merge queue lead's last landing still runs, so its finish does not start; the landing's end starts it"
)

// checkoutHeld reports whether something holds the lock of REPO's main checkout.
func checkoutHeld(t *testing.T, h *harness, repo mergestate.RepoKey) bool {
	t.Helper()
	lock, err := recordlock.TryHoldInheritable(h.o.mainCheckoutLock(repo))
	if err != nil {
		t.Fatal(err)
	}
	if lock == nil {
		return true
	}
	lock.LetGo()
	return false
}

func TestALandingsScriptHoldsTheMainCheckoutsLock(t *testing.T) {
	// Arrange
	h := finishing(t)
	entered, release := h.hooks.hold("feature", "")
	done := finishAsync(h)
	receiveWithin(t, entered, "the landing")

	// Act
	during := checkoutHeld(t, h, deployCheckKey(h))
	close(release)
	if err := receiveWithin(t, done, "the finish"); err != nil {
		t.Fatalf("FinishRemediation: %v", err)
	}

	// Assert
	if !during || checkoutHeld(t, h, deployCheckKey(h)) {
		t.Fatalf("held while the script ran %v, want it held then and free after", during)
	}
	runs := h.hooks.ran()
	if len(runs) != 1 || runs[0].extraFiles != 1 || !slices.Equal(runs[0].env, landingEnv) {
		t.Fatalf("landings %+v, want one handed the lock and git's settings %v", runs, landingEnv)
	}
}

func TestLandingEnvCountsItsGitSettings(t *testing.T) {
	// Assert: git reads only as many as GIT_CONFIG_COUNT says.
	want := []string{"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=maintenance.auto", "GIT_CONFIG_VALUE_0=false", "GIT_CONFIG_KEY_1=core.fsmonitor", "GIT_CONFIG_VALUE_1=false"}
	if !slices.Equal(landingEnv, want) {
		t.Fatalf("landingEnv = %v, want %v", landingEnv, want)
	}
}

// TestALandingPastItsBoundIsLeftRunningAndItsEndRunsTheFinishAgain covers the
// script's own bound: nothing signals the script, and nothing polls for it.
func TestALandingPastItsBoundIsLeftRunningAndItsEndRunsTheFinishAgain(t *testing.T) {
	// Arrange
	h := finishing(t)
	h.outlived(landDirectBound)
	h.hooks.outputs["feature"] = "[land-direct] merged feature into master"
	entered, release := h.hooks.hold("feature", "")
	deploys := make(chan struct{})
	h.rollout.onLanded = func() { close(deploys) }

	// Act
	err := h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch)

	// Assert: the run ended, and the script did not.
	receiveWithin(t, entered, "the landing")
	if err != nil {
		t.Fatalf("FinishRemediation: %v", err)
	}
	if f := finishOf(t, h); f == nil || f.Step != deploystate.RemediationLanding || f.GateRounds != 0 || !checkoutHeld(t, h, deployCheckKey(h)) {
		t.Fatalf("finish %+v, checkout held %v; want it at its landing with the script running on", f, checkoutHeld(t, h, deployCheckKey(h)))
	}
	late, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: opRemediationFinish, Message: landingLateRecord})
	if !ok || late.Context["bound"] != landDirectBound.String() || late.Context[dlog.KeyWorkspaceID] != "ws-fixer" || late.Context["output"] != h.hooks.outputs["feature"] {
		t.Fatalf("record %+v (found %v), want the bound and what the script wrote at ERROR", late, ok)
	}
	if len(h.briefNames) != 0 || logged(h, "error", stepFailedRecord) {
		t.Fatalf("briefs %v, records %v; want nothing sent back", h.briefNames, h.logs.Records())
	}
	if got := activities(h); !slices.Equal(got, []string{"testing:passed", "landing:failed"}) {
		t.Fatalf("activities %v, want the landing's failure", got)
	}

	// Act: a pass finds the finish while the script runs.
	h.o.startRemediationFinish(*finishOf(t, h), false)

	// Assert
	if len(h.hooks.ran()) != 1 || !logged(h, "info", landingStillRecord) {
		t.Fatalf("landings %d, records %v; want no second landing beside the first", len(h.hooks.ran()), h.logs.Records())
	}

	// Act: the script ends.
	h.outlived()
	close(release)

	// Assert
	receiveWithin(t, deploys, "the finish's deploy")
	if f := finishOf(t, h); f == nil || f.Step != deploystate.RemediationDeploying || len(h.hooks.ran()) != 2 {
		t.Fatalf("finish %+v after %d landings, want the second to have completed it", f, len(h.hooks.ran()))
	}
	if over, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "info", Operation: opRemediationFinish, Message: landingOverRecord}); !ok || over.Context["exit_code"] == nil {
		t.Fatalf("record %+v (found %v), want the script's end", over, ok)
	}
	if landings := landingsOf(t, h, deployCheckKey(h)); len(landings) != 1 {
		t.Fatalf("landings %+v, want it recorded once", landings)
	}
}

func TestALandingLeftRunningWhoseWorkspaceMovedIsNotRunHere(t *testing.T) {
	// Arrange
	h := finishing(t)
	h.outlived(landDirectBound)
	_, release := h.hooks.hold("feature", "")
	if err := h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch); err != nil {
		t.Fatalf("FinishRemediation: %v", err)
	}
	if err := h.o.SuspendForTransfer(context.Background(), "ws-fixer"); err != nil {
		t.Fatalf("SuspendForTransfer: %v", err)
	}

	// Act
	close(release)

	// Assert
	awaitLogged(t, h, dlog.RecordQuery{Level: "info", Operation: opRemediationFinish, Message: finishHandedOnRecord})
	if f := finishOf(t, h); f == nil || f.Step != deploystate.RemediationLanding || len(h.hooks.ran()) != 1 {
		t.Fatalf("finish %+v after %d landings, want it left at its landing for the next daemon", f, len(h.hooks.ran()))
	}
}

func TestALandingWhoseLogCannotBeMadeRunsNoScript(t *testing.T) {
	// Arrange: a file stands where the logs' directory goes, once the gate wrote
	// its own there.
	h := finishing(t)
	logs := LogsDir(h.o.deps.StateDir)
	h.o.deps.DB = &parkedWrites{State: h.o.deps.DB, passing: func() {
		if err := os.RemoveAll(logs); err != nil {
			t.Error(err)
		}
		if err := os.WriteFile(logs, nil, 0o600); err != nil {
			t.Error(err)
		}
	}}

	// Act
	err := h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch)

	// Assert
	if err != nil {
		t.Fatalf("FinishRemediation: %v", err)
	}
	if f := finishOf(t, h); f == nil || f.Step != deploystate.RemediationFixing || len(h.hooks.ran()) != 0 || checkoutHeld(t, h, deployCheckKey(h)) {
		t.Fatalf("finish %+v after %d landings, want it sent back, nothing run and the checkout free", f, len(h.hooks.ran()))
	}
	record, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: opRemediationFinish, Message: stepFailedRecord})
	if !ok || !strings.Contains(record.Context["error"].(string), logs) {
		t.Fatalf("record %+v (found %v), want the ERROR naming the log", record, ok)
	}
}

func TestALandingWhoseLogsOwnCopyCannotBeClosedStillLands(t *testing.T) {
	// Arrange
	h := finishing(t)
	h.hooks.closesOutput = true

	// Act
	err := h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch)

	// Assert
	if f := finishOf(t, h); err != nil || f == nil || f.Step != deploystate.RemediationDeploying {
		t.Fatalf("FinishRemediation = %v, finish %+v; want it landed", err, f)
	}
	record, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: opRemediationFinish, Message: "the daemon's own copy of the direct landing's log could not be closed"})
	if !ok || record.Context["log"] == nil || record.Context[dlog.KeyWorkspaceID] != "ws-fixer" || record.Context["error"] == nil {
		t.Fatalf("record %+v (found %v), want the failed close at ERROR naming the log", record, ok)
	}
}

func TestALandingLeftRunningWhoseEndCannotBeReadSaysSo(t *testing.T) {
	// Arrange
	h := finishing(t)
	h.outlived(landDirectBound)
	h.hooks.endErrs = map[string]error{"feature": errors.New("wait: no child processes")}
	_, release := h.hooks.hold("feature", "")
	if err := h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch); err != nil {
		t.Fatalf("FinishRemediation: %v", err)
	}
	if err := h.o.SuspendForTransfer(context.Background(), "ws-fixer"); err != nil {
		t.Fatalf("SuspendForTransfer: %v", err)
	}

	// Act
	close(release)

	// Assert
	over := awaitLogged(t, h, dlog.RecordQuery{Level: "info", Operation: opRemediationFinish, Message: landingOverRecord})
	if over.Context["error"] != "wait: no child processes" {
		t.Fatalf("record %+v, want why its end could not be read", over)
	}
}

func TestLandingOutput(t *testing.T) {
	const unreadRecord = "the remediation's direct landing ran but its log could not be read"
	tests := []struct {
		name       string
		written    string
		absent     bool
		want       string
		wantFailed bool
	}{
		{name: "what the script wrote, trimmed", written: "\nrefused\n", want: "refused"},
		{name: "a log that cannot be read says so", absent: true, want: "its output could not be read: ", wantFailed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			path := filepath.Join(t.TempDir(), "landing.log")
			if !tt.absent {
				if err := os.WriteFile(path, []byte(tt.written), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			got := h.o.landingOutput(path, dlog.Context{dlog.KeyWorkspaceID: "ws-fixer", "log": path})

			// Assert
			if !strings.HasPrefix(got, tt.want) || (!tt.wantFailed && got != tt.want) {
				t.Fatalf("landingOutput = %q, want %q", got, tt.want)
			}
			record, failed := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: opRemediationFinish, Message: unreadRecord})
			if failed != tt.wantFailed || (failed && (record.Context["log"] != path || record.Context["error"] == nil)) {
				t.Fatalf("record %+v (found %v), want the unread log at ERROR %v", record, failed, tt.wantFailed)
			}
		})
	}
}

func TestALandingWaitsForTheCheckoutAndThenForItsScript(t *testing.T) {
	// Arrange: another writer holds the checkout, and the script does not end.
	h := finishing(t)
	other := writeCheckout(t, h, deployCheckKey(h))
	_, release := h.hooks.hold("feature", "")
	done := finishAsync(h)

	// Act and assert: each wait in its turn, of its own bound.
	h.waits.AwaitAsked(mainCheckoutWait)
	other.LetGo()
	h.waits.AwaitAsked(landDirectBound)
	close(release)
	if err := receiveWithin(t, done, "the finish"); err != nil {
		t.Fatalf("FinishRemediation: %v", err)
	}
}

func TestLandingBounds(t *testing.T) {
	// Assert
	if landDirectBound != 16*time.Second || mainCheckoutWait != 16*time.Second {
		t.Fatalf("a landing's bound is %s and the checkout's %s, want 16s each", landDirectBound, mainCheckoutWait)
	}
}
