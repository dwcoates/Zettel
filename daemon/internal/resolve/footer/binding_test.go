package footer

import (
	"errors"
	"slices"
	"testing"
	"time"

	"zettel/logging/logsite"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lockwatch"
	"zettel/daemon/internal/lockwatch/lockwatchtest"
	"zettel/daemon/internal/resolve/viewbind"
	"zettel/logging/clock/clocktest"
)

const (
	unboundWS   = ids.WorkspaceID("ws-unbound")
	opBind      = "daemon.footer.bind"
	opUnbound   = "daemon.footer.unbound_workspace"
	opLockHeld  = "daemon.footer.lock_held"
	registryDir = "/tmp/ws-lead"
)

// newUnbound builds a footer that has met no workspace, whose registry is
// REGISTRY, asked with the footer itself. The test fails when the registry is
// read, a log sink opened or a record written while the footer's lock is held.
func newUnbound(t *testing.T, registry func(r *resolver) (string, error)) (*resolver, *dlog.TestSurfaces) {
	t.Helper()
	surfaces := dlog.NewTestSurfaces()
	guard := &lockwatchtest.Guard{T: t}
	guard.Records(surfaces)
	var r *resolver
	r, err := newResolver(testColors(), guard.Surfaces(surfaces), WithClock(clocktest.NewFake(t, instant)),
		WithWorkspaceDir(guard.Registry(func(ids.WorkspaceID) (string, error) { return registry(r) })))
	if err != nil {
		t.Fatalf("newResolver: %v", err)
	}
	guard.Held = r.mu.Held
	return r, surfaces
}

// watcherFrame is a frame of the unbound workspace's session watcher:
// the session opened a turn.
// A link state is not one: the daemon states it too, of a session it lost.
func watcherFrame(r *resolver) { r.OnTurnOpened(unboundWS, "turn-1") }

// registered answers every workspace's directory.
func registered(*resolver) (string, error) { return registryDir, nil }

// recordsAt is how many records of OPERATION at LEVEL SURFACES hold.
func recordsAt(surfaces *dlog.TestSurfaces, level, operation string) int {
	return len(dlog.FilterRecords(surfaces.Records(), dlog.RecordQuery{Level: level, Operation: operation}))
}

// boundDir is the directory the footer bound WS at, empty for one it did not
// bind or holds nothing for.
func boundDir(r *resolver, ws ids.WorkspaceID) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.states[ws]; ok {
		return s.bound.Dir
	}
	return ""
}

// TestAWorkspaceIsBoundOffTheLockHoweverItIsMet covers every way the footer
// meets a workspace it was never bound to: the registry is read and the sink
// opened with the lock free (newUnbound), and the workspace is bound once.
func TestAWorkspaceIsBoundOffTheLockHoweverItIsMet(t *testing.T) {
	tests := []struct {
		name string
		meet func(r *resolver)
	}{
		{name: "a session watcher's frame", meet: watcherFrame},
		{name: "a fact of the daemon's own", meet: func(r *resolver) { r.SetParked(unboundWS, true) }},
		{name: "a fault that is only recorded", meet: func(r *resolver) {
			r.OpenFault(unboundWS, Fault{ID: "f-1", Kind: "a_kind", Detail: "a detail"})
		}},
		{name: "a child handed without its mark", meet: func(r *resolver) {
			defer func() { _ = recover() }()
			r.SetOpenChildren(unboundWS, []OpenChild{{Name: "child"}})
		}},
		{name: "a subscription handed without its mark", meet: func(r *resolver) {
			defer func() { _ = recover() }()
			r.SetSubscriptions(unboundWS, []OpenChild{{Name: "followed"}})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, surfaces := newUnbound(t, registered)

			// Act
			tt.meet(r)

			// Assert
			if got := boundDir(r, unboundWS); got != registryDir {
				t.Fatalf("bound dir = %q, want %q", got, registryDir)
			}
			if binds := recordsAt(surfaces, dlog.LevelInfo, opBind); binds != 1 || recordsAt(surfaces, dlog.LevelError, opUnbound) != 0 {
				t.Fatalf("bind records = %d, want 1 and no violation; records = %+v", binds, surfaces.Records())
			}
		})
	}
}

