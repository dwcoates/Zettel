package workspace

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/state/workspacestate/workspacestatetest"
)

// testMissingDirOp is the operation the tests' settlements are recorded under.
const testMissingDirOp = "daemon.test.missing_dir"

// errGone is the stat error a settlement is handed.
var errGone = &fs.PathError{Op: "stat", Path: "/gone", Err: fs.ErrNotExist}

func TestSettleMissingDirectory(t *testing.T) {
	merged := time.Unix(1, 0)
	tests := []struct {
		name         string
		arrange      func(f *fixture, ws workspacestate.Workspace)
		wantRestored bool
		wantMessage  string
		wantRestErr  bool
	}{
		{
			name:         "the branch survives: recreated, left open",
			arrange:      func(f *fixture, ws workspacestate.Workspace) { withBranch(f, ws) },
			wantRestored: true,
			wantMessage:  "the workspace directory was gone; its worktree was recreated from its branch",
		},
		{
			name:        "the branch is gone: closed by the daemon",
			arrange:     func(*fixture, workspacestate.Workspace) {},
			wantMessage: "the workspace directory is gone; the workspace is finished as abandoned",
		},
		{
			name: "the workspace was merged: closed, never recreated",
			arrange: func(f *fixture, ws workspacestate.Workspace) {
				withBranch(f, ws)
				ws.MergedAt = &merged
				f.db.with(ws)
			},
			wantMessage: "the workspace directory is gone; the workspace is finished as abandoned",
		},
		{
			name: "git cannot add the worktree: closed, carrying the restore's error",
			arrange: func(f *fixture, ws workspacestate.Workspace) {
				withBranch(f, ws)
				f.git.restoreErr = errors.New("git exploded")
			},
			wantMessage: "the workspace directory is gone; the workspace is finished as abandoned",
			wantRestErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			ws := goneWorkspace(t, f)
			tt.arrange(f, ws)
			ws = f.db.workspaces["w1"]

			// Act.
			restored, err := f.verbs.SettleMissingDirectory(context.Background(), testMissingDirOp, ws, errGone)

			// Assert.
			if err != nil || restored != tt.wantRestored {
				t.Fatalf("SettleMissingDirectory = (%v, %v), want (%v, nil)", restored, err, tt.wantRestored)
			}
			closures := f.db.closures["w1"]
			if tt.wantRestored && len(closures) != 0 {
				t.Fatalf("closures = %+v, want none for a recreated workspace", closures)
			}
			if !tt.wantRestored && (len(closures) != 1 || closures[0].By != workspacestate.FinishByDaemon || closures[0].Outcome != workspacestate.OutcomeAbandoned) {
				t.Fatalf("closures = %+v, want one abandoned finish by the daemon", closures)
			}
			record, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: testMissingDirOp, Message: tt.wantMessage})
			if !ok {
				t.Fatalf("no INFO record %q under %s: %+v", tt.wantMessage, testMissingDirOp, f.log.logger.Records())
			}
			if record.Context[dlog.KeyWorkspaceID] != "w1" || record.Context[dlog.KeyWorkspaceDir] != ws.Dir || record.Context["error"] != errGone.Error() {
				t.Fatalf("record = %+v, want the workspace, its directory %s and the stat error", record, ws.Dir)
			}
			if _, carried := record.Context["restore_error"]; carried != tt.wantRestErr {
				t.Fatalf("restore_error carried = %v, want %v: %+v", carried, tt.wantRestErr, record.Context)
			}
			if _, warned := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelWarn, Operation: testMissingDirOp}); warned {
				t.Fatalf("the ruled settlement was recorded at WARN: %+v", f.log.logger.Records())
			}
		})
	}
}

