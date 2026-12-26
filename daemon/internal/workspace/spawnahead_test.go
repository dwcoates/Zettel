package workspace

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/restarttiming"
	"zettel/daemon/internal/sessionlock"
	"zettel/daemon/internal/shimlife"
	"zettel/daemon/internal/shimsocket"
	"zettel/daemon/internal/state/sessionstate"
)

// saidSpawnedAhead is the record of a shim held ahead of its session.
const saidSpawnedAhead = "spawned a new workspace's shim ahead of its session; it is held until the create starts the session on it"

// createContext is the context a create asks for its session under.
func createContext(cause shimlife.StartCause) context.Context {
	return shimlife.WithStart(context.Background(), cause)
}

func TestAShimSpawnedAheadIsTheOneItsStartStartsOn(t *testing.T) {
	// Arrange.
	f := arrangeFailedStart(t)
	ws := f.workspace("w1")
	if err := f.fleet.SpawnAhead(createContext(shimlife.StartCreate), ws.ID); err != nil {
		t.Fatalf("SpawnAhead: %v", err)
	}
	if !f.fleet.Held(ws.ID) || f.fleet.Live(ws.ID) || len(f.client.requests) != 0 {
		t.Fatalf("held = %t, live = %t, asks = %d; want the shim held with no session asked of it", f.fleet.Held(ws.ID), f.fleet.Live(ws.ID), len(f.client.requests))
	}

	// Act.
	err := f.fleet.Start(createContext(shimlife.StartCreate), ws.ID)

	// Assert.
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(f.supervisor.spawns) != 1 || len(f.supervisor.adopts) != 0 || len(f.client.requests) != 1 || !f.fleet.Live(ws.ID) {
		t.Fatalf("spawns = %d, adoptions = %d, asks = %d, live = %t; want the session started on the one shim",
			len(f.supervisor.spawns), len(f.supervisor.adopts), len(f.client.requests), f.fleet.Live(ws.ID))
	}
	recorded, _, _ := f.db.Session(context.Background(), ws.ID)
	if stamped := f.supervisor.spawns[0].SessionID; stamped == "" || recorded.HostSessionID != stamped {
		t.Fatalf("the shim is stamped %q and the session recorded %q, want one identity", stamped, recorded.HostSessionID)
	}
	for _, stamp := range sessionStamps(f.log.logger.Records()) {
		if stamp != recorded.HostSessionID {
			t.Fatalf("a record carries session %q, want every one to carry the shim's %q", stamp, recorded.HostSessionID)
		}
	}
	windows := f.windows.Windows()
	if len(windows) != 1 || !windows[0].Closed {
		t.Fatalf("resource windows = %+v, want one over the spawn and the start, closed", windows)
	}
}

// TestAShimSpawnedAheadStartsAFork carries a fork through its whole start on
// the shim spawned ahead: the fork is made on it, and then resumed.
func TestAShimSpawnedAheadStartsAFork(t *testing.T) {
	// Arrange.
	f := arrangeFailedStart(t)
	_, child := pendingFork(f)
	f.client.response = startedResponse("forked-1")
	if err := f.fleet.SpawnAhead(createContext(shimlife.StartFork), child.ID); err != nil {
		t.Fatalf("SpawnAhead: %v", err)
	}

	// Act.
	err := f.fleet.Start(createContext(shimlife.StartFork), child.ID)

	// Assert.
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(f.supervisor.spawns) != 1 || len(f.client.forkSessionAsked) != 1 || !f.fleet.Live(child.ID) {
		t.Fatalf("spawns = %d, forks asked = %d, live = %t; want the fork made and started on the one shim",
			len(f.supervisor.spawns), len(f.client.forkSessionAsked), f.fleet.Live(child.ID))
	}
	if resume := f.client.requests[0].GetResume(); resume.GetVendorSessionId() != "forked-1" {
		t.Fatalf("StartSession = %v, want a resume of the fork", f.client.requests[0])
	}
	if stamped := f.supervisor.spawns[0].SessionID; stamped != "host-child" {
		t.Fatalf("the shim is stamped %q, want the fork's own identity", stamped)
	}
}

