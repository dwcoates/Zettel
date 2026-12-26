//go:build integration

package integration

import (
	"os"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect"

	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/grantedclock"
	"zettel/daemon/integration/harness"
)

// TestTheReaperRemovesALandedIdleWorktreeAndKeepsTheRest drives the whole
// sweep through the real daemon's Resource Manager against the scripted git:
// a worktree whose branch is already on main is removed and its branch
// deleted, while an unlanded worktree and an open workspace's checkout are
// left alone.
//
// THE SWEEP IS ASKED FOR ONCE EVERYTHING STANDS, so none ever sees a tree half
// set up or a workspace not yet registered. The Resource Manager's own
// schedule is running by then, with its first sweep minutes away; its record
// says so. The Resource Manager reads the daemon's records from the state
// root's database, so the daemon starts on durable state.
func TestTheReaperRemovesALandedIdleWorktreeAndKeepsTheRest(t *testing.T) {
	t.Parallel()
	// Arrange.
	d := newDaemon(t, harness.Opts{DurableState: true})
	repo := harness.NewRepo(t)
	open := repo.AddWorktree("open")
	harness.Register(t, d, open)
	landed := repo.AddWorktree("landed")
	unlanded := repo.AddWorktree("unlanded")
	repo.CommitIn(unlanded, "work.txt", "unlanded work\n")
	idleSince := time.Now().Add(-72 * time.Hour)
	for _, dir := range []string{landed, unlanded, open} {
		repo.IdleWorktree(dir, idleSince)
	}
	d.AwaitLogRecord(d.ResourcesRunLogPath(), "the reaper's schedule", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.worktreereap.run" && r.Message == "the landed-worktree reaper is scheduled"
	})

	// Act.
	swept := reapWorktrees(t, d)

	// Assert.
	if !slices.ContainsFunc(swept.GetRemoved(), func(r *zettelv1.ReapWorktreesRemoval) bool {
		return r.GetPath() == landed && r.GetReason() == zettelv1.ReapWorktreesReason_REAP_WORKTREES_REASON_LANDED
	}) || swept.GetFailures() != 0 {
		t.Fatalf("the sweep = %v, want %s removed as landed and no step failed", swept, landed)
	}
	// THE ANSWER NAMES WHY EACH OTHER TREE WAS KEPT, so a tree kept by a
	// failure cannot pass as one kept by its gate. THE REPOSITORY'S MERGE QUEUE
	// LEAD HOLDS AN OPEN WORKSPACE'S TREE TOO (the daemon cuts it once the lead
	// is registered, at a time no test sees), so the open workspaces' count is
	// never exact.
	kept := map[zettelv1.ReapWorktreesKeepReason]uint32{}
	for _, k := range swept.GetKept() {
		kept[k.GetReason()] = k.GetCount()
	}
	if kept[zettelv1.ReapWorktreesKeepReason_REAP_WORKTREES_KEEP_REASON_UNLANDED] != 1 ||
		kept[zettelv1.ReapWorktreesKeepReason_REAP_WORKTREES_KEEP_REASON_OPEN_WORKSPACE] < 1 {
		t.Fatalf("the sweep kept %v, want the unlanded and the open trees kept by their gates", swept.GetKept())
	}
	removal := d.AwaitLogRecord(d.ResourcesRunLogPath(), "the landed worktree's removal", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.worktreereap.remove" && r.Level == "info" && r.Context["worktree"] == landed
	})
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

// reapWorktrees asks d's daemon for a sweep now and answers its report.
func reapWorktrees(t *testing.T, d *harness.Daemon) *zettelv1.ReapWorktreesSuccess {
	t.Helper()
	ctx, cancel := grantedclock.WithBound(d.Ctx(), harness.DefaultTimeout)
	defer cancel()
	resp, err := d.Client().ReapWorktrees(ctx, connect.NewRequest(&zettelv1.ReapWorktreesRequest{}))
	if err != nil {
		t.Fatalf("ReapWorktrees: %v", err)
	}
	if resp.Msg.GetSuccess() == nil {
		t.Fatalf("ReapWorktrees = %v, want a sweep's report", resp.Msg)
	}
	return resp.Msg.GetSuccess()
}