// TestSettleMissingDirectoryLeavesAWorkspaceThatOwesANuke pins the guard: a
// workspace whose tree a stopped nuke set aside is neither recreated from the
// branch the nuke has yet to delete nor closed; it is left for the nuke.
func TestSettleMissingDirectoryLeavesAWorkspaceThatOwesANuke(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	ws := goneWorkspace(t, f)
	withBranch(f, ws)
	owed := time.Unix(5, 0)
	ws = f.db.workspaces["w1"]
	ws.PurgeOwedAt = &owed
	f.db.with(ws)

	// Act.
	restored, err := f.verbs.SettleMissingDirectory(context.Background(), testMissingDirOp, ws, errGone)

	// Assert.
	if err != nil || restored {
		t.Fatalf("SettleMissingDirectory = (%v, %v), want (false, nil)", restored, err)
	}
	if closures := f.db.closures["w1"]; len(closures) != 0 {
		t.Fatalf("closures = %+v, want none for a workspace that owes a nuke", closures)
	}
	for _, call := range f.git.gitCalls {
		if strings.HasPrefix(call, "restore ") {
			t.Fatalf("git calls = %v, want no restore", f.git.gitCalls)
		}
	}
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: testMissingDirOp, Message: "the workspace directory is gone because a nuke is under way; it is left for the nuke to finish"}); !ok {
		t.Fatalf("records = %+v, want the owed nuke recorded", f.log.logger.Records())
	}
}

// What another daemon may still hold is neither recreated nor finished: a
// daemon that joined an older one draws the workspaces that one is working in.
func TestSettleMissingDirectoryLeavesWhatAnotherDaemonMayHold(t *testing.T) {
	moving := map[ids.WorkspaceID]workspacestate.OwedMove{"w1": {Workspace: "w1", Moving: true, To: workspacestate.MoveTarget{Branch: "to", Dir: "/to"}}}
	tests := []struct {
		name    string
		arrange func(f *fixture)
		level   string
		message string
	}{
		{name: "an older daemon serves it", arrange: func(f *fixture) { f.fleet.elders = map[ids.WorkspaceID]ids.InstanceID{"w1": "elder"} },
			level: dlog.LevelInfo, message: "the workspace directory is gone and another daemon still serves the workspace; it is left to that daemon"},
		{name: "a rename is moving it", arrange: func(f *fixture) { f.db.owedMoves = moving },
			level: dlog.LevelInfo, message: "the workspace directory is gone because a rename is moving it; it is left for the move to end"},
		{name: "whether a rename is moving it cannot be read", arrange: func(f *fixture) { f.db.owedMoveErr = errors.New("database locked") },
			level: dlog.LevelError, message: "could not tell whether another daemon holds the workspace whose directory is gone; it is left as it is"},
		{name: "who serves it cannot be read", arrange: func(f *fixture) { f.fleet.elderErr = errors.New("no life lock") },
			level: dlog.LevelError, message: "could not tell whether another daemon holds the workspace whose directory is gone; it is left as it is"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			ws := goneWorkspace(t, f)
			withBranch(f, ws)
			tt.arrange(f)

			// Act.
			restored, err := f.verbs.SettleMissingDirectory(context.Background(), testMissingDirOp, ws, errGone)

			// Assert.
			if err != nil || restored {
				t.Fatalf("SettleMissingDirectory = (%v, %v), want (false, nil)", restored, err)
			}
			wantUntouched(t, f)
			if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: tt.level, Operation: testMissingDirOp, Message: tt.message}); !ok {
				t.Fatalf("records = %+v, want %q", f.log.logger.Records(), tt.message)
			}
		})
	}
}

// wantUntouched fails unless w1 was neither restored nor finished.
func wantUntouched(t *testing.T, f *fixture) {
	t.Helper()
	if closures := f.db.closures["w1"]; len(closures) != 0 {
		t.Fatalf("closures = %+v, want none", closures)
	}
	for _, call := range f.git.gitCalls {
		if strings.HasPrefix(call, "restore ") {
			t.Fatalf("git calls = %v, want no restore", f.git.gitCalls)
		}
	}
}

func TestSettleLeftDirectoriesSettlesWhatWasLeftOnce(t *testing.T) {
	// Arrange: w1's directory is gone while an older daemon serves it.
	f := newFixture(t)
	ws := goneWorkspace(t, f)
	withBranch(f, ws)
	f.fleet.elders = map[ids.WorkspaceID]ids.InstanceID{"w1": "elder"}
	if _, err := f.verbs.SettleMissingDirectory(context.Background(), testMissingDirOp, ws, errGone); err != nil {
		t.Fatalf("SettleMissingDirectory: %v", err)
	}
	wantUntouched(t, f)

	// Act: that daemon ends.
	f.fleet.elders = nil
	f.verbs.SettleLeftDirectories(context.Background())
	settled := len(f.git.gitCalls)
	f.verbs.SettleLeftDirectories(context.Background())

	// Assert.
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opRegister, Message: "the workspace directory was gone; its worktree was recreated from its branch"}); !ok {
		t.Fatalf("records = %+v, want the left directory recreated", f.log.logger.Records())
	}
	if len(f.git.gitCalls) != settled {
		t.Fatalf("git calls = %v, want a second settle to find nothing left", f.git.gitCalls)
	}
}

