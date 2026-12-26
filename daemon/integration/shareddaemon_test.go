//go:build integration

package integration

import (
	"sync"
	"testing"

	"zettel/daemon/integration/harness"
)

// THE CANONICAL DAEMON: one daemon per test process, which every case shares
// on its own slice (its own repository and workspace), per AGENTS.md
// "Integration tests share one canonical process, each case on its own
// slice". The suite's mechanics are daemon/AGENTS.md "The integration suite's
// canonical daemon". A case that keeps a daemon of its own says at its
// fixture which of that section's reasons it has.

// sharedDaemon is one daemon the suite starts once and how its start ended.
type sharedDaemon struct {
	once   sync.Once
	daemon *harness.Daemon
	fatal  *harness.SuiteFatal
	skip   *harness.SuiteSkip
}

// owner answers the daemon, started on the suite at the first call. A start
// that failed fails every case that asks; a precondition it lacked skips
// every case that asks, with the same reason.
func (s *sharedDaemon) owner(t *testing.T, what string) *harness.Daemon {
	t.Helper()
	s.once.Do(func() {
		s.fatal, s.skip = harness.RecoverSuiteBuild(func() { s.daemon = harness.StartDaemon(harness.Suite(), harness.Opts{}) })
	})
	switch {
	case s.fatal != nil:
		t.Fatalf("integration: %s did not start: %s", what, s.fatal.Message)
	case s.skip != nil:
		t.Skipf("integration: %s did not start: %s", what, s.skip.Reason)
	}
	return s.daemon
}

var theCanonicalDaemon sharedDaemon

// canonicalOwner answers the suite's canonical daemon. A case never uses the
// owner itself: it takes a view (canonicalView, newCanonical,
// newCanonicalRegistered).
func canonicalOwner(t *testing.T) *harness.Daemon {
	t.Helper()
	return theCanonicalDaemon.owner(t, "the canonical daemon")
}

// canonicalView is t's view of the canonical daemon, for a case that
// registers its slice itself.
func canonicalView(t *testing.T) *harness.Daemon {
	t.Helper()
	return canonicalOwner(t).View(t)
}

// newCanonical is newOpened on the canonical daemon: a fresh repository and
// opened workspace that are t's own.
func newCanonical(t *testing.T) *fixture {
	t.Helper()
	return newOpenedOn(t, canonicalOwner(t))
}

// newCanonicalMain is newCanonical for the repository's main checkout, the
// repository's lead: the subject of a case about what a main worktree's
// workspace gets by default (its remote control on).
func newCanonicalMain(t *testing.T) *fixture {
	t.Helper()
	d := canonicalOwner(t).View(t)
	repo := harness.NewRepo(t)
	f := &fixture{d: d, repo: repo, ws: harness.Register(t, d, repo.Dir), t: t}
	f.openWatched()
	return f
}

// newCanonicalRegistered is newRegistered on the canonical daemon: a fresh
// repository's worktree registered as t's own, with no session opened.
func newCanonicalRegistered(t *testing.T) *fixture {
	t.Helper()
	d := canonicalView(t)
	repo := harness.NewRepo(t)
	ws := harness.Register(t, d, worktreeOf(t, repo, "ws"))
	return &fixture{d: d, repo: repo, ws: ws, t: t}
}

// newCanonicalWithProfile is newCanonical for a fake shim that must be born
// with a profile in force, one the daemon can meet on its very first request.
func newCanonicalWithProfile(t *testing.T, profile harness.ShimProfile) *fixture {
	t.Helper()
	f := newCanonicalRegistered(t)
	f.d.WriteShimProfile(f.ws.GetDir(), profile)
	f.openWatched()
	return f
}
