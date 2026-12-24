//go:build integration

package integration

import (
	"os"
	"testing"
	"time"

	"zettel/daemon/integration/harness"
)

// reaperEnv runs the landed-worktree reaper's schedule fast enough to observe:
// the first sweep a moment after boot, then one every 200ms, so a sweep runs
// after the test has registered its repository. The idle threshold stays the
// production 24h; the fixture's trees are aged past it. The reaper runs in the
// Resource Manager, which the harness hands these knobs (Opts.ExtraEnv), and
// it reads the daemon's records from the state root's database, so each test
// starts its daemon on durable state.
var reaperEnv = []string{
	"ZETTEL_WORKTREE_REAP_START_DELAY=10ms",
	"ZETTEL_WORKTREE_REAP_EVERY=200ms",
}

// TestTheReaperRemovesALandedIdleWorktreeAndKeepsTheRest drives the whole
// sweep through the real daemon's Resource Manager against the scripted git:
// a worktree whose branch is already on main is removed and its branch
// deleted, while an unlanded worktree and an open workspace's checkout are
// left alone.
func TestTheReaperRemovesALandedIdleWorktreeAndKeepsTheRest(t *testing.T) {
	t.Parallel()
	// Arrange.
	d := newDaemon(t, harness.Opts{ExtraEnv: reaperEnv, DurableState: true})
	repo := harness.NewRepo(t)
	// THE OPEN WORKSPACE FIRST, before any other tree exists to be swept
	// half set up.
	open := registeredBeforeAnySweepSeesItIdle(t, d, repo)
	landed := repo.AddWorktree("landed")
	unlanded := repo.AddWorktree("unlanded")
	repo.CommitIn(unlanded, "work.txt", "unlanded work\n")
	idleSince := time.Now().Add(-72 * time.Hour)
	for _, dir := range []string{landed, unlanded, open} {
		repo.IdleWorktree(dir, idleSince)
	}

	// Act.
	removal := d.AwaitLogRecord(d.ResourcesRunLogPath(), "the landed worktree's removal", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.worktreereap.remove" && r.Level == "info" && r.Context["worktree"] == landed
	})
	d.AwaitLogRecord(d.ResourcesRunLogPath(), "the landed branch's deletion", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.worktreereap.branch" && r.Context["branch"] == "landed"
	})
	// THE SUMMARY NAMES WHY EACH OTHER TREE WAS KEPT, so a tree kept by a
	// failure (which the warning sweep would also catch) cannot pass as one
	// kept by its gate.
	d.AwaitLogRecord(d.ResourcesRunLogPath(), "a sweep that kept the unlanded and the open trees by their gates", func(r harness.LogRecord) bool {
		kept, _ := r.Context["kept"].(map[string]any)
		return r.Operation == "daemon.worktreereap.sweep" && r.Message == "the sweep finished" &&
			kept["unlanded"] == float64(1) && keptOpenWorkspaces(kept) >= 1
	})

	// Assert.
	if removal.Context["branch"] != "landed" || removal.Context["why"] == nil {
		t.Fatalf("removal record = %v, want the branch and why", removal.Context)
	}
	if _, err := os.Stat(landed); !os.IsNotExist(err) {
		t.Fatalf("the landed worktree %s is still on disk (%v)", landed, err)
	}
	if repo.HasWorktree(landed) || repo.HasBranch("landed") {
		t.Fatalf("the landed worktree's registration or branch survived: worktrees %v, branches %v", repo.Worktrees(), repo.Branches())
	}
	if !repo.HasWorktree(unlanded) || !repo.HasBranch("unlanded") {
		t.Fatalf("the unlanded worktree was touched: worktrees %v, branches %v", repo.Worktrees(), repo.Branches())
	}
	if !repo.HasWorktree(open) || !repo.HasBranch("open") {
		t.Fatalf("the open workspace's checkout was touched: worktrees %v, branches %v", repo.Worktrees(), repo.Branches())
	}
}

// registeredBeforeAnySweepSeesItIdle adds the open workspace's worktree,
// registers it, and waits for a sweep that counted it as an open workspace,
// answering its directory. Only then may a test idle it, and a test calls it
// before it adds any other tree, so the awaited sweeps see none half set up.
//
// A SWEEP SNAPSHOTS THE REGISTRY BEFORE IT READS THE WORKTREES (reaper.go),
// so a sweep already running when the workspace registered judges the tree as
// unregistered, and reaps it if the test has idled it by the time the sweep
// reads it (2026-10-22, twice: registering before idling did not close that
// window). Sweeps run one at a time, so once a sweep has counted the
// workspace, every later sweep's snapshot holds it.
func registeredBeforeAnySweepSeesItIdle(t *testing.T, d *harness.Daemon, repo *harness.Repo) string {
	t.Helper()
	open := repo.AddWorktree("open")
	harness.Register(t, d, open)
	d.AwaitLogRecord(d.ResourcesRunLogPath(), "a sweep that counted the registered open workspace", func(r harness.LogRecord) bool {
		kept, _ := r.Context["kept"].(map[string]any)
		return r.Operation == "daemon.worktreereap.sweep" && r.Message == "the sweep finished" && keptOpenWorkspaces(kept) >= 1
	})
	return open
}

// keptOpenWorkspaces is how many open workspaces' trees a sweep kept by their
// gate. THE REPOSITORY'S MERGE QUEUE LEAD HOLDS AN OPEN WORKSPACE'S TREE TOO
// (the daemon cuts it once the lead is registered, at a time no test sees), so
// a test asserts that the open workspace it registered was counted, never
// the exact count.
func keptOpenWorkspaces(kept map[string]any) float64 {
	n, _ := kept["open_workspace"].(float64)
	return n
}
