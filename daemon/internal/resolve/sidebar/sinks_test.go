package sidebar_test

import (
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lockwatch"
	"zettel/daemon/internal/lockwatch/lockwatchtest"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/shimclient"
	"zettel/logging/clock/clocktest"
)

// newSinksRoster is a roster on counted surfaces whose every resolve of a log
// sink, and every record written, fails T when it is made under the roster's
// lock.
func newSinksRoster(t *testing.T, opts ...sidebar.Option) (sidebar.Resolver, *countedSurfaces) {
	t.Helper()
	surfaces := newCountedSurfaces()
	guard := &lockwatchtest.Guard{T: t}
	guard.Records(surfaces.TestSurfaces)
	r, err := sidebar.New(testColors(), guard.Surfaces(surfaces), newScriptedFooter(),
		append([]sidebar.Option{sidebar.WithClock(clocktest.NewFake(t, epoch))}, opts...)...)
	if err != nil {
		t.Fatalf("sidebar.New: %v", err)
	}
	guard.Held = func() bool { return sidebar.LockHeld(r) }
	return r, surfaces
}

// ownSink reports whether a record about WS goes to WS's own sink, failing T
// when the record names an invariant violation.
func ownSink(t *testing.T, r sidebar.Resolver, surfaces *countedSurfaces, ws ids.WorkspaceID) bool {
	t.Helper()
	const op = "test.sidebar.sink_probe"
	sidebar.LogFor(r, ws).Info(op, "which sink a record goes to", nil)
	recs := dlog.FilterRecords(surfaces.Records(), dlog.RecordQuery{Operation: op})
	last := recs[len(recs)-1].Context
	if last["invariant_violation"] != nil || last["workspace_id"] != string(ws) {
		t.Fatalf("record = %+v, want one of %s's with no violation", last, ws)
	}
	return last[dlog.KeyWorkspaceDir] != nil
}

// TestALogSinkIsResolvedOffTheRostersLock covers every change that can bring
// the roster a sink to resolve. The roster's surfaces fail the test when one is
// resolved under the lock (newSinksRoster).
func TestALogSinkIsResolvedOffTheRostersLock(t *testing.T) {
	w1, fresh := workspace("w1", "one"), workspace("fresh", "fresh")
	gone := workspace("gone", "gone")
	tests := []struct {
		name string
		// change is what brings the sink; the roster holds w1 and gone,
		// whose directory can host none of its own.
		change func(r sidebar.Resolver)
		ws     ids.WorkspaceID
		// want is whether the workspace's own sink takes its records after.
		want bool
	}{
		{name: "a registry carrying a new workspace", ws: fresh.ID, want: true,
			change: func(r sidebar.Resolver) { r.SetRegistry(registry(w1, gone, fresh)) }},
		{name: "a registry and a selection carrying a new workspace", ws: fresh.ID, want: true,
			change: func(r sidebar.Resolver) {
				r.SetRegistrySelected(registry(w1, gone, fresh), fresh.ID, sidebar.SelectStamp{ID: "sel"})
			}},
		{name: "a select of a workspace on the central sink", ws: gone.ID, want: false,
			change: func(r sidebar.Resolver) { r.SetSelection(selectionOf(gone, w1), sidebar.SelectStamp{ID: "sel"}) }},
		{name: "a change of a workspace on the central sink", ws: gone.ID, want: false,
			change: func(r sidebar.Resolver) { r.OnLink(gone.ID, shimclient.LinkConnected) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, surfaces := newSinksRoster(t)
			surfaces.refuse(gone.Dir)
			r.SetRegistry(registry(w1, gone))
			before := surfaces.resolves()

			// Act
			tt.change(r)

			// Assert
			if surfaces.resolves() == before {
				t.Fatal("the change resolved no sink")
			}
			if got := ownSink(t, r, surfaces, tt.ws); got != tt.want {
				t.Fatalf("%s's records go to its own sink = %v, want %v", tt.ws, got, tt.want)
			}
		})
	}
}