func TestAShimSpawnedAheadUnderAnotherAccountIsReplaced(t *testing.T) {
	// Arrange: the routed account moves between the spawn and the start.
	f := arrangeFailedStart(t)
	ws := f.workspace("w1")
	f.accounts.configDir = "/accounts/first"
	if err := f.fleet.SpawnAhead(createContext(shimlife.StartCreate), ws.ID); err != nil {
		t.Fatalf("SpawnAhead: %v", err)
	}
	f.accounts.configDir = "/accounts/second"

	// Act.
	err := f.fleet.Start(createContext(shimlife.StartCreate), ws.ID)

	// Assert.
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(f.supervisor.spawns) != 2 || !f.fleet.Live(ws.ID) {
		t.Fatalf("spawns = %d, live = %t; want a second shim, with the session on it", len(f.supervisor.spawns), f.fleet.Live(ws.ID))
	}
	if first, second := f.supervisor.spawns[0].SessionID, f.supervisor.spawns[1].SessionID; first == second || second != liveHostSessionID(t, f.fleet, ws.ID) {
		t.Fatalf("stamps = %q then %q, want the new shim's own, which its session carries", first, second)
	}
}

// TestASpawnAheadLeavesAnEarlierStartAlone: the workspace's row stands before
// its shim is asked for, so a prompt can start its session first.
func TestASpawnAheadLeavesAnEarlierStartAlone(t *testing.T) {
	tests := []struct {
		name     string
		response func(f *fleetFixture)
		live     bool
	}{
		{name: "one whose session is up", response: func(*fleetFixture) {}, live: true},
		{name: "one whose session failed, its shim held", response: func(f *fleetFixture) { f.client.response = vendorStartFailed() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := arrangeFailedStart(t)
			ws := f.workspace("w1")
			tt.response(f)
			if err := f.fleet.Start(context.Background(), ws.ID); (err == nil) != tt.live {
				t.Fatalf("Start = %v, want live %t", err, tt.live)
			}
			faults := len(f.db.dbFaults)

			// Act.
			err := f.fleet.SpawnAhead(createContext(shimlife.StartCreate), ws.ID)

			// Assert.
			if err != nil {
				t.Fatalf("SpawnAhead = %v, want the shim already up to do", err)
			}
			if f.supervisor.spawnAttempts != 1 || len(f.supervisor.adopts) != 0 || f.fleet.Live(ws.ID) != tt.live || len(f.db.dbFaults) != faults {
				t.Fatalf("spawns = %d, adoptions = %d, live = %t, new faults = %d; want nothing changed",
					f.supervisor.spawnAttempts, len(f.supervisor.adopts), f.fleet.Live(ws.ID), len(f.db.dbFaults)-faults)
			}
			record, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opBringUp,
				Message: "another start brought up the new workspace's shim first; none is spawned ahead"})
			if !ok || record.Context[dlog.KeyWorkspaceID] != "w1" || record.Context["held"] != !tt.live {
				t.Fatalf("records = %+v, want the earlier start named", f.log.logger.Records())
			}
		})
	}
}

// TestASpawnAheadItsCreateEndedCountsNoStart: the create failed of something
// else, so its shim's end is no failed start.
func TestASpawnAheadItsCreateEndedCountsNoStart(t *testing.T) {
	// Arrange: the create ends the spawn while the shim is coming up.
	f := arrangeFailedStart(t)
	ws := f.workspace("w1")
	ctx, end := context.WithCancel(createContext(shimlife.StartCreate))
	f.supervisor.onSpawn = end
	f.supervisor.spawnErr = context.Canceled

	// Act.
	err := f.fleet.SpawnAhead(ctx, ws.ID)

	// Assert.
	if err == nil || f.fleet.Held(ws.ID) {
		t.Fatalf("SpawnAhead = %v, held = %t; want its end and no shim", err, f.fleet.Held(ws.ID))
	}
	if steps := sessionSteps(&f.restarts); len(steps) != 0 || len(f.shimLife.starts) != 0 {
		t.Fatalf("phases = %v, shim starts = %v; want none counted", steps, f.shimLife.starts)
	}
	if windows := f.windows.Windows(); len(windows) != 1 || !windows[0].Closed {
		t.Fatalf("resource windows = %+v, want the one opened closed", windows)
	}
}

