package workspace

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/recordlock"
	"zettel/daemon/internal/state/workspacestate"
)

// makeDirGate makes the directory of WS's gate, as its holder does, and answers
// it.
func (f *fixture) makeDirGate(t *testing.T, ws ids.WorkspaceID) string {
	t.Helper()
	gate := f.verbs.(*verbs).dirGatePath(ws)
	if err := os.MkdirAll(gate, 0o755); err != nil {
		t.Fatal(err)
	}
	return gate
}

// holdDirGateElsewhere takes the kernel lock of WS's directory gate as another
// daemon does, past this daemon's own mutex, and answers its release.
func (f *fixture) holdDirGateElsewhere(t *testing.T, ws ids.WorkspaceID) func() {
	t.Helper()
	release, err := recordlock.HoldDirectory(context.Background(), f.makeDirGate(t, ws), func() {
		t.Error("the directory gate was already held")
	})
	if err != nil {
		t.Fatalf("hold the directory gate as another daemon: %v", err)
	}
	return release
}

// dirGateFree answers whether another daemon could take WS's directory gate
// now. It only asks: a wait begun and left would take the gate later, from
// whoever is asked about next.
func (f *fixture) dirGateFree(ws ids.WorkspaceID) (bool, error) {
	gate, err := os.Open(f.verbs.(*verbs).dirGatePath(ws))
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	defer gate.Close()
	err = syscall.Flock(int(gate.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return false, nil
	}
	return err == nil, err
}

// directoryGateUsers are the steps that act on a workspace's directory, each
// run on the workspace "w1" its arrange registers. acted answers whether the
// step went past the gate.
func directoryGateUsers() []struct {
	name    string
	arrange func(t *testing.T, f *fixture) workspacestate.Workspace
	run     func(ctx context.Context, f *fixture, ws workspacestate.Workspace) error
	acted   func(f *fixture) bool
} {
	return []struct {
		name    string
		arrange func(t *testing.T, f *fixture) workspacestate.Workspace
		run     func(ctx context.Context, f *fixture, ws workspacestate.Workspace) error
		acted   func(f *fixture) bool
	}{
		{
			name: "an open",
			arrange: func(t *testing.T, f *fixture) workspacestate.Workspace {
				return finishedWorkspace(t, f, "w1", finishedAt)
			},
			run: func(ctx context.Context, f *fixture, _ workspacestate.Workspace) error {
				return f.verbs.Open(ctx, "w1", nil)
			},
			acted: func(f *fixture) bool { return !f.db.workspaces["w1"].Finished },
		},
		{
			name: "a registration of a finished workspace's directory",
			arrange: func(t *testing.T, f *fixture) workspacestate.Workspace {
				ws := f.workspace("w1", worktreeDir(t))
				ws.Finished = true
				ws.Finish = &workspacestate.Finish{At: finishedAt, By: workspacestate.FinishByUser, Outcome: workspacestate.OutcomeDelivered}
				f.db.with(ws)
				return ws
			},
			run: func(ctx context.Context, f *fixture, ws workspacestate.Workspace) error {
				_, err := f.verbs.Register(ctx, ws.Dir, workspacestate.RegisterFacts{})
				return err
			},
			acted: func(f *fixture) bool { return !f.db.workspaces["w1"].Finished },
		},
		{
			name: "a missing directory's settle",
			arrange: func(t *testing.T, f *fixture) workspacestate.Workspace {
				ws := goneWorkspace(t, f)
				withBranch(f, ws)
				return ws
			},
			run: func(ctx context.Context, f *fixture, ws workspacestate.Workspace) error {
				_, err := f.verbs.SettleMissingDirectory(ctx, testMissingDirOp, ws, errGone)
				return err
			},
			acted: func(f *fixture) bool { return len(f.git.restored) != 0 },
		},
		{
			name: "a retire",
			arrange: func(t *testing.T, f *fixture) workspacestate.Workspace {
				return finishedWorkspace(t, f, "w1", finishedAt)
			},
			run: func(ctx context.Context, f *fixture, ws workspacestate.Workspace) error {
				_, err := f.verbs.(*verbs).retireTree(ctx, f.log.logger, "retire", ws, filepath.Dir(ws.Dir), finishedAt, dlog.Context{})
				return err
			},
			acted: func(f *fixture) bool { return len(f.fleet.stopped)+len(f.git.removedClean) != 0 },
		},
		{
			name: "a purge",
			arrange: func(t *testing.T, f *fixture) workspacestate.Workspace {
				return finishedWorkspace(t, f, "w1", finishedAt)
			},
			run: func(ctx context.Context, f *fixture, ws workspacestate.Workspace) error {
				return f.verbs.(*verbs).purge(ctx, f.log.logger, ws)
			},
			acted: func(f *fixture) bool {
				return f.db.workspaces["w1"].PurgeOwedAt != nil || len(f.fleet.stopped)+len(f.db.forgotten) != 0
			},
		},
		{
			name:    "a creation's undo",
			arrange: func(t *testing.T, f *fixture) workspacestate.Workspace { return f.workspace("w1", t.TempDir()) },
			run: func(ctx context.Context, f *fixture, _ workspacestate.Workspace) error {
				return f.verbs.UndoCreation(ctx, "w1")
			},
			acted: func(f *fixture) bool { return len(f.fleet.stopped)+len(f.git.nuked) != 0 },
		},
		{
			name:    "an intake's retirement",
			arrange: intakeWorkspace,
			run: func(ctx context.Context, f *fixture, _ workspacestate.Workspace) error {
				return f.verbs.(*verbs).retireIntake(ctx, "w1")
			},
			acted: func(f *fixture) bool { return len(f.db.closures["w1"])+len(f.git.nuked) != 0 },
		},
		{
			name:    "a finish",
			arrange: func(t *testing.T, f *fixture) workspacestate.Workspace { return f.workspace("w1", t.TempDir()) },
			run: func(ctx context.Context, f *fixture, _ workspacestate.Workspace) error {
				return f.verbs.Finish(ctx, "w1", workspacestate.FinishByUser, workspacestate.OutcomeAbandoned, workspacestate.ChildrenHold)
			},
			acted: func(f *fixture) bool { return len(f.fleet.stopped)+len(f.db.closures["w1"]) != 0 },
		},
		{
			name: "a rename's owed move",
			arrange: func(t *testing.T, f *fixture) workspacestate.Workspace {
				ws := f.workspace("w1", renameWorktree(t))
				if err := f.db.Rename(context.Background(), "w1", "moved", &workspacestate.MoveTarget{Branch: "moved", Dir: ws.Dir + "-moved"}); err != nil {
					t.Fatalf("Rename: %v", err)
				}
				return ws
			},
			run: func(ctx context.Context, f *fixture, _ workspacestate.Workspace) error {
				return f.verbs.(*verbs).applyOwedMove(ctx, "w1")
			},
			acted: func(f *fixture) bool { return len(f.db.owedMoves) == 0 || f.db.owedMoves["w1"].Moving },
		},
	}
}

// TestEveryDirectoryStepWaitsForAnotherDaemonsGate covers the gate across two
// daemons on one state root: no step goes past it while another daemon holds
// it, and a step whose caller gives up waiting has changed nothing.
func TestEveryDirectoryStepWaitsForAnotherDaemonsGate(t *testing.T) {
	for _, tt := range directoryGateUsers() {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the caller has given up already, so the step's wait
			// ends the moment it begins.
			f := newFixture(t)
			ws := tt.arrange(t, f)
			defer f.holdDirGateElsewhere(t, "w1")()
			gaveUp := errors.New("the caller gave up")
			ctx, giveUp := context.WithCancelCause(context.Background())
			giveUp(gaveUp)

			// Act.
			err := tt.run(ctx, f, ws)
			awaitTreeRemovals(f)

			// Assert.
			if !errors.Is(err, gaveUp) {
				t.Fatalf("the step answered %v, want the end of its wait for the gate", err)
			}
			if tt.acted(f) {
				t.Fatal("the step acted while another daemon held the workspace's directory gate")
			}
			if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Message: "the wait for the workspace's directory gate ended with its caller"}); !ok {
				t.Fatalf("records = %+v, want the end of the wait at info", f.log.logger.Records())
			}
			if !f.verbs.(*verbs).dirGates.For("w1").TryLock() {
				t.Fatal("the step kept this daemon's half of the gate")
			}
		})
	}
}

