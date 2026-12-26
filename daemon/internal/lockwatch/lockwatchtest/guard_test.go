package lockwatchtest

import (
	"errors"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// failures is a testing.TB that counts what would have failed the test.
type failures struct {
	testing.TB
	n int
}

func (f *failures) Errorf(string, ...any) { f.n++ }

func TestAGuardFailsACallUnderTheLock(t *testing.T) {
	calls := []struct {
		name string
		call func(g *Guard)
	}{
		{name: "the registry", call: func(g *Guard) {
			_, _ = g.Registry(func(ids.WorkspaceID) (string, error) { return "", errors.New("no such workspace") })("ws-1")
		}},
		{name: "a workspace's sink", call: func(g *Guard) { _, _ = g.Surfaces(dlog.NewTestSurfaces()).Workspace("/tmp/ws") }},
		{name: "a workspace's sink or the central one", call: func(g *Guard) { g.Surfaces(dlog.NewTestSurfaces()).WorkspaceOrCentral("/tmp/ws") }},
		{name: "the write of a record", call: func(g *Guard) {
			surfaces := dlog.NewTestSurfaces()
			g.Records(surfaces)
			surfaces.Global().Info("test.written", "written", nil)
		}},
	}
	locks := []struct {
		name string
		held func() bool
		want int
	}{
		{name: "held", held: func() bool { return true }, want: 1},
		{name: "free", held: func() bool { return false }},
		{name: "not built yet", held: nil},
	}
	for _, call := range calls {
		for _, lock := range locks {
			t.Run(call.name+", the lock "+lock.name, func(t *testing.T) {
				// Arrange.
				counted := &failures{TB: t}

				// Act.
				call.call(&Guard{T: counted, Held: lock.held})

				// Assert.
				if counted.n != lock.want {
					t.Fatalf("failures = %d, want %d", counted.n, lock.want)
				}
			})
		}
	}
}