// TestASpawnAheadWhoseShimCannotBeHeldSaysSo covers the two ways the fleet
// refuses to hold a shim that came up.
func TestASpawnAheadWhoseShimCannotBeHeldSaysSo(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(f *fleetFixture, ws ids.WorkspaceID)
		want    error
		counted string
	}{
		{name: "its serving is not claimed", arrange: func(f *fleetFixture, _ ids.WorkspaceID) { f.db.claimErr = errFake }, want: errFake, counted: "w1 create failed"},
		{name: "the workspace went to a successor", arrange: func(f *fleetFixture, ws ids.WorkspaceID) { f.fleet.handedOver[ws] = true }, want: ErrShimTaken, counted: "w1 create failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := arrangeFailedStart(t)
			ws := f.workspace("w1")
			tt.arrange(f, ws.ID)

			// Act.
			err := f.fleet.SpawnAhead(createContext(shimlife.StartCreate), ws.ID)

			// Assert.
			if !errors.Is(err, tt.want) {
				t.Fatalf("SpawnAhead = %v, want %v", err, tt.want)
			}
			if !slices.Equal(f.shimLife.starts, []string{tt.counted}) {
				t.Fatalf("shim starts = %v, want %q", f.shimLife.starts, tt.counted)
			}
			if windows := f.windows.Windows(); len(windows) != 1 || !windows[0].Closed {
				t.Fatalf("resource windows = %+v, want the one opened closed", windows)
			}
		})
	}
}

// TestStoppingAShimNoStartTookUpDrawsNothing is the undo of a create that
// failed before its session started, perhaps before the roster carried it.
func TestStoppingAShimNoStartTookUpDrawsNothing(t *testing.T) {
	// Arrange.
	f := arrangeFailedStart(t)
	ws := f.workspace("w1")
	if err := f.fleet.SpawnAhead(createContext(shimlife.StartCreate), ws.ID); err != nil {
		t.Fatalf("SpawnAhead: %v", err)
	}

	// Act.
	err := f.fleet.Stop(shimlife.WithStandDown(context.Background(), shimlife.StandDownReplaced), ws.ID, true)

	// Assert.
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if len(f.client.kills) != 1 || f.fleet.Held(ws.ID) || len(f.links.links) != 0 || len(f.hostPublished) != 0 {
		t.Fatalf("kills = %d, held = %t, links drawn = %v, host views = %v; want the shim gone and nothing drawn",
			len(f.client.kills), f.fleet.Held(ws.ID), f.links.links, f.hostPublished)
	}
	if windows := f.windows.Windows(); len(windows) != 1 || !windows[0].Closed {
		t.Fatalf("resource windows = %+v, want the one opened closed", windows)
	}
}

// TestAShimSpawnedAheadEndsItsWindowHoweverItIsLetGo covers what takes the held
// shim from the fleet before its create starts a session on it.
func TestAShimSpawnedAheadEndsItsWindowHoweverItIsLetGo(t *testing.T) {
	tests := []struct {
		name  string
		letGo func(f *fleetFixture, ws ids.WorkspaceID) error
	}{
		{name: "its process died", letGo: func(f *fleetFixture, ws ids.WorkspaceID) error {
			f.client.reaped = true
			f.fleet.retireReaped(ws)
			return nil
		}},
		{name: "its workspace went to a successor", letGo: func(f *fleetFixture, ws ids.WorkspaceID) error {
			_, err := f.fleet.HandOver(ws)
			return err
		}},
		{name: "another shim was installed in its place", letGo: func(f *fleetFixture, ws ids.WorkspaceID) error {
			f.client.reaped = true
			return f.fleet.Install(context.Background(), ws, &fakeClient{pid: 4343})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := arrangeFailedStart(t)
			ws := f.workspace("w1")
			if err := f.fleet.SpawnAhead(createContext(shimlife.StartCreate), ws.ID); err != nil {
				t.Fatalf("SpawnAhead: %v", err)
			}
			if windows := f.windows.Windows(); len(windows) != 1 || windows[0].Closed {
				t.Fatalf("resource windows = %+v, want one open over the held shim", windows)
			}

			// Act.
			err := tt.letGo(f, ws.ID)

			// Assert.
			if err != nil {
				t.Fatalf("let go: %v", err)
			}
			if windows := f.windows.Windows(); len(windows) != 1 || !windows[0].Closed {
				t.Fatalf("resource windows = %+v, want the one opened closed", windows)
			}
			if ahead := f.fleet.takeAhead(ws.ID); ahead != nil {
				t.Fatalf("takeAhead = %v, want no start timed from a shim that was let go", ahead)
			}
		})
	}
}