// A move can end, and the directories left alone be settled after it, while a
// judgement that read the move as under way is still going: the settle finds it.
func TestADirectoryLeftToAMoveThatEndsMeanwhileIsSettledByItsEnd(t *testing.T) {
	// Arrange: the settle after the move begins once the move was read.
	f := newFixture(t)
	ws := goneWorkspace(t, f)
	withBranch(f, ws)
	f.db.owedMoves = map[ids.WorkspaceID]workspacestate.OwedMove{"w1": {Workspace: "w1", Moving: true, To: workspacestate.MoveTarget{Branch: "to", Dir: "/to"}}}
	settled := make(chan struct{})
	f.db.onOwedMoveRead = sync.OnceFunc(func() {
		f.db.owedMoves = nil
		go func() {
			defer close(settled)
			f.verbs.SettleLeftDirectories(context.Background())
		}()
	})

	// Act
	restored, err := f.verbs.SettleMissingDirectory(context.Background(), testMissingDirOp, ws, errGone)
	<-settled

	// Assert
	if err != nil || restored {
		t.Fatalf("SettleMissingDirectory = (%v, %v), want (false, nil) while the move was under way", restored, err)
	}
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opRegister, Message: "the workspace directory was gone; its worktree was recreated from its branch"}); !ok {
		t.Fatalf("records = %+v, want the directory judged again after the move", f.log.logger.Records())
	}
}

func TestSettleLeftDirectoriesGoesOnPastAWorkspaceItCannotRead(t *testing.T) {
	tests := []struct {
		name  string
		err   error
		level string
		want  string
	}{
		{name: "forgotten meanwhile", err: state.ErrNotFound, level: dlog.LevelDebug, want: "a workspace whose gone directory was left alone was forgotten meanwhile"},
		{name: "the read fails", err: errors.New("database locked"), level: dlog.LevelError, want: "could not read a workspace whose gone directory was left alone; the next boot settles it"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			goneWorkspace(t, f)
			f.verbs.(*verbs).leftDirs.add("w1")
			f.db.workspaceErr = tt.err

			// Act.
			f.verbs.SettleLeftDirectories(context.Background())

			// Assert.
			wantUntouched(t, f)
			if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: tt.level, Operation: opRegister, Message: tt.want}); !ok {
				t.Fatalf("records = %+v, want %q", f.log.logger.Records(), tt.want)
			}
		})
	}
}

func TestSettleMissingDirectoryLeavesARepositorysLeadOpen(t *testing.T) {
	// Arrange: the repository's main checkout is gone, its branch with it.
	f := newFixture(t)
	ws := goneWorkspace(t, f)
	ws = f.db.workspaces["w1"]
	ws.Leads = workspacestate.SpaceRepository
	f.db.with(ws)

	// Act.
	restored, err := f.verbs.SettleMissingDirectory(context.Background(), testMissingDirOp, ws, errGone)

	// Assert: never closed, never restored, and said at ERROR.
	if err != nil || restored {
		t.Fatalf("SettleMissingDirectory = (%v, %v), want (false, nil)", restored, err)
	}
	if closures := f.db.closures["w1"]; len(closures) != 0 {
		t.Fatalf("closures = %+v, want none: a repository's lead never closes", closures)
	}
	for _, call := range f.git.gitCalls {
		if strings.HasPrefix(call, "restore ") {
			t.Fatalf("git calls = %v, want no restore", f.git.gitCalls)
		}
	}
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: testMissingDirOp, Message: "the repository's main checkout is gone; its lead stays open until the repository is retired"}); !ok {
		t.Fatalf("records = %+v, want the gone checkout recorded at error", f.log.logger.Records())
	}
}

