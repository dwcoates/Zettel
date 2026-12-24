package workspace

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/recordlock"
	"zettel/daemon/internal/wsm"
)

// makeDirGate makes the directory kept for WS's gate, as its first holder
// does, and answers it.
func (f *fixture) makeDirGate(t *testing.T, ws ids.WorkspaceID) string {
	t.Helper()
	gate := f.verbs.(*verbs).dirGatePath(ws)
	if err := os.MkdirAll(gate, 0o755); err != nil {
		t.Fatal(err)
	}
	return gate
}

// occupyDirGate leaves a file in the directory kept for WS's gate, so it
// cannot be removed.
func (f *fixture) occupyDirGate(ws ids.WorkspaceID) {
	gate := f.verbs.(*verbs).dirGatePath(ws)
	if err := errors.Join(os.MkdirAll(gate, 0o755), os.WriteFile(filepath.Join(gate, "left"), nil, 0o644)); err != nil {
		panic(err)
	}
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
// now. It never waits: its context has ended.
func (f *fixture) dirGateFree(ws ids.WorkspaceID) (bool, error) {
	ended, end := context.WithCancel(context.Background())
	end()
	release, err := recordlock.HoldDirectory(ended, f.verbs.(*verbs).dirGatePath(ws), func() {})
	if release == nil {
		return false, err
	}
	release()
	return true, nil
}

// directoryGateUsers are the steps that act on a workspace's directory, each
// run on the workspace "w1" its arrange registers. acted answers whether the
// step went past the gate.
func directoryGateUsers() []struct {
	name    string
	arrange func(t *testing.T, f *fixture) wsm.Workspace
	run     func(ctx context.Context, f *fixture, ws wsm.Workspace) error
	acted   func(f *fixture) bool
} {
	return []struct {
		name    string
		arrange func(t *testing.T, f *fixture) wsm.Workspace
		run     func(ctx context.Context, f *fixture, ws wsm.Workspace) error
		acted   func(f *fixture) bool
	}{
		{
			name:    "an open",
			arrange: func(t *testing.T, f *fixture) wsm.Workspace { return finishedWorkspace(t, f, "w1", finishedAt) },
			run:     func(ctx context.Context, f *fixture, _ wsm.Workspace) error { return f.verbs.Open(ctx, "w1", nil) },
			acted:   func(f *fixture) bool { return !f.db.workspaces["w1"].Finished },
		},
		{
			name: "a registration of a finished workspace's directory",
			arrange: func(t *testing.T, f *fixture) wsm.Workspace {
				ws := f.workspace("w1", worktreeDir(t))
				ws.Finished = true
				ws.Finish = &wsm.Finish{At: finishedAt, By: wsm.FinishByUser, Outcome: wsm.OutcomeDelivered}
				f.db.with(ws)
				return ws
			},
			run: func(ctx context.Context, f *fixture, ws wsm.Workspace) error {
				_, err := f.verbs.Register(ctx, ws.Dir, wsm.RegisterFacts{})
				return err
			},
			acted: func(f *fixture) bool { return !f.db.workspaces["w1"].Finished },
		},
		{
			name: "a missing directory's settle",
			arrange: func(t *testing.T, f *fixture) wsm.Workspace {
				ws := goneWorkspace(t, f)
				withBranch(f, ws)
				return ws
			},
			run: func(ctx context.Context, f *fixture, ws wsm.Workspace) error {
				_, err := f.verbs.SettleMissingDirectory(ctx, testMissingDirOp, ws, errGone)
				return err
			},
			acted: func(f *fixture) bool { return len(f.git.restored) != 0 },
		},
		{
			name:    "a retire",
			arrange: func(t *testing.T, f *fixture) wsm.Workspace { return finishedWorkspace(t, f, "w1", finishedAt) },
			run: func(ctx context.Context, f *fixture, ws wsm.Workspace) error {
				return f.verbs.(*verbs).retireTree(ctx, f.log.logger, "retire", ws, filepath.Dir(ws.Dir), finishedAt, dlog.Context{})
			},
			acted: func(f *fixture) bool { return len(f.fleet.stopped)+len(f.git.removedClean) != 0 },
		},
		{
			name:    "a finish",
			arrange: func(t *testing.T, f *fixture) wsm.Workspace { return f.workspace("w1", t.TempDir()) },
			run: func(ctx context.Context, f *fixture, _ wsm.Workspace) error {
				return f.verbs.Finish(ctx, "w1", wsm.FinishByUser, wsm.OutcomeAbandoned, wsm.ChildrenHold)
			},
			acted: func(f *fixture) bool { return len(f.fleet.stopped)+len(f.db.closures["w1"]) != 0 },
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
			r, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelError, Message: "could not make the workspace's directory gate"})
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
	err := f.verbs.Finish(context.Background(), "w1", wsm.FinishByUser, wsm.OutcomeAbandoned, wsm.ChildrenHold)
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
	err := f.verbs.Finish(context.Background(), "w1", wsm.FinishByUser, wsm.OutcomeAbandoned, wsm.ChildrenHold)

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

func TestAPurgeRemovesTheWorkspacesDirectoryGate(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	ws := finishedWorkspace(t, f, "w1", finishedAt)
	gate := f.makeDirGate(t, "w1")

	// Act.
	err := purgeOf(f, ws)

	// Assert.
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if _, err := os.Stat(gate); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stat the gate = %v, want it removed", err)
	}
}