// TestAShimSpawnedAheadDrawsNothing pins that a workspace the roster does not
// carry yet has nothing pushed for it, whether its shim comes up or not.
func TestAShimSpawnedAheadDrawsNothing(t *testing.T) {
	tests := []struct {
		name     string
		spawnErr error
	}{
		{name: "one that came up"},
		{name: "one that did not", spawnErr: errors.New("no such bundle")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := arrangeFailedStart(t)
			ws := f.workspace("w1")
			f.supervisor.spawnErr = tt.spawnErr

			// Act.
			err := f.fleet.SpawnAhead(createContext(shimlife.StartCreate), ws.ID)

			// Assert.
			if (err == nil) != (tt.spawnErr == nil) {
				t.Fatalf("SpawnAhead = %v, want %v", err, tt.spawnErr)
			}
			if len(f.bringUps) != 0 || len(f.vendorStarts) != 0 || len(f.sessionsUp) != 0 {
				t.Fatalf("bring-ups %v, vendor starts %v, sessions up %v; want nothing drawn", f.bringUps, f.vendorStarts, f.sessionsUp)
			}
			if len(f.links.links) != 0 || len(f.footer.startFailed) != 0 || len(f.db.dbFaults) != 0 || len(f.hostPublished) != 0 {
				t.Fatalf("links %v, failure lines %v, faults %v, host views %v; want nothing drawn", f.links.links, f.footer.startFailed, f.db.dbFaults, f.hostPublished)
			}
		})
	}
}