// TestSettleMissingDirectoryLeavesAWorkspaceThatOwesItsWorktree pins that a
// lead whose worktree is still owed is neither restored nor closed: its
// directory was never made, and its owed create makes it.
func TestSettleMissingDirectoryLeavesAWorkspaceThatOwesItsWorktree(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	ws := goneWorkspace(t, f)
	owed := time.Unix(5, 0)
	ws = f.db.workspaces["w1"]
	ws.WorktreeOwedAt = &owed
	f.db.with(ws)

	// Act.
	restored, err := f.verbs.SettleMissingDirectory(context.Background(), testMissingDirOp, ws, errGone)

	// Assert.
	if err != nil || restored {
		t.Fatalf("SettleMissingDirectory = (%v, %v), want (false, nil)", restored, err)
	}
	if closures := f.db.closures["w1"]; len(closures) != 0 {
		t.Fatalf("closures = %+v, want none for a workspace that owes its worktree", closures)
	}
	for _, call := range f.git.gitCalls {
		if strings.HasPrefix(call, "restore ") {
			t.Fatalf("git calls = %v, want no restore", f.git.gitCalls)
		}
	}
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: testMissingDirOp,
		Message: "the workspace's directory is not made yet because it still owes its worktree; it is left for its owed create"}); !ok {
		t.Fatalf("records = %+v, want the owed worktree recorded", f.log.logger.Records())
	}
}

// TestSettleMissingDirectoryActsOnTheRowReadAfterTheStat pins the re-read: a
// caller's row read before a landing stamped and closed it never sends a
// restore into the removal still holding the branch (deploy
// 2026-11-17T00:29:50).
func TestSettleMissingDirectoryActsOnTheRowReadAfterTheStat(t *testing.T) {
	merged := time.Unix(1, 0)
	tests := []struct {
		name   string
		landed func(ws workspacestate.Workspace) workspacestate.Workspace
	}{
		{name: "merged and closed meanwhile", landed: func(ws workspacestate.Workspace) workspacestate.Workspace {
			ws.MergedAt, ws.Finished = &merged, true
			return ws
		}},
		{name: "closed meanwhile", landed: func(ws workspacestate.Workspace) workspacestate.Workspace {
			ws.Finished = true
			return ws
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			ws := goneWorkspace(t, f)
			withBranch(f, ws)
			stale := f.db.workspaces["w1"]
			f.db.with(tt.landed(stale))

			// Act.
			restored, err := f.verbs.SettleMissingDirectory(context.Background(), testMissingDirOp, stale, errGone)

			// Assert.
			if err != nil || restored {
				t.Fatalf("SettleMissingDirectory = (%v, %v), want (false, nil)", restored, err)
			}
			if closures := f.db.closures["w1"]; len(closures) != 0 {
				t.Fatalf("closures = %+v, want none for a row already closed", closures)
			}
			for _, call := range f.git.gitCalls {
				if strings.HasPrefix(call, "restore ") {
					t.Fatalf("git calls = %v, want no restore", f.git.gitCalls)
				}
			}
			if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: testMissingDirOp, Message: "the workspace directory is gone and the workspace was closed meanwhile; it is left closed"}); !ok {
				t.Fatalf("records = %+v, want the closed row recorded", f.log.logger.Records())
			}
		})
	}
}

func TestSettleMissingDirectorySurfacesAFailedReRead(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	ws := goneWorkspace(t, f)
	withBranch(f, ws)
	f.db.workspaceErr = errors.New("registry down")

	// Act.
	restored, err := f.verbs.SettleMissingDirectory(context.Background(), testMissingDirOp, ws, errGone)

	// Assert.
	if restored || err == nil || !strings.Contains(err.Error(), "registry down") {
		t.Fatalf("SettleMissingDirectory = (%v, %v), want the read's failure", restored, err)
	}
	record, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: testMissingDirOp})
	if !ok || record.Context["cause"] != "registry down" || record.Context[dlog.KeyWorkspaceID] != "w1" {
		t.Fatalf("ERROR record = (%+v, %v), want the read's cause and the workspace", record, ok)
	}
	if closures := f.db.closures["w1"]; len(closures) != 0 {
		t.Fatalf("closures = %+v, want none after a failed read", closures)
	}
	for _, call := range f.git.gitCalls {
		if strings.HasPrefix(call, "restore ") {
			t.Fatalf("git calls = %v, want no restore", f.git.gitCalls)
		}
	}
}

