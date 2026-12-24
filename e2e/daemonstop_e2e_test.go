// daemonstop_e2e_test.go — the host's stop, measured against the WHOLE world.
//
// THE DEFECT, MEASURED. Over one 24-scenario Emacs e2e run the teardown's
// reaper found 17 surviving `zettel` processes, 24 surviving shims and
// 48 surviving `shim-lock` holders, and the container's resident memory
// climbed from 0.5 GiB to 3.1 GiB across a full run — enough that a second
// concurrent sandbox OOM-killed the first. Two causes, one per layer:
//
//  1. the daemon exited without standing its shims down. Every shim is spawned
//     into a process group of ITS OWN so a bounce can hand it to an adopting
//     successor, and `UpdateShutdownSchedule{now}` has no successor — its
//     announcement carries no address — so each one was left holding the
//     workspace's two kernel claims with nothing to adopt it; and
//  2. the Emacs teardown fired the stop and killed Emacs in the same breath,
//     taking the exchange carrying the request with it (that layer is
//     since removed).
//
// This file covers (1) against the real thing: the real store, the real
// sidecar, a real daemon and the real Node shim with its real `shim-lock`
// children. It deliberately does NOT drive Emacs — the leak belongs to the
// daemon, and asserting it here isolates the subject from the editor.
package e2e

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"zettel/e2e/kit/stack"
	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/grantedclock"
	"zettel/daemon/integration/harness"

	"connectrpc.com/connect"
)

// straySettleBound is how long the kernel is given to finish reaping a process
// group the daemon already SIGKILLed and already waited on
// (shimclient.client.Kill signals the group and then blocks on the reap), plus
// the daemon's own exit.
//
// MEASURED: with the stand-down in place the stray set reads empty on the
// first read every time across this test's -count=10 run. Two seconds is a
// hundred times that; anything still standing after it is a leak, not a slow
// reap.
const straySettleBound = 2 * time.Second

// testHostRequestedStopLeavesNoProcessBehind pins the whole-tree guarantee the
// proto's `now` states ("stop accepting work, flush in-flight writes, go"):
// after the host's stop, nothing this world started is still running except
// the store and the sidecar, which the test owns and stands down itself.
//
// The workspace is parked at a PERMISSION GATE, which is the state the leak
// was worst in and the one a freeness-waiting stop could never get out of: the
// real shim's `canUseTool` callback is standing on an ask nobody will answer,
// so the turn never ends on its own.
//
// Seam: daemon -> shim, store and sidecar, the host's stop reaping every process the world started
func testHostRequestedStopLeavesNoProcessBehind(t *testing.T) {
	// Arrange: a live session with a real shim, parked on an open ask.
	w := stack.ScenarioLifecycleWorld(t, harness.Opts{})
	ws := w.NewWorkspace(t)
	w.RequireOpen(t, ws)
	// THE STOP IS THE DAEMON'S OWN ORDERED STAND-DOWN, so no system writes a
	// WARN or ERROR for it: the daemon's sweep runs with nothing declared, and
	// assertNoWarningInAnySystemLog reads the shim's, the store's and the
	// sidecar's logs too.
	stack.SubmitPrompt(t, w, ws, "!perm-hold")
	stack.AwaitFeedRow(t, w, ws, "the open permission ask", func(r *frontendv1.FeedRow) bool {
		return r.GetPermission().GetOpen() != nil
	})
	before := w.StrayPIDs()
	holders := lockHolders(t, w)
	if len(before) < 2 {
		t.Fatalf("only %d process(es) name this world's state root before the stop (%v); the daemon and at least one shim were expected, so this test could pass without reclaiming anything", len(before), before)
	}

	// Act: exactly what Emacs sends (lisp/daemon.el's
	// `zettel-workspace-frontend-daemon-stop`).
	//
	// ON ITS OWN BOUND, NOT ON WHAT THE RUN HAS LEFT. w.Ctx() is the WHOLE
	// RUN's budget, and everything above has already spent out of it: a real
	// daemon boot, a store, a sidecar, a real Node shim spawn and a turn driven
	// to an open permission ask. Handing that remainder to the stop makes this
	// call answer for time it did not spend -- the stop itself measures 9ms p50
	// and 15ms max across 104 runs of this shape, so a `deadline_exceeded` here
	// on a shared budget names the wrong step. DefaultTimeout is ~330x the
	// measured max, which is a failure bound for the stop and nothing else.
	stopCtx, cancelStop := grantedclock.WithBound(w.Ctx(), stack.DefaultTimeout)
	defer cancelStop()
	resp, err := w.Client().UpdateShutdownSchedule(stopCtx, connect.NewRequest(&zettelv1.UpdateShutdownScheduleRequest{
		Action: &zettelv1.UpdateShutdownScheduleRequest_Now{Now: &zettelv1.UpdateShutdownScheduleNow{
			Reason: &zettelv1.DrainReason{Kind: &zettelv1.DrainReason_Operator{
				Operator: &zettelv1.DrainReasonOperator{Note: "emacs"},
			}},
		}},
	}))

	// Assert
	if err != nil || resp.Msg.GetSuccess() == nil {
		t.Fatalf("UpdateShutdownSchedule{now} = (%v, %v), want a success", resp, err)
	}
	w.AwaitExit()
	if left := awaitWorldStraysGone(t, w, straySettleBound); len(left) > 0 {
		t.Fatalf("the host's stop left %d process(es) alive: %v — a shim outliving its daemon keeps ~95 MiB resident and holds the workspace lock that refuses the next session", len(left), left)
	}
	// THE LOCK HOLDERS ARE NO STRAY: they name the lock directory, which is
	// beside the state root and not in it, so the listing above cannot see one
	// that outlived its shim.
	settling, cancelSettling := grantedclock.WithBound(context.Background(), straySettleBound)
	defer cancelSettling()
	if err := stack.AwaitPIDsGone(settling, holders); err != nil {
		t.Fatalf("the host's stop left a lock holder of the shim's alive, which refuses the next session: %v", err)
	}
	// The store and the sidecar are the test's OWN and were spared from the
	// stray key, so their survival has to be stated separately: a stop that
	// reclaimed them too would be over-broad in exactly the way the exemption
	// exists to prevent.
	if w.Store.Exited() {
		t.Errorf("the host's stop took the store down with it; the store is the test's own process, not the daemon's tree")
	}
	if w.Sidecar.Exited() {
		t.Errorf("the host's stop took the sidecar down with it; the sidecar is the test's own process, not the daemon's tree")
	}
	assertNoConclusionBudgetSpent(t, w)
	assertNoWarningInAnySystemLog(t, w)
}

