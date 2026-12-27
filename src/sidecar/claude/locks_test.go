package main

// locks_test.go — A SESSION'S START AND END ARE EVENTS. The locks are real
// flocks (support_test.go) and the kernel is fakePaths, so a subject decides
// whether a lock that changed hands is reported, and when.

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"zettel/shim-claude-sidecar/internal/livelock"
)

// lockPath is the lock file of a session's workspace.
func (h *harness) lockPath(session string) string {
	return livelock.Path(h.lockDir, workspaceKeyOf(session))
}

// freeLock leaves a workspace's lock file behind with nobody holding it, as its
// last session did.
func (h *harness) freeLock(t *testing.T, key string) {
	t.Helper()
	h.hold(t, key)
	h.release(t, key)
}

// asksOnly counts what the kernel is asked about the locks from here on.
func (h *harness) asksOnly() *[]string {
	asked := []string{}
	probe := h.sc.lockHeld
	h.sc.lockHeld = func(paths []string) (map[string]bool, map[string]error) {
		asked = append(asked, paths...)
		return probe(paths)
	}
	return &asked
}

func TestASessionThatResumesIsReadOnceItsLockIsReported(t *testing.T) {
	tests := []struct {
		name string
		// left says a lock file is there from the session's last life.
		left bool
	}{
		{name: "its lock file is there", left: true},
		{name: "its claim makes the lock file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, &fakeStore{})
			key := h.closedWorkspace(t, "sess-back")
			reported := h.lockDir
			if tt.left {
				h.freeLock(t, key)
				reported = h.lockPath("sess-back")
			}
			h.inactiveTranscript(t, "sess-back", typed(1))
			h.begin(t)
			requireTaken(t, h.store)

			// Act: no time passes.
			h.hold(t, key)
			h.report(t, reported)
			h.sc.turn()

			// Assert: it is read on that turn, and its end can be reported.
			requireTaken(t, h.store, "line-1")
			h.settle(t)
			if lock := h.lockPath("sess-back"); !h.paths.watching[lock] {
				t.Fatalf("%s is not watched", lock)
			}
		})
	}
}

func TestASessionsEndIsTakenUpOnceItsLockIsReported(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	h.transcript(t, "sess-1", typed(1))
	h.begin(t)

	// Act: no time passes.
	h.release(t, workspaceKeyOf("sess-1"))
	h.report(t, h.lockPath("sess-1"))
	h.settle(t)

	// Assert.
	if _, active := h.sc.active["sess-1"]; active {
		t.Fatal("the session is still active after its lock was let go")
	}
	if _, draining := h.sc.draining["sess-1"]; !draining {
		t.Fatal("the ended session does not drain")
	}
}

// kernelReportBound is one wait's failure bound on the kernel's own report of a
// file: the bound kernelevent's tests hold the same reports to.
const kernelReportBound = 5 * time.Second

// TestTheKernelReportsASessionsStartAndEnd is the two subjects above over the
// kernel's real path set, which production opens: a claim that sets its lock
// file's times, as shim-lock's does, and the close that lets the lock go.
func TestTheKernelReportsASessionsStartAndEnd(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	h.sc.paths.open = openPathWatch
	t.Cleanup(h.sc.paths.close)
	key := h.closedWorkspace(t, "sess-back")
	h.freeLock(t, key)
	h.inactiveTranscript(t, "sess-back", typed(1))
	h.begin(t)
	requireTaken(t, h.store)
	// untilReported takes a turn for each report until what it brings is so. The
	// clock moves by a look each time, never as far as the rescan.
	untilReported := func(what string, so func() bool) {
		t.Helper()
		rescan := h.sc.nextRescan
		for !so() {
			select {
			case <-h.sc.paths.ready():
			case <-time.After(kernelReportBound):
				t.Fatalf("the kernel did not report %s within %s", what, kernelReportBound)
			}
			h.sc.turn()
			h.advance(lookInterval)
			h.settle(t)
			if h.sc.nextRescan != rescan {
				t.Fatalf("a rescan ran before %s was reported, so this proves nothing", what)
			}
		}
	}

	// Act and Assert: the session claims its lock, and its transcript is read.
	h.hold(t, key)
	now := time.Now()
	if err := os.Chtimes(h.lockPath("sess-back"), now, now); err != nil {
		t.Fatalf("setting the lock file's times: %v", err)
	}
	untilReported("the claim", func() bool { return len(h.store.accepted()) > 0 })
	requireTaken(t, h.store, "line-1")

	// Act and Assert: it lets the lock go, and its conversation drains.
	h.release(t, key)
	untilReported("the end", func() bool { _, draining := h.sc.draining["sess-back"]; return draining })
}