func TestSettleMissingDirectorySurfacesAFailedClose(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	ws := goneWorkspace(t, f)
	f.db.setClosedErr = errors.New("database is locked")

	// Act.
	restored, err := f.verbs.SettleMissingDirectory(context.Background(), testMissingDirOp, ws, errGone)

	// Assert.
	if restored || err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("SettleMissingDirectory = (%v, %v), want the close's failure", restored, err)
	}
	record, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: testMissingDirOp})
	if !ok || record.Context["cause"] != "database is locked" || record.Context[dlog.KeyWorkspaceID] != "w1" {
		t.Fatalf("ERROR record = (%+v, %v), want the close's cause and the workspace", record, ok)
	}
	if _, closedInfo := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: testMissingDirOp}); closedInfo {
		t.Fatalf("a close that was not written was stated at INFO: %+v", f.log.logger.Records())
	}
}

func TestPublishRegistrySettlesAMissingDirectory(t *testing.T) {
	tests := []struct {
		name       string
		branch     bool
		wantClosed bool
	}{
		{name: "a surviving branch recreates the worktree and keeps the row open", branch: true, wantClosed: false},
		{name: "no branch closes the row", branch: false, wantClosed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			ws := goneWorkspace(t, f)
			if tt.branch {
				withBranch(f, ws)
			}

			// Act.
			if err := f.verbs.PublishRegistry(context.Background()); err != nil {
				t.Fatalf("PublishRegistry: %v", err)
			}

			// Assert.
			if got := f.db.closedFlags["w1"]; got != tt.wantClosed {
				t.Fatalf("closed = %v, want %v", got, tt.wantClosed)
			}
			if restored := len(f.git.restored) == 1; restored != tt.branch {
				t.Fatalf("restored = %v, want a restore %v", f.git.restored, tt.branch)
			}
			if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opRegister}); !ok {
				t.Fatalf("the settlement was not recorded at INFO under %s: %+v", opRegister, f.log.logger.Records())
			}
		})
	}
}

func TestSettleMissingDirectoryHoldsTheWorkspacesDirectoryGateAcrossTheRestore(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	ws := goneWorkspace(t, f)
	withBranch(f, ws)
	heldDuringRestore, gate := watchDirGateDuringRestore(f, "w1")

	// Act.
	restored, err := f.verbs.SettleMissingDirectory(context.Background(), testMissingDirOp, ws, errGone)

	// Assert.
	if err != nil || !restored {
		t.Fatalf("SettleMissingDirectory = (%v, %v), want (true, nil)", restored, err)
	}
	if !*heldDuringRestore {
		t.Fatal("the directory gate was free while the settle restored the worktree")
	}
	if !gate.TryLock() {
		t.Fatal("the directory gate stayed held after the settle answered")
	}
}

func TestSettleMissingDirectoryBindsADirectoryRestoredMeanwhile(t *testing.T) {
	// Arrange: an open holding the gate first brought the directory back.
	f := newFixture(t)
	ws := goneWorkspace(t, f)
	withBranch(f, ws)
	if err := os.MkdirAll(ws.Dir, 0o755); err != nil {
		t.Fatalf("make the restored directory: %v", err)
	}

	// Act.
	restored, err := f.verbs.SettleMissingDirectory(context.Background(), testMissingDirOp, ws, errGone)

	// Assert.
	if err != nil || !restored {
		t.Fatalf("SettleMissingDirectory = (%v, %v), want (true, nil)", restored, err)
	}
	if len(f.git.restored) != 0 {
		t.Fatalf("restored = %+v, want no restore into a directory that is there", f.git.restored)
	}
	if got := f.footer.dirs["w1"]; got != ws.Dir {
		t.Fatalf("footer bound dir = %q, want %q", got, ws.Dir)
	}
	if closures := f.db.closures["w1"]; len(closures) != 0 {
		t.Fatalf("closures = %+v, want none", closures)
	}
	want := "the workspace directory was gone and was restored meanwhile; its views are bound"
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: testMissingDirOp, Message: want}); !ok {
		t.Fatalf("no INFO record %q: %+v", want, f.log.logger.Records())
	}
}

