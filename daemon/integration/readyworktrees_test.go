//go:build integration

package integration

import (
	"os"
	"path/filepath"
	"testing"

	"zettel/daemon/integration/harness"
	zettelv1 "zettel/proto/zettel/v1"

	"connectrpc.com/connect"
)

// TestACreateTakesTheWorktreeTheDaemonMadeAhead pins the wiring only a whole
// daemon has: its boot lets the filler begin, a worktree made in a repository
// wakes it, and the next create takes what it made, through git. A daemon of its
// own, because every other case's makes no worktree ahead.
func TestACreateTakesTheWorktreeTheDaemonMadeAhead(t *testing.T) {
	t.Parallel()
	// Arrange: the worktrees of the repository's two built-in leads, made as it
	// is registered, are what puts it in use. Once both are made nothing but the
	// create under test takes a ready one.
	f := newRegistered(t, harness.Opts{ExtraEnv: []string{"ZETTEL_READY_WORKTREES=1"}})
	home := ""
	for _, kind := range []string{"one_shots", "merge_queue"} {
		lead := f.d.AwaitLogRecord(f.d.RunLogPath(), "the worktree of the lead of "+kind, func(r harness.LogRecord) bool {
			return r.Operation == "daemon.owed_worktrees" && r.Message == "made the worktree a space's lead owed" && r.Context["kind"] == kind
		})
		dir, _ := lead.Context["dir"].(string)
		home = filepath.Join(filepath.Dir(dir), ".zettel-ready")
	}
	f.d.AwaitLogRecord(f.d.RunLogPath(), "a ready worktree nobody has taken", func(r harness.LogRecord) bool {
		id, _ := r.Context["ready_worktree"].(string)
		_, err := os.Stat(filepath.Join(home, id+".ready"))
		return r.Operation == "daemon.ready_worktrees.fill" && r.Message == "made a ready worktree" && err == nil
	})

	// Act
	resp, err := f.d.Client().CreateWorkspace(f.d.Ctx(), connect.NewRequest(&zettelv1.CreateWorkspaceRequest{
		Originator:    &zettelv1.WorkspaceOriginator{Originator: &zettelv1.WorkspaceOriginator_UserOrWorkspace{UserOrWorkspace: &zettelv1.WorkspaceOriginatorUserOrWorkspace{}}},
		Repository:    createRepositoryRef(t, f.d, f.repo),
		Requester:     harness.User(),
		ContextOrigin: harness.Fresh(),
		Form: &zettelv1.CreateWorkspaceRequest_Standard{Standard: &zettelv1.CreateWorkspaceStandard{
			Relationship:  harness.Peer(),
			InitialPrompt: said("take a ready worktree"),
		}},
	}))

	// Assert
	if err != nil || resp.Msg.GetSuccess() == nil {
		t.Fatalf("CreateWorkspace = (%v, %v), want a success", resp, err)
	}
	dir := resp.Msg.GetSuccess().GetWorkspace().GetDir()
	f.d.AwaitLogRecord(f.d.RunLogPath(), "the create's worktree, taken", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.workspace.create" && r.Message == "materialized the worktree" && r.Context["worktree_dir"] == dir && r.Context["origin"] == "taken"
	})
	if !f.repo.HasWorktree(dir) || filepath.Base(filepath.Dir(dir)) == ".zettel-ready" {
		t.Fatalf("worktrees = %v, want the taken one registered at the workspace's own directory %s", f.repo.Worktrees(), dir)
	}
}