// TestEveryDirectoryStepIsRefusedWithoutAGate covers a gate that cannot be
// made, on a state root that is gone: the step fails with nothing changed, and
// the root is not put back.
func TestEveryDirectoryStepIsRefusedWithoutAGate(t *testing.T) {
	for _, tt := range directoryGateUsers() {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			ws := tt.arrange(t, f)
			if err := os.RemoveAll(f.stateDir); err != nil {
				t.Fatal(err)
			}

			// Act.
			err := tt.run(context.Background(), f, ws)
			awaitTreeRemovals(f)

			// Assert.
			if !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("the step answered %v, want the gate's failure", err)
			}
			if tt.acted(f) {
				t.Fatal("the step acted without the workspace's directory gate")
			}
			r, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelError, Message: "could not make the directory the workspaces' directory gates are kept in"})
			if !ok || r.Context["gate"] != f.verbs.(*verbs).dirGatePath("w1") || r.Context["cause"] == nil {
				t.Fatalf("record = %+v (%v), want the failure at error with the gate and its cause", r, ok)
			}
			if _, err := os.Stat(f.stateDir); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("stat the state root = %v, want it left gone", err)
			}
		})
	}
}

func TestADirectoryGateIsHandedOverWhenAnotherDaemonLetsGo(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	v := f.verbs.(*verbs)
	letGo := f.holdDirGateElsewhere(t, "w1")
	type hold struct {
		release func()
		err     error
	}
	held := make(chan hold, 1)
	waiting, answered := context.WithCancel(t.Context())

	// Act: the other daemon lets go once this one is waiting.
	go func() {
		release, err := v.holdDirGate(context.Background(), f.log.logger, opOpen, "w1")
		held <- hold{release, err}
		answered()
	}()
	_, waitErr := f.log.logger.Await(waiting, dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opOpen, Message: "another daemon is restoring or removing the workspace's directory; waiting for it to end"})
	letGo()
	got := <-held

	// Assert.
	if waitErr != nil || got.err != nil {
		t.Fatalf("holdDirGate = %v with its wait recorded %v, want the gate after a wait", got.err, waitErr)
	}
	if free, err := f.dirGateFree("w1"); free || err != nil {
		t.Fatalf("another daemon could take the gate = %v, %v; want it held", free, err)
	}
	got.release()
	if free, err := f.dirGateFree("w1"); !free || err != nil {
		t.Fatalf("another daemon could take the gate = %v, %v; want it given back", free, err)
	}
}