func TestSettleMissingDirectorySurfacesAFailedBindOfADirectoryRestoredMeanwhile(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	ws := goneWorkspace(t, f)
	if err := os.MkdirAll(ws.Dir, 0o755); err != nil {
		t.Fatalf("make the restored directory: %v", err)
	}
	f.footer.setDirErr = errors.New("bind exploded")

	// Act.
	restored, err := f.verbs.SettleMissingDirectory(context.Background(), testMissingDirOp, ws, errGone)

	// Assert.
	if restored || err == nil || !strings.Contains(err.Error(), "bind exploded") {
		t.Fatalf("SettleMissingDirectory = (%v, %v), want (false, the bind's error)", restored, err)
	}
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opRegister, Message: "a resolver could not be bound to the workspace's directory"}); !ok {
		t.Fatalf("no ERROR record of the failed bind: %+v", f.log.logger.Records())
	}
	if closures := f.db.closures["w1"]; len(closures) != 0 {
		t.Fatalf("closures = %+v, want none", closures)
	}
}

func TestSettleMissingDirectorySurfacesAFailedNamingOfADirectoryRestoredMeanwhile(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	ws := goneWorkspace(t, f)
	if err := os.MkdirAll(ws.Dir, 0o755); err != nil {
		t.Fatalf("make the restored directory: %v", err)
	}
	f.db.sessionErr = errors.New("session exploded")

	// Act.
	restored, err := f.verbs.SettleMissingDirectory(context.Background(), testMissingDirOp, ws, errGone)

	// Assert.
	if restored || err == nil || !strings.Contains(err.Error(), "session exploded") {
		t.Fatalf("SettleMissingDirectory = (%v, %v), want (false, the naming's error)", restored, err)
	}
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opRegister, Message: "could not read the workspace's account root for its topbar"}); !ok {
		t.Fatalf("no ERROR record of the failed naming: %+v", f.log.logger.Records())
	}
	if closures := f.db.closures["w1"]; len(closures) != 0 {
		t.Fatalf("closures = %+v, want none", closures)
	}
}

func TestSettleMissingDirectorySurfacesAStatThatCannotTell(t *testing.T) {
	// Arrange: the directory's parent cannot be searched, so the stat under
	// the gate answers neither "there" nor "gone".
	f := newFixture(t)
	ws := goneWorkspace(t, f)
	withBranch(f, ws)
	parent := filepath.Dir(ws.Dir)
	if err := os.Chmod(parent, 0); err != nil {
		t.Fatalf("lock the parent: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })

	// Act.
	restored, err := f.verbs.SettleMissingDirectory(context.Background(), testMissingDirOp, ws, errGone)

	// Assert.
	if restored || err == nil {
		t.Fatalf("SettleMissingDirectory = (%v, %v), want (false, the stat's error)", restored, err)
	}
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: testMissingDirOp, Message: "could not tell again whether the workspace directory is gone; it is left as it is"}); !ok {
		t.Fatalf("no ERROR record of the stat: %+v", f.log.logger.Records())
	}
	if len(f.git.restored) != 0 {
		t.Fatalf("restored = %+v, want no restore", f.git.restored)
	}
	if closures := f.db.closures["w1"]; len(closures) != 0 {
		t.Fatalf("closures = %+v, want none", closures)
	}
}

// TestSettleMissingDirectoryCutsASpaceLeadsGoneBranchAgain covers a lead made
// with its space whose worktree and branch both went (the landed-worktree
// reaper once removed them): its branch is cut again at its parent branch's
// tip, as it was first cut, and the lead stays open. A workspace leading no
// space, or the repository's, has nothing to cut again from.
func TestSettleMissingDirectoryCutsASpaceLeadsGoneBranchAgain(t *testing.T) {
	cases := []struct {
		leads   workspacestate.SpaceKind
		wantCut bool
	}{
		{leads: workspacestate.SpaceSubsection, wantCut: true},
		{leads: workspacestate.SpaceOneShots, wantCut: true},
		{leads: workspacestate.SpaceMergeQueue, wantCut: true},
		{leads: workspacestate.LeadsNothing, wantCut: false},
	}
	for _, tc := range cases {
		t.Run(string(tc.leads), func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			ws := goneWorkspace(t, f)
			ws.Leads = tc.leads
			ws.ParentBranch = "master"
			f.db.with(ws)
			f.git.existingBranches = map[string]bool{"master": true}

			// Act.
			restored, err := f.verbs.SettleMissingDirectory(context.Background(), testMissingDirOp, ws, errGone)

			// Assert.
			if err != nil || restored != tc.wantCut {
				t.Fatalf("SettleMissingDirectory = (%v, %v), want (%v, nil)", restored, err, tc.wantCut)
			}
			if !tc.wantCut {
				if len(f.git.created) != 0 || !f.db.closedFlags["w1"] {
					t.Fatalf("created %+v, closed %v; want nothing cut and the row closed", f.git.created, f.db.closedFlags["w1"])
				}
				return
			}
			want := createdWorktree{filepath.Dir(ws.Dir), ws.Branch, "master", ws.Dir}
			if len(f.git.created) != 1 || f.git.created[0] != want || len(f.git.restored) != 0 {
				t.Fatalf("created %+v, restored %+v; want exactly %+v cut", f.git.created, f.git.restored, want)
			}
			if f.db.closedFlags["w1"] {
				t.Fatal("the lead whose worktree was cut again was closed")
			}
			if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opOpen,
				Message: "the workspace's directory was gone; cut its space's lead's branch again at its parent branch's tip"}); !ok {
				t.Fatalf("no INFO %s record of the cut: %+v", opOpen, f.log.logger.Records())
			}
		})
	}
}

