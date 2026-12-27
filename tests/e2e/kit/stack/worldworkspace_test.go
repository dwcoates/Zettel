package stack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zettel/daemon/integration/harness"
	workspacev1 "zettel/proto/workspace/v1"
)

// theHelpersWorld is the one World this file's cases share, on a real daemon
// with the daemon suite's fake shim: what they are about is this package's
// helpers over a daemon, never a store, a sidecar or a real shim, so both
// services stand in as processes that never exit.
var theHelpersWorld sharedWorld

func helpersWorld(t testing.TB) *World {
	t.Helper()
	return theHelpersWorld.viewFor(t, func() *World {
		return &World{
			Daemon:  harness.StartDaemon(harness.Suite(), harness.Opts{}),
			Store:   &Store{exit: runningProcess()},
			Sidecar: &Sidecar{exit: runningProcess()},
		}
	})
}

func TestTheSharedWorldGivesEachTestItsOwnViewOfOneDaemon(t *testing.T) {
	// Arrange
	pids := make([]int, 2)
	dirs := make([]string, 2)

	// Act
	for i := range pids {
		t.Run("a test", func(t *testing.T) {
			w := helpersWorld(t)
			if !w.IsView() {
				t.Errorf("the shared World's daemon is not a view")
			}
			pids[i], dirs[i] = w.PID(), w.NewWorkspace(t).GetDir()
		})
	}

	// Assert
	if pids[0] != pids[1] {
		t.Errorf("the two tests reached daemons %d and %d, want the one shared process", pids[0], pids[1])
	}
	if dirs[0] == dirs[1] {
		t.Errorf("the two tests shared workspace %s, want one fresh workspace each", dirs[0])
	}
}

func TestNewRepoWorkspaceRegistersTheRepositoryItMinted(t *testing.T) {
	// Arrange
	w := helpersWorld(t)

	// Act
	repo, ws := w.NewRepoWorkspace(t)

	// Assert
	if ws.GetId() == "" {
		t.Errorf("workspace = %v, want a daemon-minted id", ws)
	}
	if _, err := os.Stat(filepath.Join(repo.Dir, ".git")); err != nil {
		t.Errorf("repository %s has no .git marker: %v", repo.Dir, err)
	}
	got, gotErr := filepath.EvalSymlinks(ws.GetDir())
	want, wantErr := filepath.EvalSymlinks(repo.Dir)
	if gotErr != nil || wantErr != nil {
		t.Fatalf("resolve the workspace's and the repository's directories: %v, %v", gotErr, wantErr)
	}
	if !strings.HasPrefix(got, want+"-") {
		t.Errorf("workspace dir = %s, want a linked worktree of the minted repository %s", ws.GetDir(), repo.Dir)
	}
}

func TestNewWorkspaceMintsAFreshWorkspaceEachTime(t *testing.T) {
	// Arrange
	w := helpersWorld(t)

	// Act
	first, second := w.NewWorkspace(t), w.NewWorkspace(t)

	// Assert
	if first.GetId() == second.GetId() || first.GetDir() == second.GetDir() {
		t.Fatalf("workspaces %v and %v, want two distinct ones", first, second)
	}
}

func TestRequireOpenOpensARegisteredWorkspace(t *testing.T) {
	// Arrange
	w := helpersWorld(t)
	ws := w.NewWorkspace(t)

	// Act
	w.RequireOpen(t, ws)

	// Assert: the daemon opened this workspace.
	w.AwaitWorkspaceLogRecord(ws.GetDir(), "the workspace opened", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.workspace.open" && r.Message == "opened the workspace"
	})
}

func TestRequireOpenFailsTheTestForAWorkspaceTheDaemonDoesNotKnow(t *testing.T) {
	// Arrange
	w := helpersWorld(t)
	r := harness.NewRecordingTB(t, "TestOpener")
	unknown := &workspacev1.WorkspaceRef{Id: "0000000000000000", Dir: t.TempDir()}

	// Act
	completed := harness.Within(func() { w.RequireOpen(r, unknown) })

	// Assert
	if completed || !strings.Contains(r.Failures(), "OpenWorkspace(0000000000000000)") {
		t.Fatalf("completed=%v failures=%q, want the open refused and the test failed", completed, r.Failures())
	}
}