func TestAReportAsksAboutTheOneLockItNames(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	for _, session := range []string{"sess-1", "sess-2", "sess-3"} {
		h.activate(t, session)
	}
	h.begin(t)
	asked := h.asksOnly()

	// Act.
	h.release(t, workspaceKeyOf("sess-2"))
	h.report(t, h.lockPath("sess-2"))
	h.settle(t)

	// Assert.
	if want := []string{h.lockPath("sess-2")}; !slices.Equal(*asked, want) {
		t.Fatalf("the kernel was asked about %v, want %v", *asked, want)
	}
}

func TestNoLockIsAskedAboutBetweenTwoRescans(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	asked := h.asksOnly()

	// Act: every second up to the rescan, and the rescan.
	for range 29 {
		h.advance(lookInterval)
		h.settle(t)
	}
	between := slices.Clone(*asked)
	h.advance(lookInterval)
	h.settle(t)

	// Assert.
	if len(between) != 0 {
		t.Fatalf("the kernel was asked about %v with nothing reported, want nothing", between)
	}
	if want := len(h.sc.locks); len(*asked) != want || want == 0 {
		t.Fatalf("the rescan asked about %v, want each of the %d locks once", *asked, want)
	}
}

// TestALockTakenAsItsFileIsRegisteredIsFound puts the claim between the first
// question about a lock and its watch, where nothing reports it.
func TestALockTakenAsItsFileIsRegisteredIsFound(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	key := h.closedWorkspace(t, "sess-back")
	h.freeLock(t, key)
	h.inactiveTranscript(t, "sess-back", typed(1))
	h.paths.onAdd = func(added string) {
		if added == h.lockPath("sess-back") {
			h.hold(t, key)
		}
	}

	// Act.
	h.begin(t)

	// Assert.
	requireTaken(t, h.store, "line-1")
}

func TestAnEventThatChangedNothingLeavesTheSessionActive(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	h.transcript(t, "sess-1", typed(1))
	h.begin(t)

	// Act: the lock is reported and still held, and is again a second later.
	h.report(t, h.lockPath("sess-1"))
	h.settle(t)
	doubted := h.sc.nextLook
	h.advance(lookInterval)
	h.settle(t)

	// Assert.
	if _, active := h.sc.active["sess-1"]; !active {
		t.Fatal("an event ended a session whose lock is held")
	}
	if doubted.IsZero() {
		t.Fatal("a lock still held when it was reported is not asked about again")
	}
	if !h.sc.nextLook.IsZero() {
		t.Fatalf("a look is still due at %s, want none once the lock answered twice", h.sc.nextLook)
	}
}

// TestALockReportedBeforeItIsFreeIsAskedAboutAgain is linux: the holder's close
// is reported just before the lock goes, and nothing is reported after it.
func TestALockReportedBeforeItIsFreeIsAskedAboutAgain(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	h.report(t, h.lockPath("sess-1"))
	h.settle(t)
	if _, active := h.sc.active["sess-1"]; !active {
		t.Fatal("the lock is already free, so this arrangement proves nothing")
	}

	// Act.
	h.release(t, workspaceKeyOf("sess-1"))
	h.advance(lookInterval)
	h.settle(t)

	// Assert.
	if _, active := h.sc.active["sess-1"]; active {
		t.Fatal("the session is still active a second after its lock was let go")
	}
}

// TestASessionThatEndsAsItIsReportedToHaveBegun: the start and the end of a short
// session come in one report, and the lock is not free yet when it is asked about.
func TestASessionThatEndsAsItIsReportedToHaveBegun(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	key := h.closedWorkspace(t, "sess-short")
	h.freeLock(t, key)
	h.begin(t)
	h.hold(t, key)
	h.report(t, h.lockPath("sess-short"))
	h.settle(t)
	if _, active := h.sc.active["sess-short"]; !active {
		t.Fatal("the session never began, so this arrangement proves nothing")
	}

	// Act: nothing further is reported.
	h.release(t, key)
	h.advance(lookInterval)
	h.settle(t)

	// Assert.
	if _, active := h.sc.active["sess-short"]; active {
		t.Fatal("the session is still active a second after its lock was let go")
	}
	h.requireNone(t, "path-watch", "warn")
}