// lockHolders answers the `shim-lock` processes holding W's kernel locks: the
// real shim's children, one for its workspace and one for its session.
func lockHolders(t *testing.T, w *stack.World) []int {
	t.Helper()
	var pids []int
	for _, lock := range []string{"workspace", "session"} {
		out, err := exec.Command("pgrep", "-f", regexp.QuoteMeta(w.LockDir)+"/"+lock+"-").Output()
		if err != nil {
			t.Fatalf("no process holds the %s lock of a live session in %s: %v", lock, w.LockDir, err)
		}
		for _, field := range strings.Fields(string(out)) {
			pid, err := strconv.Atoi(field)
			if err != nil {
				t.Fatalf("pgrep answered %q, want pids: %v", out, err)
			}
			pids = append(pids, pid)
		}
	}
	return pids
}

// assertNoWarningInAnySystemLog fails the test on every WARN or worse in ANY
// log this world wrote: the daemon's run log and workspace sinks, the shim's,
// the sidecar's and the store's. The daemon's own sweep reads only the
// daemon's.
//
// It pins what a bounce relies on (2026-10-03): the stand-down
// `UpdateShutdownSchedule{now}` performs is the daemon's own, so it ends every
// shim against a store that is still up, every shim concludes its session
// cleanly, and the daemon reads every exit as one it ordered. A bounce that
// killed the shims and the store from outside instead put `shim died` in the
// daemon's log and `the store could not be reached` in every shim's.
func assertNoWarningInAnySystemLog(t *testing.T, w *stack.World) {
	t.Helper()
	for _, warning := range systemWarnings(t, w) {
		t.Error(warning)
	}
}

// systemWarnings is every WARN or worse in the logs of W's systems. The store
// of a lifecycle family logs beside the steps' state roots, not under W's own,
// so its log is read by its own path.
func systemWarnings(t *testing.T, w *stack.World) []string {
	t.Helper()
	pattern := filepath.Join(w.StateDir, "logs", "*.log")
	paths, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatalf("glob %s: %v", pattern, err)
	}
	if len(paths) == 0 {
		t.Fatalf("no log matches %s, so this assertion could pass reading nothing", pattern)
	}
	if !slices.Contains(paths, w.Store.LogPath) {
		paths = append(paths, w.Store.LogPath)
	}
	var found []string
	for _, path := range paths {
		for _, r := range harness.ReadLog(t, path) {
			switch r.Level {
			case "warn", "warning", "error", "fatal":
				found = append(found, fmt.Sprintf("%s: %s %s: %s", filepath.Base(path), r.Level, r.Operation, r.Message))
			}
		}
	}
	return found
}

// assertNoConclusionBudgetSpent fails when any of W's system logs records a
// teardown that waited out a conclusion budget.
func assertNoConclusionBudgetSpent(t *testing.T, w *stack.World) {
	t.Helper()
	for _, record := range stack.ConclusionBudgetRecords(t, filepath.Join(w.StateDir, "logs")) {
		t.Errorf("%s — the shim's teardown rode a conclusion budget rather than ending its tails", record)
	}
}

// awaitWorldStraysGone waits until nothing but the test's own spared
// processes names the world's state root, answering whatever is left at the
// bound. Each round waits on the exit events of the strays it has not yet seen
// exit (stack.AwaitPIDsGone), then reads the table again for any a stray
// started; one seen to exit is never waited on again, so an exited stray its
// new parent has not reaped yet ends no round early and costs no spin.
func awaitWorldStraysGone(t *testing.T, w *stack.World, bound time.Duration) []int {
	t.Helper()
	ctx, cancel := grantedclock.WithBound(context.Background(), bound)
	defer cancel()
	exited := map[int]bool{}
	for {
		var left []int
		for _, pid := range w.StrayPIDs() {
			if !exited[pid] {
				left = append(left, pid)
			}
		}
		if len(left) == 0 {
			return nil
		}
		if err := stack.AwaitPIDsGone(ctx, left); err != nil {
			if ctx.Err() == nil {
				t.Fatalf("await the strays %v: %v", left, err)
			}
			return left
		}
		for _, pid := range left {
			exited[pid] = true
		}
	}
}