// TestTwoFramesOfOneSourceKeepTheirOrderAtAFirstMeeting pins that a source
// whose first frame waits for the registry cannot state its second before the
// first is published, and that no other workspace's footer waits with it.
func TestTwoFramesOfOneSourceKeepTheirOrderAtAFirstMeeting(t *testing.T) {
	// Arrange: a registry that answers when the test lets it.
	entered, answer := make(chan struct{}), make(chan struct{})
	r, _ := newUnbound(t, func(*resolver) (string, error) {
		close(entered)
		<-answer
		return registryDir, nil
	})
	if err := r.SetWorkspaceDir(testWS, "/tmp/ws-bound"); err != nil {
		t.Fatalf("SetWorkspaceDir: %v", err)
	}
	var order []string
	note := func(what string) func(*wsState) { return func(*wsState) { order = append(order, what) } }
	done := make(chan struct{})

	// Act: one source's two frames, and meanwhile another workspace's.
	go func() {
		defer close(done)
		r.mutateFrame(unboundWS, "daemon.footer.test_first", logsite.Msg("the source's first frame"), nil, note("first"))
		r.mutateFrame(unboundWS, "daemon.footer.test_second", logsite.Msg("the source's second frame"), nil, note("second"))
	}()
	<-entered
	r.mutate(testWS, "daemon.footer.test_other", logsite.Msg("another workspace's fact"), nil, note("another workspace"))
	_, othersPublished := r.Topic(testWS).Latest()
	_, published := r.Topic(unboundWS).Latest()
	close(answer)
	<-done

	// Assert
	if want := []string{"another workspace", "first", "second"}; !slices.Equal(order, want) {
		t.Fatalf("changes were applied in the order %v, want %v", order, want)
	}
	if !othersPublished || published {
		t.Fatalf("while the registry was read: another workspace published = %v and this one = %v, want true and false", othersPublished, published)
	}
	if _, ok := r.Topic(unboundWS).Latest(); !ok {
		t.Fatal("the frames were published nowhere")
	}
}

// TestAFrameTheRegistryCannotAnswerForIsServed pins the frame of a
// workspace the registry refuses: it is drawn, and the violation is recorded
// once however many frames follow.
func TestAFrameTheRegistryCannotAnswerForIsServed(t *testing.T) {
	// Arrange
	r, surfaces := newUnbound(t, func(*resolver) (string, error) { return "", errors.New("no such workspace") })

	// Act
	watcherFrame(r)
	watcherFrame(r)
	r.SetParked(unboundWS, true)

	// Assert
	if got := recordsAt(surfaces, dlog.LevelError, opUnbound); got != 1 {
		t.Fatalf("violations = %d, want 1; records = %+v", got, surfaces.Records())
	}
	view, ok := r.Topic(unboundWS).Latest()
	if !ok || view.GetStrip().GetStatus() == nil {
		t.Fatalf("view = %+v, want the frames drawn", view)
	}
}

// TestAWorkspaceSettledByAnotherWhileItsRegistryWasRead covers what a change
// finds when it holds the lock again: the workspace bound, or released.
func TestAWorkspaceSettledByAnotherWhileItsRegistryWasRead(t *testing.T) {
	bind := func(r *resolver) { _ = r.SetWorkspaceDir(unboundWS, "/tmp/ws-registered") }
	release := func(r *resolver) { r.ReleaseWorkspace(unboundWS) }
	fact := func(r *resolver) { r.SetParked(unboundWS, true) }
	tests := []struct {
		name      string
		meanwhile func(r *resolver)
		change    func(r *resolver)
		wantDir   string
		// wantLate is the level the refused change is recorded at, empty for
		// one that is taken.
		wantLate string
	}{
		{name: "bound meanwhile, it keeps that binding", meanwhile: bind, change: watcherFrame, wantDir: "/tmp/ws-registered"},
		{name: "released meanwhile, a watcher's frame is refused", meanwhile: release, change: watcherFrame, wantLate: dlog.LevelError},
		{name: "released meanwhile, a fact is refused", meanwhile: release, change: fact, wantLate: dlog.LevelDebug},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, surfaces := newUnbound(t, func(r *resolver) (string, error) {
				tt.meanwhile(r)
				return registryDir, nil
			})

			// Act
			tt.change(r)

			// Assert
			if got := boundDir(r, unboundWS); got != tt.wantDir {
				t.Fatalf("bound dir = %q, want %q", got, tt.wantDir)
			}
			if got := recordsAt(surfaces, dlog.LevelInfo, opBind); got != 0 {
				t.Fatalf("records of a workspace bound through the registry = %d, want none", got)
			}
			var late []string
			for _, rec := range dlog.FilterRecords(surfaces.Records(), dlog.RecordQuery{Operation: opReleased}) {
				late = append(late, rec.Level)
			}
			if tt.wantLate == "" && len(late) != 0 || tt.wantLate != "" && !slices.Equal(late, []string{tt.wantLate}) {
				t.Fatalf("late records = %v, want %q", late, tt.wantLate)
			}
		})
	}
}

