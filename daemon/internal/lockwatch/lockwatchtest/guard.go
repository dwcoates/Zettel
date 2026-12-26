// Package lockwatchtest fails a test whose code makes a blocking call under a
// lock no such call may be made under.
package lockwatchtest

import (
	"testing"

	"zettel/daemon/internal/callstack"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// Guard fails its test at every call checked while its lock is held. It sees
// the lock held by anyone, so it is for a test whose calls run one at a time.
type Guard struct {
	T testing.TB
	// Held reports whether the lock is held. A test sets it once the owner of
	// the lock is built, and a call checked before then is let through: nobody
	// else has the lock yet.
	Held func() bool
}

// Check fails the test when the lock is held at a call named WHAT.
func (g *Guard) Check(what string) {
	if g.Held != nil && g.Held() {
		g.T.Errorf("%s was called while the lock was held, from %v", what, callstack.Outward(1))
	}
}

// Registry is REGISTRY, checked at every call.
func (g *Guard) Registry(registry func(ids.WorkspaceID) (string, error)) func(ids.WorkspaceID) (string, error) {
	return func(ws ids.WorkspaceID) (string, error) {
		g.Check("the registry")
		return registry(ws)
	}
}

// Surfaces is SURFACES, checked at every resolve of a workspace's log sink.
func (g *Guard) Surfaces(surfaces dlog.Surfaces) dlog.Surfaces {
	return guardedSurfaces{Surfaces: surfaces, guard: g}
}

// Records checks every record written to SURFACES, at the write: a workspace's
// logger may have to open its log again, which reads the state database.
func (g *Guard) Records(surfaces *dlog.TestSurfaces) {
	surfaces.Observe(func(operation string) { g.Check("the write of " + operation) })
}

type guardedSurfaces struct {
	dlog.Surfaces
	guard *Guard
}

func (s guardedSurfaces) Workspace(dir string) (dlog.Logger, error) {
	s.guard.Check("Surfaces.Workspace")
	return s.Surfaces.Workspace(dir)
}

func (s guardedSurfaces) WorkspaceOrCentral(dir string) dlog.Logger {
	s.guard.Check("Surfaces.WorkspaceOrCentral")
	return s.Surfaces.WorkspaceOrCentral(dir)
}