// TestAnOpenWorkspacesSinkIsTriedAgainOnceItsDirectoryIsBack covers what brings
// a workspace back from the central sink after its worktree was recreated.
func TestAnOpenWorkspacesSinkIsTriedAgainOnceItsDirectoryIsBack(t *testing.T) {
	w1, gone := workspace("w1", "one"), workspace("gone", "gone")
	tests := []struct {
		name   string
		change func(r sidebar.Resolver)
		want   bool
	}{
		{name: "a change of the workspace", want: true, change: func(r sidebar.Resolver) { r.OnLink(gone.ID, shimclient.LinkConnected) }},
		{name: "a registry install", want: true, change: func(r sidebar.Resolver) { r.SetRegistry(registry(w1, gone)) }},
		{name: "a change of another workspace", want: false, change: func(r sidebar.Resolver) { r.OnLink(w1.ID, shimclient.LinkConnected) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, surfaces := newSinksRoster(t)
			surfaces.refuse(gone.Dir)
			r.SetRegistry(registry(w1, gone))
			surfaces.restore(gone.Dir)

			// Act
			tt.change(r)

			// Assert
			if got := ownSink(t, r, surfaces, gone.ID); got != tt.want {
				t.Fatalf("the workspace's records go to its own sink = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestAWorkspaceDroppedAndBroughtBackInOneBatchKeepsItsSink pins the install
// just before each change: the first registry forgets what the roster kept for
// the workspace, and the second carries it again.
func TestAWorkspaceDroppedAndBroughtBackInOneBatchKeepsItsSink(t *testing.T) {
	// Arrange: a render under way, so both registries land in the next batch.
	fx := newCombineFixture(t)
	a, b, c := workspace(string(wsA), "a"), workspace(string(wsB), "b"), workspace(string(wsC), "c")
	held := fx.holdRender(t, func() { fx.r.OnLink(wsA, shimclient.LinkConnected) })

	// Act
	dones := fx.queueBehind(t,
		func() { fx.r.SetRegistry(withSpaceLeads(registry(a, b))) },
		func() { fx.r.SetRegistry(withSpaceLeads(registry(a, b, c))) })
	close(fx.gate.released)
	<-held
	for _, done := range dones {
		<-done
	}

	// Assert
	sidebar.LogFor(fx.r, wsC).Info("test.sidebar.sink_probe", "which sink a record goes to", nil)
	for _, rec := range fx.surfaces.Records() {
		if rec.Context["invariant_violation"] != nil {
			t.Fatalf("record %s carries an invariant violation: %+v", rec.Operation, rec.Context)
		}
	}
}

// TestAMovedWorkspaceTakesItsNewDirectorysSinkInOneBatch: the batch also names
// the workspace at the directory it leaves, whose central sink does not stand,
// so both are resolved and the registry installs the one it moved it to.
func TestAMovedWorkspaceTakesItsNewDirectorysSinkInOneBatch(t *testing.T) {
	// Arrange: a render under way, so both changes land in the next batch.
	fx := newCombineFixture(t)
	a, b := workspace(string(wsA), "a"), workspace(string(wsB), "b")
	fx.surfaces.refuse(b.Dir)
	fx.r.SetRegistry(withSpaceLeads(registry(a, b)))
	<-fx.queued
	moved := b
	moved.Dir = b.Dir + "-renamed"
	held := fx.holdRender(t, func() { fx.r.OnLink(wsA, shimclient.LinkConnected) })

	// Act
	dones := fx.queueBehind(t,
		func() { fx.r.SetRegistry(withSpaceLeads(registry(a, moved))) },
		func() { fx.r.OnLink(wsB, shimclient.LinkConnected) })
	close(fx.gate.released)
	<-held
	for _, done := range dones {
		<-done
	}

	// Assert
	if !ownSink(t, fx.r, fx.surfaces, wsB) {
		t.Fatal("the moved workspace's records go to the central sink, want its new directory's own")
	}
}

func TestLogForNamesAWorkspaceWithNoSinkAsAViolation(t *testing.T) {
	tests := []struct {
		name string
		r    sidebar.Resolver
		ws   ids.WorkspaceID
		want string
	}{
		{name: "one the registry does not carry", r: sidebar.UnrenderedRegistry(registry()), ws: "nobody",
			want: "roster fact for a workspace the registry does not carry"},
		{name: "one whose registry was installed without its records", r: sidebar.UnrenderedRegistry(registry(workspace("w1", "one"))), ws: "w1",
			want: "the registry was installed without resolving the workspace's log sink"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			sidebar.LogFor(tt.r, tt.ws).Info("test.sidebar.sink_probe", "which sink a record goes to", nil)

			// Assert
			recs := sidebar.SurfacesOf(tt.r).Records()
			ctx := recs[len(recs)-1].Context
			if ctx["invariant_violation"] != tt.want || ctx["workspace_id"] != string(tt.ws) {
				t.Fatalf("context = %+v, want %q naming %s", ctx, tt.want, tt.ws)
			}
		})
	}
}

// watched is a lockwatch.Registry that notes the locks it was given.
type watched struct {
	locks []string
	// log is the last one's, which its stalls are recorded on.
	log dlog.Logger
}

func (w *watched) Watch(_ *lockwatch.Mutex, lock string, _ ids.WorkspaceID, log dlog.Logger) func() {
	w.locks, w.log = append(w.locks, lock), log
	return func() {}
}

func TestTheRostersLockIsWatched(t *testing.T) {
	// Arrange
	stalls := &watched{}

	// Act
	newSinksRoster(t, sidebar.WithStalls(stalls))

	// Assert
	if !slices.Equal(stalls.locks, []string{"sidebar.resolver"}) {
		t.Fatalf("watched locks = %v, want sidebar.resolver", stalls.locks)
	}
}

// TestAStallOfTheRostersLockIsRecordedWhileItStands: a wedged lock is never
// released, so its record must not wait for the release.
func TestAStallOfTheRostersLockIsRecordedWhileItStands(t *testing.T) {
	// Arrange
	stalls, surfaces := &watched{}, dlog.NewTestSurfaces()
	r, err := sidebar.New(testColors(), surfaces, newScriptedFooter(), sidebar.WithStalls(stalls))
	if err != nil {
		t.Fatalf("sidebar.New: %v", err)
	}
	defer sidebar.HoldLock(r)()

	// Act
	stalls.log.Error("test.sidebar.stall", "the lock is wedged", nil)

	// Assert
	if _, ok := dlog.FindRecord(surfaces.Records(), dlog.RecordQuery{Operation: "test.sidebar.stall"}); !ok {
		t.Fatal("the stall was not recorded while the lock was held")
	}
}

// TestALongRenderIsRecordedAsAHoldOfTheRostersLock pins the record a slow
// render leaves: once, naming the combined commit that held the lock.
func TestALongRenderIsRecordedAsAHoldOfTheRostersLock(t *testing.T) {
	// Arrange: a lock timed by a clock the render itself moves, as it reads the
	// roster's own.
	at, slow := epoch, time.Duration(0)
	clk := clocktest.NewFake(t, epoch)
	clk.OnNow(func() { at = at.Add(slow) })
	r, surfaces := newSinksRoster(t, sidebar.WithClock(clk))
	sidebar.TimeLockBy(r, func() time.Time { return at })
	r.SetRegistry(registry(workspace("w1", "one")))

	// Act
	slow = lockwatch.HoldBudget
	r.OnLink("w1", shimclient.LinkConnected)
	slow = 0
	r.OnLink("w1", shimclient.LinkDead)

	// Assert
	recs := dlog.FilterRecords(surfaces.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: "daemon.sidebar.lock_held"})
	if len(recs) != 1 || recs[0].Context["by"] != "zettel/daemon/internal/resolve/sidebar.(*resolver).applyBatch" {
		t.Fatalf("hold records = %+v, want one by (*resolver).applyBatch", recs)
	}
}