func TestADirectoryGateThatCannotBeOpenedIsAFailure(t *testing.T) {
	// Arrange: a directory no one may open.
	f := newFixture(t)
	gate := f.makeDirGate(t, "w1")
	if err := os.Chmod(gate, 0); err != nil {
		t.Fatal(err)
	}
	v := f.verbs.(*verbs)

	// Act.
	_, err := v.holdDirGate(context.Background(), f.log.logger, opOpen, "w1")

	// Assert.
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("holdDirGate = %v, want the refused open", err)
	}
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opOpen, Message: "could not take the workspace's directory gate"}); !ok {
		t.Fatalf("records = %+v, want the failure at error", f.log.logger.Records())
	}
	if !v.dirGates.For("w1").TryLock() {
		t.Fatal("the failed take kept this daemon's half of the gate")
	}
}

// TestAFinishHoldsItsGateAgainstAnotherDaemonUntilTheTreeIsGone covers the
// handover's case: the finish has freed the workspace, and another daemon may
// not have its directory before the removal has ended.
func TestAFinishHoldsItsGateAgainstAnotherDaemonUntilTheTreeIsGone(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	var finished, free bool
	var freeErr error
	f.git.onRemove = func() {
		finished = f.db.workspaces["w1"].Finished
		free, freeErr = f.dirGateFree("w1")
	}

	// Act.
	err := f.verbs.Finish(context.Background(), "w1", workspacestate.FinishByUser, workspacestate.OutcomeAbandoned, workspacestate.ChildrenHold)
	awaitTreeRemovals(f)

	// Assert.
	if err != nil || !finished {
		t.Fatalf("Finish = %v with the workspace finished %v at the removal, want it finished first", err, finished)
	}
	if free || freeErr != nil {
		t.Fatalf("another daemon could take the gate during the removal = %v, %v; want it held", free, freeErr)
	}
	if free, err := f.dirGateFree("w1"); !free || err != nil {
		t.Fatalf("another daemon could take the gate after the removal = %v, %v; want it free", free, err)
	}
}

func TestAFinishWhoseSessionCannotBeEndedGivesItsGateBack(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.fleet.live["w1"] = true
	f.fleet.stopErr = errFake

	// Act.
	err := f.verbs.Finish(context.Background(), "w1", workspacestate.FinishByUser, workspacestate.OutcomeAbandoned, workspacestate.ChildrenHold)

	// Assert.
	if !errors.Is(err, errFake) {
		t.Fatalf("Finish = %v, want the stop's failure", err)
	}
	if free, err := f.dirGateFree("w1"); !free || err != nil {
		t.Fatalf("another daemon could take the gate = %v, %v; want it given back", free, err)
	}
	if !f.verbs.(*verbs).dirGates.For("w1").TryLock() {
		t.Fatal("the failed finish kept this daemon's half of the gate")
	}
}

func TestAnOpenOfAnUnknownWorkspaceMakesNoGate(t *testing.T) {
	// Arrange.
	f := newFixture(t)

	// Act.
	err := f.verbs.Open(context.Background(), "nobody", nil)

	// Assert.
	asRefusal(t, err, ArmUnknownWorkspace)
	if _, err := os.Stat(f.verbs.(*verbs).dirGatePath("nobody")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stat the gate = %v, want none made", err)
	}
}

