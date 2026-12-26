package stack

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"zettel/daemon/integration/harness"
)

// THE SHARED DEFAULT WORLD (AGENTS.md "Integration tests share one canonical
// process, each case on its own slice").
//
// A World costs about 2.7s to build and tear down; a fresh workspace inside a
// running one costs about 0.3s (docs/investigations/2026-10-14-test-shared-
// setup-lzb.md). So a test that needs only the DEFAULT world's options takes
// it from SharedWorld instead of building its own: the suite builds it once
// per test process, on the first test that asks, and ends it after the last.
//
// WHAT EACH TEST STILL OWNS. Its World is a view (harness.Daemon.View): the
// test's own failures, run budget and warning sweep, over the workspaces it
// registered, which it opens fresh. The store and sidecar are shared and may
// not be stopped or restarted by a test.
//
// WHAT IT CARRIES FOR EVERY STEP. It runs the real learn, and its fake vendor
// parks a detached shell on the suite's one detach gate until the step that
// drives the shell opens it (World.ReleaseDetachedShell).
//
// WHO MAY NOT SHARE IT. A test whose subject is the daemon's own lifecycle
// takes a fresh daemon and sidecar on its scenario's lifecycle family's shared
// store (ScenarioLifecycleWorld); only one that stops or restarts the store
// keeps NewWorld. A test asserts only on its own workspaces, never on a view
// spanning the daemon; the rule is AGENTS.md "Integration tests share one
// canonical process, each case on its own slice".

// sharedWorld is the suite's one default World and how its build ended.
type sharedWorld struct {
	once  sync.Once
	world *World
	fatal *harness.SuiteFatal
	skip  *harness.SuiteSkip
}

var theSharedWorld sharedWorld

// SharedWorld answers the suite's shared default World as t sees it. A build
// that failed fails every test that asks; a precondition the build lacked
// skips every test that asks, with the same reason.
func SharedWorld(t *testing.T) *World {
	t.Helper()
	return theSharedWorld.viewFor(t, func() *World { return newSharedWorld(harness.Suite()) })
}

// viewFor builds the world once, through build, and answers t's view of it.
func (s *sharedWorld) viewFor(t testing.TB, build func() *World) *World {
	t.Helper()
	s.once.Do(func() {
		s.fatal, s.skip = harness.RecoverSuiteBuild(func() { s.world = build() })
	})
	switch {
	case s.fatal != nil:
		t.Fatalf("e2e: the shared World did not build: %s", s.fatal.Message)
	case s.skip != nil:
		t.Skipf("e2e: the shared World did not build: %s", s.skip.Reason)
	}
	t.Cleanup(func() { requireServicesOutlivedTheTest(t, s.world.Store, s.world.Sidecar, s.world.Learn) })
	view := *s.world
	view.Daemon = s.world.Daemon.View(t)
	return &view
}

// detachGateEnv names the fake vendor's detach gate
// (agent-shim/claude/shim/src/fake/index.ts's DETACH_GATE_PATH_ENV): once set,
// a `!bash-detach` run appends its first spool line and parks until the named
// path exists.
const detachGateEnv = "ZETTEL_FAKE_DETACH_GATE"

// newSharedWorld builds the shared World on the suite and marks its store and
// sidecar shared until the suite's teardown, which may then stop them.
func newSharedWorld(suite testing.TB) *World {
	gate := filepath.Join(suite.TempDir(), "detach-gate")
	w := NewWorld(suite, WorldOpts{Learn: true, DaemonOpts: harness.Opts{ExtraEnv: []string{detachGateEnv + "=" + gate}}})
	w.detachGate = gate
	w.Store.shared, w.Sidecar.shared = true, true
	// Registered last, so it runs first at teardown: the World's own
	// cleanups stop the processes it started.
	suite.Cleanup(func() { w.Store.shared, w.Sidecar.shared = false, false })
	return w
}

// ReleaseDetachedShell lets the detached shell parked on this World's gate
// append the rest of its spool and end. The gate opens ONCE and stays open: a
// second step that parks a shell on it would find it open and never park, so
// opening it twice fails t.
func (w *World) ReleaseDetachedShell(t testing.TB) {
	t.Helper()
	if w.detachGate == "" {
		t.Fatal("e2e: this World's vendor has no detach gate; the shared World's does")
	}
	gate, err := os.OpenFile(w.detachGate, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("e2e: open the detach gate: %v", err)
	}
	if err := gate.Close(); err != nil {
		t.Fatalf("e2e: close the detach gate's file: %v", err)
	}
}
