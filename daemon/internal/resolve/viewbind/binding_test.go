package viewbind

import (
	"errors"
	"testing"

	"zettel/logging/logsite"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lockwatch"
	"zettel/daemon/internal/lockwatch/lockwatchtest"
)

const (
	opBind    = "daemon.view.bind"
	opUnbound = "daemon.view.unbound_workspace"
)

// view is a resolver reduced to its lock and one workspace's binding.
type view struct {
	mu       lockwatch.Mutex
	bound    *Binding
	surfaces *dlog.TestSurfaces
	binder   Binder
}

// newView builds a view whose registry is REGISTRY, asked with the view itself.
// Every blocking call it makes fails T when made under its lock.
func newView(t *testing.T, registry func(v *view) (string, error)) *view {
	t.Helper()
	v := &view{bound: &Binding{}, surfaces: dlog.NewTestSurfaces()}
	guard := &lockwatchtest.Guard{T: t, Held: v.mu.Held}
	v.binder = Binder{
		Lock: &v.mu, Surfaces: guard.Surfaces(v.surfaces),
		Registry:  guard.Registry(func(ids.WorkspaceID) (string, error) { return registry(v) }),
		Operation: opBind, Bound: logsite.Msg("the view resolved an unbound workspace through the registry"),
		Violation: Violation{
			Operation: opUnbound,
			Message:   logsite.Msg("a view record arrived for a workspace whose directory was never bound"),
			Invariant: "view resolver frame for a workspace with no bound directory",
		},
	}
	return v
}

// settle settles the workspace as a resolver does, holding the lock before and
// after, and fails T when Settle returned without it.
func (v *view) settle(t *testing.T) {
	t.Helper()
	v.mu.Lock()
	v.binder.Settle("ws-1", func() *Binding { return v.bound })
	if !v.mu.Held() {
		t.Fatal("Settle returned without the lock")
	}
	v.mu.Unlock()
}

// count is how many records of OPERATION at LEVEL were written.
func (v *view) count(level, operation string) int {
	return len(dlog.FilterRecords(v.surfaces.Records(), dlog.RecordQuery{Level: level, Operation: operation}))
}

func TestSettle(t *testing.T) {
	elsewhere := dlog.NewTestLogger()
	tests := []struct {
		name     string
		registry func(v *view) (string, error)
		settles  int
		// The binding, and the records, the settles leave.
		wantDir    string
		wantBound  bool
		wantBinds  int
		wantErrors int
	}{
		{name: "a registered workspace is bound, recorded at info",
			registry: func(*view) (string, error) { return "/tmp/ws-lead", nil },
			settles:  1, wantDir: "/tmp/ws-lead", wantBound: true, wantBinds: 1},
		{name: "one the registry cannot answer is the violation, recorded once however often it is met",
			registry: func(*view) (string, error) { return "", errors.New("no such workspace") },
			settles:  3, wantErrors: 1},
		{name: "one bound while the registry was read keeps that binding",
			registry: func(v *view) (string, error) {
				v.mu.Lock()
				defer v.mu.Unlock()
				v.bound.Dir, v.bound.Log = "/tmp/ws-registered", elsewhere
				return "/tmp/ws-lead", nil
			}, settles: 1, wantDir: "/tmp/ws-registered", wantBound: true},
		{name: "one bound while the registry failed is no violation",
			registry: func(v *view) (string, error) {
				v.mu.Lock()
				defer v.mu.Unlock()
				v.bound.Dir, v.bound.Log = "/tmp/ws-registered", elsewhere
				return "", errors.New("the database is closing")
			}, settles: 1, wantDir: "/tmp/ws-registered", wantBound: true},
		{name: "an accumulation replaced while the registry was read is the one bound",
			registry: func(v *view) (string, error) {
				v.mu.Lock()
				defer v.mu.Unlock()
				v.bound = &Binding{}
				return "/tmp/ws-lead", nil
			}, settles: 1, wantDir: "/tmp/ws-lead", wantBound: true, wantBinds: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			v := newView(t, tt.registry)

			// Act
			for range tt.settles {
				v.settle(t)
			}

			// Assert
			if v.bound.Dir != tt.wantDir || (v.bound.Log != nil) != tt.wantBound {
				t.Fatalf("binding = %+v, want %q bound %v", *v.bound, tt.wantDir, tt.wantBound)
			}
			if binds, failed := v.count(dlog.LevelInfo, opBind), v.count(dlog.LevelError, opUnbound); binds != tt.wantBinds || failed != tt.wantErrors {
				t.Fatalf("bind records = %d and violations = %d, want %d and %d; records = %+v", binds, failed, tt.wantBinds, tt.wantErrors, v.surfaces.Records())
			}
		})
	}
}