// TestPublishRegistrySettlesASpaceLeadsMissingDirectory covers the leads the
// arrangement's members leave out (viewstate.Arrangement.SpaceLeads): an open
// subsection or one-shots lead whose directory is gone is settled by the
// roster's publish, and one that still owes its worktree is left for its
// owed create.
func TestPublishRegistrySettlesASpaceLeadsMissingDirectory(t *testing.T) {
	cases := []struct {
		name    string
		leads   workspacestate.SpaceKind
		owed    bool
		wantCut bool
	}{
		{name: "a subsection's lead is cut again", leads: workspacestate.SpaceSubsection, wantCut: true},
		{name: "the one-shots' lead is cut again", leads: workspacestate.SpaceOneShots, wantCut: true},
		{name: "a lead owing its worktree is left for its owed create", leads: workspacestate.SpaceSubsection, owed: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			ws := goneWorkspace(t, f)
			ws.Leads = tc.leads
			ws.ParentBranch = "master"
			if tc.owed {
				owed := workspacestatetest.LeadWorktreeOwedAt
				ws.WorktreeOwedAt = &owed
			}
			f.db.with(ws)
			f.git.existingBranches = map[string]bool{"master": true}

			// Act.
			if err := f.verbs.PublishRegistry(context.Background()); err != nil {
				t.Fatalf("PublishRegistry: %v", err)
			}

			// Assert.
			if cut := len(f.git.created) == 1; cut != tc.wantCut {
				t.Fatalf("created %+v, want a cut %v", f.git.created, tc.wantCut)
			}
			if f.db.closedFlags["w1"] {
				t.Fatal("the publish closed the space's lead")
			}
		})
	}
}

// TestSettleGoneDirectory covers the publish walk's one settle of a
// workspace's directory: a standing directory may be bound, an owed worktree
// and a closed row are left as they are, and an open row whose directory is
// gone is settled.
func TestSettleGoneDirectory(t *testing.T) {
	cases := []struct {
		name        string
		present     bool
		owed        bool
		closed      bool
		wantPresent bool
		wantClosed  bool
	}{
		{name: "a standing directory may be bound", present: true, wantPresent: true},
		{name: "an owed worktree is left for its owed create", owed: true},
		{name: "a closed row whose directory is gone is left closed", closed: true, wantClosed: true},
		{name: "an open row whose directory is gone is settled", wantClosed: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			ws := goneWorkspace(t, f)
			if tc.present {
				if err := os.MkdirAll(ws.Dir, 0o755); err != nil {
					t.Fatalf("make the directory: %v", err)
				}
			}
			if tc.owed {
				owed := workspacestatetest.LeadWorktreeOwedAt
				ws.WorktreeOwedAt = &owed
			}
			ws.Finished = tc.closed
			f.db.with(ws)
			if tc.closed {
				f.db.closedFlags["w1"] = true
			}

			// Act.
			present, err := f.verbs.(*verbs).settleGoneDirectory(context.Background(), ws)

			// Assert.
			if err != nil || present != tc.wantPresent {
				t.Fatalf("settleGoneDirectory = (%v, %v), want (%v, nil)", present, err, tc.wantPresent)
			}
			if got := f.db.closedFlags["w1"]; got != tc.wantClosed {
				t.Fatalf("closed = %v, want %v", got, tc.wantClosed)
			}
		})
	}
}