func TestAStartIsTimedFromTheShimSpawnedAheadOfIt(t *testing.T) {
	// Arrange: the spawn takes 200ms, and the create 300ms more before it starts
	// the session.
	f := arrangeFailedStart(t)
	ws := f.workspace("w1")
	spawned := f.supervisor.onSpawn
	f.supervisor.onSpawn = func() {
		spawned()
		f.clock.Advance(200 * time.Millisecond)
	}
	if err := f.fleet.SpawnAhead(createContext(shimlife.StartCreate), ws.ID); err != nil {
		t.Fatalf("SpawnAhead: %v", err)
	}
	f.clock.Advance(300 * time.Millisecond)

	// Act.
	if err := f.fleet.Start(createContext(shimlife.StartCreate), ws.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Assert.
	took := map[string]float64{}
	for _, o := range f.restarts.Of(restarttiming.SessionStart) {
		took[o.Phase()] = o.Seconds()
	}
	if took["shim"] != 0.2 || took["total"] != 0.5 {
		t.Fatalf("phases = %v, want the shim's 0.2s and a total of 0.5s", took)
	}
	if want := []string{"w1 create ok"}; !slices.Equal(f.shimLife.starts, want) {
		t.Fatalf("shim starts = %v, want the one start %v", f.shimLife.starts, want)
	}
}

func TestOnlyTheFirstStartIsTimedFromTheSpawnAhead(t *testing.T) {
	// Arrange.
	f := arrangeFailedStart(t)
	ws := f.workspace("w1")
	if err := f.fleet.SpawnAhead(createContext(shimlife.StartCreate), ws.ID); err != nil {
		t.Fatalf("SpawnAhead: %v", err)
	}

	// Act.
	first, second := f.fleet.takeAhead(ws.ID), f.fleet.takeAhead(ws.ID)

	// Assert.
	if first == nil || second != nil {
		t.Fatalf("takeAhead = %v then %v, want the spawn once", first, second)
	}
}

func TestTakeAheadAnswersNothingForAWorkspaceWithNoShim(t *testing.T) {
	// Arrange / Act / Assert.
	if ahead := newFleetFixture(t).fleet.takeAhead("w1"); ahead != nil {
		t.Fatalf("takeAhead = %v, want nothing", ahead)
	}
}

func TestASpawnAheadThatFailsIsTimedAsTheFailedStartItIs(t *testing.T) {
	tests := []struct {
		cause shimlife.StartCause
		want  []string
	}{
		{shimlife.StartCreate, []string{"shim/fresh/failed", "total/fresh/failed"}},
		{shimlife.StartFork, []string{"shim/resume/failed", "total/resume/failed"}},
	}
	for _, tt := range tests {
		t.Run(string(tt.cause), func(t *testing.T) {
			// Arrange.
			f := arrangeFailedStart(t)
			ws := f.workspace("w1")
			f.supervisor.spawnErr = errors.New("no such bundle")

			// Act.
			err := f.fleet.SpawnAhead(createContext(tt.cause), ws.ID)

			// Assert.
			if refusal, refused := AsRefusal(err); !refused || refusal.Arm != ArmSpawnFailed {
				t.Fatalf("SpawnAhead = %v, want the spawn_failed refusal", err)
			}
			if got := sessionSteps(&f.restarts); !slices.Equal(got, tt.want) {
				t.Fatalf("phases = %v, want %v", got, tt.want)
			}
			if want := []string{"w1 " + string(tt.cause) + " failed"}; !slices.Equal(f.shimLife.starts, want) {
				t.Fatalf("shim starts = %v, want %v", f.shimLife.starts, want)
			}
			if f.fleet.Held(ws.ID) {
				t.Fatal("a shim that did not come up is held")
			}
		})
	}
}

// TestASpawnAheadStampsTheIdentityItsStartWillKeep: a fork's session row names
// its host identity already, which its start keeps; a new conversation is
// minted one, whatever its row says.
func TestASpawnAheadStampsTheIdentityItsStartWillKeep(t *testing.T) {
	tests := []struct {
		cause shimlife.StartCause
		keeps bool
	}{{shimlife.StartFork, true}, {shimlife.StartCreate, false}}
	for _, tt := range tests {
		t.Run(string(tt.cause), func(t *testing.T) {
			// Arrange.
			f := arrangeFailedStart(t)
			ws := f.workspace("w1")
			f.db.sessions[ws.ID] = sessionstate.Session{Workspace: ws.ID, HostSessionID: "host-1"}

			// Act.
			if err := f.fleet.SpawnAhead(createContext(tt.cause), ws.ID); err != nil {
				t.Fatalf("SpawnAhead: %v", err)
			}

			// Assert.
			stamped := f.supervisor.spawns[0].SessionID
			if (stamped == "host-1") != tt.keeps || stamped == "" {
				t.Fatalf("the shim is stamped %q, want the row's identity kept: %t", stamped, tt.keeps)
			}
		})
	}
}

func TestASpawnAheadThatCannotReadItsFactsSaysSoAndSpawnsNothing(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(f *fleetFixture)
		message string
	}{
		{name: "the workspace", arrange: func(f *fleetFixture) { f.db.workspaceErr = errFake },
			message: "could not read the workspace to spawn its shim ahead of its session"},
		{name: "its log sink", arrange: func(f *fleetFixture) { f.log.workspaceErr = errFake },
			message: "could not resolve the log sink of a workspace whose shim is spawned ahead of its session"},
		{name: "its session record", arrange: func(f *fleetFixture) { f.db.sessionErr = errFake },
			message: "could not read the session record to spawn a shim ahead of its session"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := arrangeFailedStart(t)
			ws := f.workspace("w1")
			tt.arrange(f)

			// Act.
			err := f.fleet.SpawnAhead(createContext(shimlife.StartCreate), ws.ID)

			// Assert.
			if !errors.Is(err, errFake) || f.supervisor.spawnAttempts != 0 {
				t.Fatalf("SpawnAhead = %v after %d spawns, want the read's failure and none", err, f.supervisor.spawnAttempts)
			}
			record, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opBringUp, Message: tt.message})
			if !ok || record.Context[dlog.KeyWorkspaceID] != "w1" || !strings.Contains(record.Context["cause"].(string), errFake.Error()) {
				t.Fatalf("records = %+v, want the failure at error with its workspace and cause", f.log.logger.Records())
			}
		})
	}
}

