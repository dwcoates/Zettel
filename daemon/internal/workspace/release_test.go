package workspace

import (
	"context"
	"errors"
	"slices"
	"testing"

	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/sessionwatcher"
)

const opFleetRelease = "daemon.workspace.release_workspace"

// fleetHolds names what the fleet holds for WS that a release drops, read off
// its maps.
func fleetHolds(f *Fleet, ws ids.WorkspaceID) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var held []string
	note := func(name string, holds bool) {
		if holds {
			held = append(held, name)
		}
	}
	note("its last watcher", f.watched[ws] != nil)
	note("its watched shim", f.watching[ws] != nil)
	note("its selected transcript", f.selected[ws])
	_, carried := f.carried[ws]
	note("its carried pointers", carried)
	note("its last cold session", f.lastCold[ws] != nil)
	_, gated := f.coldGates[ws]
	note("its cold gate", gated)
	return held
}

// everythingTheFleetHolds is what fleetHolds names after holdInFleet.
var everythingTheFleetHolds = []string{
	"its last watcher", "its watched shim", "its selected transcript", "its carried pointers", "its last cold session", "its cold gate",
}

// holdInFleet leaves the fleet holding one of each thing it can for WS, its
// last watcher being WATCHER.
func holdInFleet(f *Fleet, ws ids.WorkspaceID, watcher sessionwatcher.Watcher) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.watched[ws] = watcher
	f.watching[ws] = &watchedShim{}
	f.selected[ws] = true
	f.carried[ws] = sessionwatcher.Pointers{Main: sessionwatcher.Held{Pointer: openingPointer}}
	f.lastCold[ws] = &conversationv1.SessionCold{}
	f.coldGates[ws] = coldGate{}
}

// recordsOf answers LOG's records of OP saying MESSAGE at LEVEL.
func recordsOf(log *dlog.TestLogger, level, op, message string) []dlog.Record {
	var found []dlog.Record
	for _, rec := range log.Records() {
		if rec.Level == level && rec.Operation == op && rec.Message == message {
			found = append(found, rec)
		}
	}
	return found
}

func TestReleaseWorkspaceDropsWhatTheFleetHolds(t *testing.T) {
	cases := []struct {
		name        string
		ws          ids.WorkspaceID
		want        []string
		wantWatcher bool
	}{
		{name: "the released workspace", ws: "w1", want: nil, wantWatcher: true},
		{name: "another workspace", ws: "w2", want: everythingTheFleetHolds, wantWatcher: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := newFleetFixture(t)
			watchers := map[ids.WorkspaceID]*fakeWatcher{"w1": {}, "w2": {}}
			for ws, watcher := range watchers {
				holdInFleet(f.fleet, ws, watcher)
			}

			// Act.
			f.fleet.ReleaseWorkspace("w1")

			// Assert.
			if got := fleetHolds(f.fleet, tc.ws); !slices.Equal(got, tc.want) {
				t.Fatalf("held after the release = %q, want %q", got, tc.want)
			}
			if closed := watchers[tc.ws].closed; closed != tc.wantWatcher {
				t.Fatalf("watcher closed = %v, want %v", closed, tc.wantWatcher)
			}
			if got := recordsOf(f.log.logger, "info", opFleetRelease, "released a workspace another daemon serves for good"); len(got) != 1 {
				t.Fatalf("release records = %+v, want one", got)
			}
		})
	}
}

// TestAReleaseIsMarkedBeforeItsWatcherCloses pins the order a late start
// relies on: the close can take its time joining the watcher's dispatch, and
// a watcher that starts meanwhile already finds the workspace released.
func TestAReleaseIsMarkedBeforeItsWatcherCloses(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	marked := false
	holdInFleet(f.fleet, "w1", &fakeWatcher{onClose: func() {
		f.fleet.mu.Lock()
		defer f.fleet.mu.Unlock()
		marked = f.fleet.released.Marked("w1")
	}})

	// Act.
	f.fleet.ReleaseWorkspace("w1")

	// Assert.
	if !marked {
		t.Fatal("the watcher closed before the workspace was marked released")
	}
}

func TestAWatcherThatDoesNotCloseIsDroppedAndRecorded(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	holdInFleet(f.fleet, "w1", &fakeWatcher{closeErr: errors.New("a stream did not end")})

	// Act.
	f.fleet.ReleaseWorkspace("w1")

	// Assert.
	recs := recordsOf(f.log.logger, "error", opFleetRelease, "the released workspace's watcher did not close cleanly; it is dropped")
	if len(recs) != 1 || recs[0].Context["workspace"] != "w1" || recs[0].Context["cause"] != "a stream did not end" {
		t.Fatalf("records = %+v, want the one failed close with its workspace and cause", recs)
	}
	if held := fleetHolds(f.fleet, "w1"); held != nil {
		t.Fatalf("held after the failed close = %q, want nothing", held)
	}
}

func TestReleasingAWorkspaceTwiceInTheFleetIsRecorded(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	f.fleet.ReleaseWorkspace("w1")

	// Act.
	f.fleet.ReleaseWorkspace("w1")

	// Assert.
	if got := recordsOf(f.log.logger, "error", opFleetRelease, "a workspace was released twice; the second release changed nothing"); len(got) != 1 {
		t.Fatalf("records = %+v, want the second release recorded once", f.log.logger.Records())
	}
}

// TestAWatcherStartedAsItsWorkspaceIsReleasedIsNotKept pins a bring-up that
// was under way when the transfer became final: the fleet remembers no
// watcher for it, and the bring-up that started it closes it.
func TestAWatcherStartedAsItsWorkspaceIsReleasedIsNotKept(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	f.fleet.ReleaseWorkspace(ws.ID)

	// Act.
	watcher, err := f.fleet.startWatcher(context.Background(), f.log.logger, ws.ID, f.client, sessionwatcher.Session{})

	// Assert.
	if err != nil || watcher == nil {
		t.Fatalf("startWatcher = (%v, %v), want the watcher its caller closes", watcher, err)
	}
	if held := fleetHolds(f.fleet, ws.ID); held != nil {
		t.Fatalf("held after the late start = %q, want nothing", held)
	}
}

// TestAShimArrivingAfterTheReleaseIsLeftToTheSuccessor pins that the release
// leaves the handover's rule in force: a shim that comes up late is detached.
func TestAShimArrivingAfterTheReleaseIsLeftToTheSuccessor(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	f.fleet.ReleaseWorkspace(ws.ID)

	// Act.
	err := f.fleet.hold(context.Background(), f.log.logger, ws.ID, &live{client: f.client})

	// Assert.
	if !errors.Is(err, ErrShimTaken) {
		t.Fatalf("hold = %v, want ErrShimTaken", err)
	}
	if f.client.detached != 1 {
		t.Fatalf("detaches = %d, want the shim detached once", f.client.detached)
	}
}