// TestADirectoryGateLeavesNothingBehind covers the gate's directory, which goes
// as the gate is given back; one that cannot be removed holds nobody up.
func TestADirectoryGateLeavesNothingBehind(t *testing.T) {
	tests := []struct {
		name string
		// left leaves a file in the held gate, so its directory cannot go.
		left bool
	}{
		{name: "the directory goes with the gate"},
		{name: "a directory that cannot be removed is recorded, and the gate given back", left: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			v := f.verbs.(*verbs)
			release, err := v.HoldDirectory(context.Background(), opFinish, "w1")
			if err != nil {
				t.Fatalf("HoldDirectory: %v", err)
			}
			if tt.left {
				if err := os.WriteFile(filepath.Join(v.dirGatePath("w1"), "left"), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}

			// Act.
			release()

			// Assert.
			_, statErr := os.Stat(v.dirGatePath("w1"))
			if gone := errors.Is(statErr, fs.ErrNotExist); gone == tt.left {
				t.Fatalf("the gate's directory is gone = %v (%v), want %v", gone, statErr, !tt.left)
			}
			if free, err := f.dirGateFree("w1"); !free || err != nil {
				t.Fatalf("another daemon could take the gate = %v, %v; want it free", free, err)
			}
			if !v.dirGates.For("w1").TryLock() {
				t.Fatal("the gate given back kept this daemon's half")
			}
			_, recorded := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opFinish, Message: "gave the workspace's directory gate back, and could not remove its directory"})
			if recorded != tt.left {
				t.Fatalf("records = %+v, want the failure at error: %v", f.log.logger.Records(), tt.left)
			}
		})
	}
}

// TestAWaitForAGateHeldInThisDaemonEndsWithItsCaller covers this daemon's half
// of the gate, which a caller that gave up no longer waits for.
func TestAWaitForAGateHeldInThisDaemonEndsWithItsCaller(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	v := f.verbs.(*verbs)
	release, err := v.HoldDirectory(context.Background(), opFinish, "w1")
	if err != nil {
		t.Fatalf("HoldDirectory: %v", err)
	}
	defer release()
	gaveUp := errors.New("the caller gave up")
	ctx, giveUp := context.WithCancelCause(context.Background())
	giveUp(gaveUp)

	// Act.
	second, err := v.HoldDirectory(ctx, opOpen, "w1")

	// Assert.
	if second != nil || !errors.Is(err, gaveUp) {
		t.Fatalf("HoldDirectory held %v with %v, want the end of its wait", second != nil, err)
	}
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opOpen, Message: "the wait for the workspace's directory gate ended with its caller"}); !ok {
		t.Fatalf("records = %+v, want the end of the wait at info", f.log.logger.Records())
	}
}

// TestARetireReadsItsWorkspaceAgainUnderTheGate covers a workspace that was
// opened between the retire's read of it and its hold of the directory.
func TestARetireReadsItsWorkspaceAgainUnderTheGate(t *testing.T) {
	tests := []struct {
		name string
		// open leaves the row open again, and absent leaves none.
		open, absent bool
		wantErr      bool
		wantLevel    string
		wantRecord   string
	}{
		{name: "opened again meanwhile", open: true, wantLevel: dlog.LevelInfo, wantRecord: "the workspace was opened again before it could be retired; it is kept"},
		{name: "its row cannot be read", absent: true, wantErr: true, wantLevel: dlog.LevelError, wantRecord: "could not read the workspace again under its directory gate; it is kept"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			read := finishedWorkspace(t, f, "w1", finishedAt)
			if tt.open {
				f.workspace("w1", read.Dir)
			}
			if tt.absent {
				delete(f.db.workspaces, "w1")
			}

			// Act.
			retired, err := f.verbs.(*verbs).retireTree(context.Background(), f.log.logger, "retire", read, filepath.Dir(read.Dir), finishedAt, dlog.Context{})

			// Assert.
			if retired || (err != nil) != tt.wantErr {
				t.Fatalf("retireTree = %v, %v; want nothing retired, failed %v", retired, err, tt.wantErr)
			}
			if len(f.fleet.stopped)+len(f.git.removedClean) != 0 || f.db.workspaces["w1"].MergedAt != nil {
				t.Fatalf("stopped %+v, removed %+v; want the workspace left as it is", f.fleet.stopped, f.git.removedClean)
			}
			if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: tt.wantLevel, Operation: "retire", Message: tt.wantRecord}); !ok {
				t.Fatalf("records = %+v, want %q", f.log.logger.Records(), tt.wantRecord)
			}
		})
	}
}