// TestAWatchersFrameForAReleasedWorkspaceReadsNoRegistry pins that a frame
// already refused is not resolved first.
func TestAWatchersFrameForAReleasedWorkspaceReadsNoRegistry(t *testing.T) {
	// Arrange: released with a page still attached, so its state may stand.
	r, _ := newUnbound(t, func(*resolver) (string, error) {
		t.Error("the registry was read for a frame that is refused")
		return registryDir, nil
	})
	r.Topic(unboundWS).Subscribe(t.Context())
	r.mu.Lock()
	r.released.Mark(r.log.Global(), "daemon.footer.test_mark", unboundWS)
	r.mu.Unlock()

	// Act
	watcherFrame(r)

	// Assert
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.released.Refuses(unboundWS, viewbind.FromWatcher) || r.states[unboundWS] != nil {
		t.Fatal("a refused frame left state behind")
	}
}

// watched is a lockwatch.Registry that notes the locks it was given.
type watched struct{ locks []string }

func (w *watched) Watch(_ *lockwatch.Mutex, lock string, _ ids.WorkspaceID, _ dlog.Logger) func() {
	w.locks = append(w.locks, lock)
	return func() {}
}

func TestTheFootersLockIsWatched(t *testing.T) {
	// Arrange
	stalls := &watched{}

	// Act
	newHarness(t, WithStalls(stalls))

	// Assert
	if !slices.Equal(stalls.locks, []string{"footer.resolver"}) {
		t.Fatalf("watched locks = %v, want footer.resolver", stalls.locks)
	}
}

// TestALongHoldOfTheFootersLockIsRecorded pins the record a slow change
// leaves: once, naming the function that held the lock.
func TestALongHoldOfTheFootersLockIsRecorded(t *testing.T) {
	// Arrange: a lock timed by a clock the change itself moves.
	h := newHarness(t)
	at := instant
	h.r.mu.Watch(nil, "footer.resolver", lockwatch.Holds{
		Log: h.log.Global(), Operation: opLockHeld, Message: logsite.Msg("the test's footer was held"), Now: func() time.Time { return at },
	})

	// Act
	h.r.mutate(testWS, "daemon.footer.test_slow", logsite.Msg("a slow change"), nil, func(*wsState) { at = at.Add(lockwatch.HoldBudget) })
	h.r.mutate(testWS, "daemon.footer.test_quick", logsite.Msg("a quick change"), nil, func(*wsState) {})

	// Assert
	recs := dlog.FilterRecords(h.log.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opLockHeld})
	if len(recs) != 1 || recs[0].Context["by"] != "zettel/daemon/internal/resolve/footer.(*resolver).takeChange" {
		t.Fatalf("hold records = %+v, want one by (*resolver).takeChange", recs)
	}
}

// TestAnErrorBeforeAPanicIsRecordedAndTheLockIsFree: a change that breaks an
// invariant records it under the lock and panics, and the record must be written
// before the panic ends the daemon.
func TestAnErrorBeforeAPanicIsRecordedAndTheLockIsFree(t *testing.T) {
	// Arrange
	r, surfaces := newUnbound(t, registered)
	const op = "test.footer.broken"

	// Act
	recovered := func() (cause any) {
		defer func() { cause = recover() }()
		r.mutate(unboundWS, op, logsite.Msg("the change"), nil, func(s *wsState) {
			r.logOf(unboundWS, s).Error(op, "the change broke an invariant", nil)
			panic("broken")
		})
		return nil
	}()

	// Assert
	if recovered == nil || r.mu.Held() {
		t.Fatalf("recovered %v with the lock held = %v, want the panic and the lock free", recovered, r.mu.Held())
	}
	if got := recordsAt(surfaces, dlog.LevelError, op); got != 1 {
		t.Fatalf("error records = %d, want 1", got)
	}
}

// TestAWorkspaceLogWritesWhoeverHoldsTheLock: its caller may panic next, so its
// record does not wait for another goroutine's hold to end.
func TestAWorkspaceLogWritesWhoeverHoldsTheLock(t *testing.T) {
	// Arrange
	const op = "test.footer.off_lock"
	surfaces := dlog.NewTestSurfaces()
	r, err := newResolver(testColors(), surfaces, WithClock(clocktest.NewFake(t, instant)),
		WithWorkspaceDir(func(ids.WorkspaceID) (string, error) { return registryDir, nil }))
	if err != nil {
		t.Fatalf("newResolver: %v", err)
	}
	log := r.workspaceLog(unboundWS)
	r.mu.Lock()
	defer r.mu.Unlock()

	// Act
	log.Error(op, "an error made off the lock", nil)

	// Assert
	if got := recordsAt(surfaces, dlog.LevelError, op); got != 1 {
		t.Fatalf("records = %d while another holds the lock, want 1", got)
	}
}