func TestSettleAsksAgainForAWorkspaceTheRegistryRefused(t *testing.T) {
	// Arrange
	asked := 0
	v := newView(t, func(*view) (string, error) {
		if asked++; asked == 1 {
			return "", errors.New("the database is closing")
		}
		return "/tmp/ws-lead", nil
	})

	// Act
	v.settle(t)
	v.settle(t)

	// Assert
	if v.bound.Dir != "/tmp/ws-lead" || v.bound.Log == nil {
		t.Fatalf("binding = %+v, want the second answer bound", *v.bound)
	}
}

// TestSettleHoldsTheLockThroughAPanic: the panic unwinds into a resolver that
// releases the lock it took, which must be its own to release.
func TestSettleHoldsTheLockThroughAPanic(t *testing.T) {
	// Arrange
	v := newView(t, func(*view) (string, error) { panic("the registry broke") })
	recovered := func() (cause any) {
		defer func() { cause = recover() }()
		// Act
		v.mu.Lock()
		v.binder.Settle("ws-1", func() *Binding { return v.bound })
		return nil
	}()

	// Assert
	if recovered == nil || !v.mu.Held() {
		t.Fatalf("recovered %v with the lock held = %v, want the panic and the lock", recovered, v.mu.Held())
	}
}

func TestBindingLogger(t *testing.T) {
	surfaces := dlog.NewTestSurfaces()
	own := dlog.NewTestLogger()
	tests := []struct {
		name    string
		binding Binding
		sink    func() []dlog.Record
		wantWS  any
	}{
		{name: "a bound workspace's own", binding: Binding{Log: own}, sink: own.Records},
		{name: "the global one, naming a workspace never bound", binding: Binding{}, sink: surfaces.Records, wantWS: "ws-1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			tt.binding.Logger(surfaces, "ws-1").Info("test.logged", "logged", nil)

			// Assert
			recs := tt.sink()
			if len(recs) != 1 || recs[0].Context["workspace_id"] != tt.wantWS {
				t.Fatalf("records = %+v, want one naming %v", recs, tt.wantWS)
			}
		})
	}
}

func TestLogsCentrally(t *testing.T) {
	own := dlog.NewTestLogger()
	bound := Binding{Log: own, Central: true}
	bound.Bind("/tmp/ws-back", own)
	tests := []struct {
		name    string
		binding Binding
		want    bool
	}{
		{name: "a workspace never bound", binding: Binding{}, want: true},
		{name: "one whose directory is gone", binding: Binding{Log: own, Central: true}, want: true},
		{name: "one with a sink of its own", binding: Binding{Log: own}},
		{name: "one bound to its own sink again", binding: bound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act, Assert
			if got := tt.binding.LogsCentrally(); got != tt.want {
				t.Fatalf("LogsCentrally = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSettleKeepsThatTheDirectoryIsGone(t *testing.T) {
	// Arrange
	v := newView(t, func(*view) (string, error) { return "/tmp/ws-gone", nil })
	v.surfaces.BindWorkspaceIDs(func(string) (string, error) { return "", dlog.ErrWorkspaceDirGone })

	// Act
	v.settle(t)

	// Assert
	if !v.bound.Central || v.bound.Log == nil {
		t.Fatalf("binding = %+v, want one on the central log", *v.bound)
	}
}
