package merge

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zettel/daemon/internal/handovercheck"
)

// aDeadChecksWork makes the work directory a daemon killed in a handover check
// of KEY left, with a file in it.
func aDeadChecksWork(t *testing.T, h *harness, key string) string {
	t.Helper()
	work := handoverWorkPath(h.stateDir, key, "dead")
	if err := os.MkdirAll(filepath.Join(work, "gotmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	return work
}

// unremovable makes a directory under DIR whose entry cannot be removed until
// the test ends.
func unremovable(t *testing.T, dir string) {
	stuck := filepath.Join(dir, "stuck")
	if err := os.MkdirAll(filepath.Join(stuck, "file"), 0o755); err != nil {
		t.Error(err)
	}
	if err := os.Chmod(stuck, 0o500); err != nil {
		t.Error(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stuck, 0o755) })
}

// checkOf runs the handover check of the lease "lease" to its end.
func checkOf(h *harness) (handovercheck.Verdict, error) {
	log := h.o.log(context.Background(), theWorkspace)
	return h.o.runHandoverCheck(context.Background(), log, "lease", h.sourceD, "thetip", HandoverLogPath(h.stateDir, "lease", "thehead"))
}

// TestAHandoverCheckStartsInADirectoryOfItsOwn covers the check of a head
// whose earlier check a dead daemon left half done: that one's directory goes,
// and nothing of it is used.
func TestAHandoverCheckStartsInADirectoryOfItsOwn(t *testing.T) {
	// Arrange
	h := newHarness(t)
	dead := aDeadChecksWork(t, h, "lease")
	another := aDeadChecksWork(t, h, "other")
	var found []os.DirEntry
	var readErr error
	h.handover.during = func(_ context.Context, req handovercheck.Request) { found, readErr = os.ReadDir(req.WorkDir) }

	// Act
	_, err := checkOf(h)

	// Assert
	if err != nil || readErr != nil || len(found) != 0 {
		t.Fatalf("the check began with %v (%v), %v; want an empty directory", found, readErr, err)
	}
	if work := h.handover.asked()[0].WorkDir; work == dead {
		t.Fatalf("the check worked in %s, the dead check's directory", work)
	}
	if _, err := os.Stat(dead); !os.IsNotExist(err) {
		t.Errorf("the dead check's directory still stands: %v", err)
	}
	if _, err := os.Stat(another); err != nil {
		t.Errorf("another merge's directory is gone: %v", err)
	}
}

// TestADeadChecksDirectoryThatWillNotGoStopsNoCheck covers a dead daemon's
// build still writing: its directory is recorded and left, and the check runs.
func TestADeadChecksDirectoryThatWillNotGoStopsNoCheck(t *testing.T) {
	// Arrange
	h := newHarness(t)
	dead := aDeadChecksWork(t, h, "lease")
	unremovable(t, dead)

	// Act
	_, err := checkOf(h)

	// Assert
	if err != nil || len(h.handover.asked()) != 1 {
		t.Fatalf("runHandoverCheck = %v after %d checks, want the check run", err, len(h.handover.asked()))
	}
	records := h.recordsFor("error", opHandoverCheck, "could not remove the work directory of a dead handover check")
	if len(records) != 1 || records[0].Context["work_dir"] != dead || records[0].Context["error"] == nil {
		t.Fatalf("records = %+v, want the directory and why at ERROR", h.logs.Records())
	}
}

// TestASweepLeavesACheckThatGoesOn covers a check of the same key in another
// daemon: its directory is its own until it ends.
func TestASweepLeavesACheckThatGoesOn(t *testing.T) {
	// Arrange
	h := newHarness(t)
	going, err := newHandoverWork(h.stateDir, "lease")
	if err != nil {
		t.Fatal(err)
	}

	// Act
	_, err = checkOf(h)

	// Assert
	if err != nil {
		t.Fatalf("runHandoverCheck: %v", err)
	}
	if _, err := os.Stat(going.dir); err != nil {
		t.Errorf("the directory of the check that goes on is gone: %v", err)
	}
	if got := len(h.recordsFor("info", opHandoverCheck, "left the work directory of a handover check that goes on in another daemon")); got != 1 {
		t.Errorf("%d records of the check left alone, want one", got)
	}
	if err := going.remove(); err != nil {
		t.Errorf("the check that went on could not remove its directory: %v", err)
	}
}

// TestADirectoryWhoseLockCannotBeReadIsLeft covers a sweep that cannot tell
// whether a check goes on: it never reads that as a dead one.
func TestADirectoryWhoseLockCannotBeReadIsLeft(t *testing.T) {
	// Arrange: a directory stands where the lock's file goes.
	h := newHarness(t)
	work := aDeadChecksWork(t, h, "lease")
	if err := os.Mkdir(handoverWorkLock(work), 0o755); err != nil {
		t.Fatal(err)
	}

	// Act
	h.o.sweepHandoverWork(h.o.log(context.Background(), theWorkspace), "lease")

	// Assert
	if _, err := os.Stat(work); err != nil {
		t.Errorf("the directory is gone: %v", err)
	}
	records := h.recordsFor("error", opHandoverCheck, "could not tell whether a handover check still uses its work directory")
	if len(records) != 1 || records[0].Context["work_dir"] != work || records[0].Context["error"] == nil {
		t.Fatalf("records = %+v, want the directory and why at ERROR", h.logs.Records())
	}
}

// TestAnEndedCheckLeavesNoFileOfItsWork covers the directory and its lock's
// file both, and a sweep that listed the directory before the check ended: it
// leaves no file either, and claims no removal.
func TestAnEndedCheckLeavesNoFileOfItsWork(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	_, err := checkOf(h)
	sweepOneHandoverWork(h.o.log(context.Background(), theWorkspace), "lease", h.handover.asked()[0].WorkDir)

	// Assert
	if err != nil {
		t.Fatalf("runHandoverCheck: %v", err)
	}
	if got := len(h.recordsFor("info", opHandoverCheck, "removed the work directory of a handover check that no longer runs")); got != 0 {
		t.Errorf("%d records of a removal, want none", got)
	}
	if errs := recordsAtLevel(h, "error"); len(errs) != 0 {
		t.Errorf("errors = %+v, want none", errs)
	}
	entries, err := os.ReadDir(LogsDir(h.stateDir))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Base(HandoverLogPath(h.stateDir, "lease", "thehead")); len(entries) != 1 || entries[0].Name() != want {
		t.Fatalf("the queue's logs hold %v, want the check's log %s alone", entries, want)
	}
}

// TestACheckWithNowhereToWorkIsItsOwnFailure covers a logs directory that
// cannot be made.
func TestACheckWithNowhereToWorkIsItsOwnFailure(t *testing.T) {
	// Arrange
	h := newHarness(t)
	if err := os.WriteFile(LogsDir(h.stateDir), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := checkOf(h)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "lock its work directory") || len(h.handover.asked()) != 0 {
		t.Fatalf("runHandoverCheck = %v after %d checks, want it refused before the check", err, len(h.handover.asked()))
	}
}

func TestAHandoverChecksWorkNeverPutsAVanishedStateRootBack(t *testing.T) {
	// Arrange: a state root that is gone.
	root := filepath.Join(t.TempDir(), "root")

	// Act.
	_, err := newHandoverWork(root, "k")

	// Assert.
	if _, statErr := os.Stat(root); !errors.Is(err, fs.ErrNotExist) || !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("err = %v and the root %v, want a not-exist error and no root", err, statErr)
	}
}