// TestTheRescanTellsOnAnUnreportedLock pins the check on the events for a lock,
// as TestTheRescanTellsOnAnUnreportedChange does for a file.
func TestTheRescanTellsOnAnUnreportedLock(t *testing.T) {
	tests := []struct {
		name string
		late bool // the report comes, after the rescan found the change
		want int
	}{
		{name: "the report never comes", want: 1},
		{name: "the report was only on its way", late: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a session resumes and the kernel says nothing.
			h := newHarness(t, &fakeStore{})
			key := h.closedWorkspace(t, "sess-back")
			h.freeLock(t, key)
			h.inactiveTranscript(t, "sess-back", typed(1))
			h.begin(t)
			h.hold(t, key)

			// Act.
			h.advance(h.sc.options.RescanInterval)
			h.settle(t)
			requireTaken(t, h.store, "line-1")
			h.requireNone(t, "path-watch", "warn")
			if tt.late {
				h.report(t, h.lockPath("sess-back"))
				h.settle(t)
			}
			for range 2 {
				h.advance(lookInterval)
				h.settle(t)
			}

			// Assert.
			warned := h.opsAt(t, "path-watch", "warn")
			if len(warned) != tt.want {
				t.Fatalf("path-watch warnings = %+v, want %d", warned, tt.want)
			}
			if tt.want == 1 && ctxString(t, warned[0], "path") != h.lockPath("sess-back") {
				t.Fatalf("the warning names %q, want the lock", ctxString(t, warned[0], "path"))
			}
		})
	}
}

func TestALockThatCannotBeProbedIsAskedAboutEverySecond(t *testing.T) {
	// Arrange: the session ends while its lock cannot be asked about.
	h := newHarness(t, &fakeStore{})
	h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	probe := h.sc.lockHeld
	h.sc.lockHeld = failingProbe(errors.New("probe refused"))
	h.release(t, workspaceKeyOf("sess-1"))
	h.report(t, h.lockPath("sess-1"))
	h.settle(t)
	h.advance(lookInterval)
	h.settle(t)
	if _, active := h.sc.active["sess-1"]; !active {
		t.Fatal("a lock that could not be asked about was read as free")
	}

	// Act.
	h.sc.lockHeld = probe
	h.advance(lookInterval)
	h.settle(t)

	// Assert.
	if _, active := h.sc.active["sess-1"]; active {
		t.Fatal("the session is still active once its lock could be asked about")
	}
	for _, level := range []string{"warn", "info"} {
		if got := ctxString(t, h.requireOnce(t, "workspace-lock-probe", level), "path"); got != h.lockPath("sess-1") {
			t.Fatalf("the %s record names %q, want the lock", level, got)
		}
	}
	if !h.sc.nextLook.IsZero() {
		t.Fatalf("a look is still due at %s, want none", h.sc.nextLook)
	}
}

func TestALockThatChangedHandsIsStatedAtDebug(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	h.activate(t, "sess-1")
	h.begin(t)

	// Act.
	h.release(t, workspaceKeyOf("sess-1"))
	h.report(t, h.lockPath("sess-1"))
	h.settle(t)

	// Assert.
	if got := ctxString(t, h.requireOnce(t, "workspace-lock-probe", "debug"), "path"); got != h.lockPath("sess-1") {
		t.Fatalf("the record names %q, want the lock", got)
	}
}

func TestTheLockOfAWorkspaceThatIsGoneIsForgotten(t *testing.T) {
	// Arrange: its lock cannot be asked about, which would have it looked at every
	// second.
	h := newHarness(t, &fakeStore{})
	key := h.activate(t, "sess-gone")
	lock := h.lockPath("sess-gone")
	probe := h.sc.lockHeld
	h.sc.lockHeld = func(paths []string) (map[string]bool, map[string]error) {
		held, errs := probe(paths)
		if slices.Contains(paths, lock) {
			delete(held, lock)
			errs[lock] = errors.New("probe refused")
		}
		return held, errs
	}
	h.begin(t)

	// Act.
	if err := os.RemoveAll(filepath.Join(h.state, "shim", key)); err != nil {
		t.Fatalf("removing the workspace's records: %v", err)
	}
	h.report(t, h.sc.recordsRoot())
	h.settle(t)

	// Assert.
	if h.sc.locks[lock] != nil || h.paths.watching[lock] {
		t.Fatalf("the lock of a workspace that is gone is kept (%v) or watched (%v)", h.sc.locks[lock], h.paths.watching[lock])
	}
	if len(h.sc.lockFailures) != 0 || h.sc.needsLook() {
		t.Fatalf("its failure outlives it: %v", h.sc.lockFailures)
	}
}

func TestAWorkspaceEntersWithItsLockUnasked(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := livelock.Path(h.lockDir, "0a0a0a0a")

	// Act.
	h.sc.keepLocks(map[string]string{"0a0a0a0a": "sess-1"})
	h.sc.locks[path].ask = false
	h.sc.keepLocks(map[string]string{"0a0a0a0a": "sess-1", "0b0b0b0b": "sess-2"})

	// Assert: one that stays keeps what it answered.
	if h.sc.locks[path].ask || !h.sc.locks[livelock.Path(h.lockDir, "0b0b0b0b")].ask {
		t.Fatalf("locks = %+v, want only the new one to be asked about", h.sc.locks)
	}
}
