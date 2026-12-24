package stack

import (
	"context"
	"fmt"
	"os/exec"
	"syscall"
	"testing"
	"time"
	"zettel/daemon/integration/grantedclock"
	"zettel/daemon/integration/harness"
	"zettel/e2e/kit"
	workspacev1 "zettel/proto/workspace/v1"
)

// TestEachLayerBoundOutlivesWhatItsChildDrives pins each bound the layer's
// page is waited on against the budget of what the page drives inside it: a
// bound under that budget would kill a page still inside time the Go side
// gave it.
func TestEachLayerBoundOutlivesWhatItsChildDrives(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		bound time.Duration
		floor time.Duration
	}{
		{
			name:  "the handover's bound outlives the handover chain it drives",
			bound: WebappLayerHandoverTimeout,
			floor: harness.HandoverChainTimeout,
		},
		{
			name:  "a cold child's mount bound outlives its cold collect",
			bound: WebappLayerColdMountTimeout,
			floor: wlColdCollectBound,
		},
		{
			name:  "the asks' bound outlives the harness's one wait",
			bound: WebappLayerAsksTimeout,
			floor: harness.DefaultTimeout,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange / Act: the constants themselves are the subject.
			got := tc.bound

			// Assert.
			if got <= tc.floor {
				t.Errorf("the bound = %s, want more than %s", got, tc.floor)
			}
		})
	}
}

// TestWlKillTreeReapsAGrandchild pins the reason WlStartVitest puts its child
// in its own process group.
//
// `npm run` is a wrapper: the process the Go side holds is not the one doing
// the work, and vitest's own worker pool is a further generation down. A kill
// aimed at cmd.Process alone left every worker alive and reparented to init,
// spinning on the box for the rest of the suite. This drives the exact shape
// with a shell standing in for npm: the parent exits immediately, and only a
// group-wide kill can reach the grandchild it left behind.
func TestWlKillTreeReapsAGrandchild(t *testing.T) {
	t.Parallel()
	// Arrange: a shell that spawns a long-lived grandchild, reports its pid,
	// and waits — the npm/vitest shape.
	report := reportFIFO(t, t.TempDir(), "grandchild.pid")
	cmd := exec.Command("/bin/sh", "-c",
		fmt.Sprintf("sleep 600 & echo $! > %s; wait", report))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the stand-in child: %v", err)
	}
	child := &WlChild{t: t, cmd: cmd, done: make(chan error, 1)}
	exited := make(chan struct{})
	go func() {
		err := cmd.Wait()
		close(exited)
		child.done <- err
	}()

	grandchild := readReportedPID(t, report, exited)
	if err := syscall.Kill(grandchild, 0); err != nil {
		t.Fatalf("the grandchild %d is not running before the kill: %v", grandchild, err)
	}

	// Act.
	child.killTree()

	// Assert: the grandchild is gone, not merely its parent.
	gone, cancel := grantedclock.WithBound(context.Background(), DefaultTimeout)
	defer cancel()
	if err := AwaitPIDsGone(gone, []int{grandchild}); err != nil {
		_ = syscall.Kill(grandchild, syscall.SIGKILL)
		t.Fatalf("the grandchild survived killTree; the kill reached the parent only: %v", err)
	}
}

// TestThePagesChildIsForbiddenVendorCalls pins the tripwire every vitest
// child is started with, and what addresses its page.
func TestThePagesChildIsForbiddenVendorCalls(t *testing.T) {
	// Arrange
	w := helpersWorld(t)
	ws := &workspacev1.WorkspaceRef{Id: "ws-1", Dir: "/w/one"}

	// Act
	env := WlChildEnv(t, w, ws)

	// Assert
	for name, want := range map[string]string{
		"ZETTEL_FORBID_VENDOR_CALLS": "1",
		"ZETTEL_WEBAPP_LAYER":        "1",
		"ZETTEL_E2E_DAEMON_URL":      "http://" + w.Addr,
		"ZETTEL_E2E_WORKSPACE_ID":    "ws-1",
		"ZETTEL_E2E_WORKSPACE_DIR":   "/w/one",
	} {
		if got := kit.ValueOf(env, name); got != want {
			t.Errorf("the child's %s = %q, want %q", name, got, want)
		}
	}
}