func TestASpawnAheadOfAWorkspaceBeingForgottenSpawnsNothing(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	f.fleet.mu.Lock()
	f.fleet.fenced[ws.ID] = true
	f.fleet.mu.Unlock()

	// Act.
	err := f.fleet.SpawnAhead(createContext(shimlife.StartCreate), ws.ID)

	// Assert.
	if !errors.Is(err, ErrWorkspaceForgotten) || f.supervisor.spawnAttempts != 0 {
		t.Fatalf("SpawnAhead = %v after %d spawns, want ErrWorkspaceForgotten and none", err, f.supervisor.spawnAttempts)
	}
}

func TestASpawnAheadRecordsTheShimItHolds(t *testing.T) {
	// Arrange.
	f := arrangeFailedStart(t)
	ws := f.workspace("w1")

	// Act.
	if err := f.fleet.SpawnAhead(createContext(shimlife.StartCreate), ws.ID); err != nil {
		t.Fatalf("SpawnAhead: %v", err)
	}

	// Assert.
	record, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opBringUp, Message: saidSpawnedAhead})
	if !ok || record.Context["shim_pid"] != 4242 || record.Context["took_ms"] != int64(0) || record.Context[dlog.KeyWorkspaceID] != "w1" {
		t.Fatalf("records = %+v, want the held shim's pid and time", f.log.logger.Records())
	}
}

func TestASpawnAheadThatFindsAShimAlreadyListeningPanics(t *testing.T) {
	// Arrange: something holds the lock and listens, for a workspace that is
	// only now being created.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	f.probeState, f.socketState = sessionlock.StateHeld, shimsocket.StateLive
	defer func() {
		// Assert: the shim is held, so the create's undo finds it and stops it.
		if r := recover(); r == nil || !strings.Contains(r.(string), "is being created") {
			t.Fatalf("recovered %v, want the invariant's panic", r)
		}
		if !f.fleet.Held(ws.ID) {
			t.Fatal("the shim is not held, so no undo can stop it")
		}
		if windows := f.windows.Windows(); len(windows) != 1 || !windows[0].Closed {
			t.Fatalf("resource windows = %+v, want the one opened closed", windows)
		}
	}()

	// Act.
	_ = f.fleet.SpawnAhead(createContext(shimlife.StartCreate), ws.ID)
}

// aheadOf is a verbs whose fleet is SESSIONS, for the create's hold alone.
func aheadOf(sessions *fakeSessions) *verbs {
	return &verbs{deps: Deps{Sessions: sessions}}
}

func TestAnAbandonedSpawnHasEndedWhenAbandonReturns(t *testing.T) {
	// Arrange: the spawn ends only by its context.
	sessions := newFakeSessions()
	sessions.aheadEntered, sessions.aheadHold = make(chan ids.WorkspaceID, 1), make(chan struct{})
	ahead := aheadOf(sessions).spawnShimAhead(context.Background(), "w1")
	<-sessions.aheadEntered
	cause := errors.New("the create failed")

	// Act.
	err := ahead.abandon(cause)

	// Assert.
	if err != cause {
		t.Fatalf("abandon = %v, want the create's own failure alone", err)
	}
	select {
	case <-ahead.done:
	default:
		t.Fatal("abandon returned while the spawn still ran")
	}
}

func TestAnAbandonedSpawnsPanicIsNotLost(t *testing.T) {
	// Arrange.
	sessions := newFakeSessions()
	sessions.aheadPanic = "a spawn invariant"
	ahead := aheadOf(sessions).spawnShimAhead(context.Background(), "w1")
	spawned := ahead.await()
	other := errors.New("the create failed")
	tests := []struct {
		name  string
		cause error
		want  []error
	}{
		{name: "of a create that failed of something else", cause: other, want: []error{other, spawned}},
		{name: "of the create it failed", cause: spawned, want: []error{spawned}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			err := ahead.abandon(tt.cause)

			// Assert.
			for _, want := range tt.want {
				if !errors.Is(err, want) {
					t.Errorf("abandon = %v, want it to hold %v", err, want)
				}
			}
			if strings.Count(err.Error(), "a spawn invariant") != 1 {
				t.Errorf("abandon = %q, want the panic said once", err)
			}
		})
	}
}
