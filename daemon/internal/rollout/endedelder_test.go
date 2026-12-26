package rollout

import (
	"context"
	"slices"
	"sync"
	"testing"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/sessionlock"
	"zettel/daemon/internal/wsm"
)

// anotherElder is the older daemon that outlives elderInstance.
const anotherElder = ids.InstanceID("another")

// leftDB is a state database whose reads and writes of what an ended daemon
// left can fail.
type leftDB struct {
	wsm.DB
	releaseErr, othersErr, foreignErr, servingOfErr error
	workspaceErr, leaseErr, strandedErr             error
}

func (d *leftDB) ReleaseEndedServing(ctx context.Context, ended ids.InstanceID) ([]wsm.ServingRelease, error) {
	if d.releaseErr != nil {
		return nil, d.releaseErr
	}
	return d.DB.ReleaseEndedServing(ctx, ended)
}

func (d *leftDB) ServedByOthers(ctx context.Context, self ids.InstanceID) ([]wsm.ServingRelease, error) {
	if d.othersErr != nil {
		return nil, d.othersErr
	}
	return d.DB.ServedByOthers(ctx, self)
}

func (d *leftDB) ForeignLeases(ctx context.Context) ([]wsm.Lease, error) {
	if d.foreignErr != nil {
		return nil, d.foreignErr
	}
	return d.DB.ForeignLeases(ctx)
}

func (d *leftDB) Lease(ctx context.Context, ws ids.WorkspaceID) (wsm.Lease, bool, error) {
	if d.leaseErr != nil {
		return wsm.Lease{}, false, d.leaseErr
	}
	return d.DB.Lease(ctx, ws)
}

func (d *leftDB) ReleaseStrandedHold(ctx context.Context, hold ids.LeaseID, daemon ids.InstanceID, unserved bool) (bool, error) {
	if d.strandedErr != nil {
		return false, d.strandedErr
	}
	return d.DB.ReleaseStrandedHold(ctx, hold, daemon, unserved)
}

func (d *leftDB) ServingOf(ctx context.Context, all []ids.WorkspaceID) (map[ids.WorkspaceID]*ids.InstanceID, error) {
	if d.servingOfErr != nil {
		return nil, d.servingOfErr
	}
	return d.DB.ServingOf(ctx, all)
}

func (d *leftDB) Workspace(ctx context.Context, ws ids.WorkspaceID) (wsm.Workspace, error) {
	if d.workspaceErr != nil {
		return wsm.Workspace{}, d.workspaceErr
	}
	return d.DB.Workspace(ctx, ws)
}

// besideAnother runs elderInstance until END is called and anotherElder until
// the test ends, over DB.
func besideAnother(t *testing.T, db *leftDB) (h *harness, end func()) {
	t.Helper()
	another, ended := make(chan struct{}), make(chan struct{})
	end = sync.OnceFunc(func() { close(ended) })
	h = newFileHarness(t, func(d *Deps) {
		db.DB = d.DB
		d.DB = db
		d.LiveElders = func() ([]string, error) { return []string{string(elderInstance), string(anotherElder)}, nil }
		d.AwaitElders = func(ctx context.Context, elders []string) error {
			gone := another
			if slices.Equal(elders, []string{string(elderInstance)}) {
				gone = ended
			}
			select {
			case <-gone:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	})
	t.Cleanup(func() {
		end()
		close(another)
	})
	return h, end
}

// servedBy is a workspace whose shim runs with no client here and whose row
// names DAEMON.
func servedBy(t *testing.T, h *harness, daemon ids.InstanceID) ids.WorkspaceID {
	t.Helper()
	ws := orphan(t, h)
	if err := h.db.ClaimServing(context.Background(), ws, daemon); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}
	return ws
}

func wantServing(t *testing.T, h *harness, ws ids.WorkspaceID, want ids.InstanceID) {
	t.Helper()
	owner, err := h.db.Serving(context.Background(), ws)
	if err != nil {
		t.Fatalf("Serving: %v", err)
	}
	got := ids.InstanceID("")
	if owner != nil {
		got = *owner
	}
	if got != want {
		t.Fatalf("serving = %q, want %q", got, want)
	}
}

// 2026-12-23: an older daemon ended still serving workspaces while a third one
// ran, and their rows named it, their shims unserved and their prompts held.
func TestWhatAnElderStillServedIsTakenOverAtItsEndWhileAnotherRuns(t *testing.T) {
	// Arrange
	h, end := besideAnother(t, &leftDB{})
	left, others := servedBy(t, h, elderInstance), servedBy(t, h, anotherElder)
	leaveHold(t, h, left, wsm.HolderRestart)
	kept := leaveHold(t, h, others, wsm.HolderRestart)
	takeOver(h)
	wantServing(t, h, left, elderInstance)

	// Act
	end()
	awaitRecord(t, h, opReleaseGone, releasedHold)

	// Assert
	wantServing(t, h, left, selfInstance)
	wantServing(t, h, others, anotherElder)
	if got := h.fleet.Adoptions(); !slices.Equal(got, []ids.WorkspaceID{left}) {
		t.Fatalf("adoptions = %v, want only the shim the ended daemon left", got)
	}
	wantHold(t, h, left, "")
	wantHold(t, h, others, kept)
	awaitStanding(t, h, left, StandingOwned)
	if !h.c.adoptionHandsMerges(others) || h.c.adoptionHandsMerges(left) {
		t.Fatal("want the ended daemon's merges taken up here and the running one's left to it")
	}
}

// An older daemon that served nothing any more can still have held a merge
// queue's kernel lock at the takeover, and only its end gives it back.
func TestAnElderThatEndsServingNothingHasTheMergeQueuesOfferedAgain(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	h.c.takeOverEnded(elderInstance, nil)

	// Assert
	if got := h.merges.called(); !slices.Equal(got, []string{"review"}) {
		t.Fatalf("merge calls = %v, want one review of the queues", got)
	}
}

func TestQueuesThatCannotBeOfferedAgainAtAnEldersEndAreRecorded(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.merges.reviewErr = errFake

	// Act
	h.c.takeOverEnded(elderInstance, nil)

	// Assert
	if !loggedError(h.log, opAdopt, "the merge queues could not be read again once an older daemon ended; a queue whose lock it held waits for its next change") {
		t.Fatalf("records = %+v, want the failed review at ERROR", records(h.log, opAdopt))
	}
}

// 2026-12-23, daemon-decomposition: a daemon between the oldest and this one
// claimed the workspace being handed here, and ended without releasing it.
func TestAnAdoptionWaitingOnADaemonThatEndsGoesOnWhileAnotherRuns(t *testing.T) {
	// Arrange
	h, end := besideAnother(t, &leftDB{})
	ws, _ := h.workspace(t)
	if err := h.db.ClaimServing(context.Background(), ws, elderInstance); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}
	writeHandoverManifest(t, h, ws, Participants{Host: true})
	if err := h.c.Join(context.Background()); err != nil {
		t.Fatalf("Join: %v", err)
	}
	awaitRecord(t, h, opAdopt, "waiting for the incumbent to release serving ownership at freeness")
	h.c.becomeIncumbent(nil)

	// Act
	end()

	// Assert
	awaitStanding(t, h, ws, StandingOwned)
	wantServing(t, h, ws, selfInstance)
}

func TestATakeoverTakesOverWhatAnEarlierEndedDaemonServedBesideALiveElder(t *testing.T) {
	// Arrange
	h, _ := besideAnother(t, &leftDB{})
	left, others := servedBy(t, h, "a-dead-instance"), servedBy(t, h, anotherElder)
	sessionless := servedBy(t, h, "a-dead-instance")
	lockOf(t, h, sessionless, sessionlock.StateFree)

	// Act
	takeOver(h)

	// Assert
	wantServing(t, h, left, selfInstance)
	wantServing(t, h, others, anotherElder)
	if got := h.fleet.Adoptions(); !slices.Equal(got, []ids.WorkspaceID{left}) {
		t.Fatalf("adoptions = %v, want only the shim the ended daemon left", got)
	}
	wantServing(t, h, sessionless, "")
	if got := h.Settled(); !slices.Equal(got, []ids.WorkspaceID{left}) {
		t.Fatalf("settled = %v, want only the row whose shim was recovered", got)
	}
}

// A daemon handing over leaves an ended daemon's rows, and its successor's, as
// they are: its served set is listed already, and it is not the last daemon.
func TestADaemonHandingOverTakesOverNothingAnElderLeft(t *testing.T) {
	// Arrange
	ended := make(chan struct{})
	h := newHarness(t, withElder(ended))
	left := servedBy(t, h, elderInstance)
	takeOver(h)
	slot := sealedFor(t, h)
	newest := servedBy(t, h, "the-newest")

	// Act
	close(ended)
	awaitRecord(t, h, opAdopt, "this daemon is handing over itself, so what an ended daemon still served is the newest daemon's to take over")

	// Assert
	wantServing(t, h, left, elderInstance)
	wantServing(t, h, newest, "the-newest")
	if got := h.fleet.Adoptions(); len(got) != 0 {
		t.Fatalf("adoptions = %v, want none by a daemon handing over", got)
	}

	// Act: the handover is abandoned, so this daemon is the newest again.
	h.c.abandonHandover(context.Background(), slot, nil, errFake)
	<-h.c.eldersGoneSignal()

	// Assert
	wantServing(t, h, left, selfInstance)
}

// The last daemon's duties wait on this daemon's own handover too: they
// release every row naming another daemon, its successor's among them.
func TestTheLastDaemonsDutiesWaitForThisDaemonsOwnHandover(t *testing.T) {
	// Arrange
	h := newHarness(t)
	slot := sealedFor(t, h)
	newest := servedBy(t, h, "the-newest")
	h.c.deps.AwaitElders = func(context.Context, []string) error { return nil }
	done := make(chan struct{})

	// Act
	go func() {
		defer close(done)
		h.c.afterElders([]string{string(elderInstance)}, true, nil)
	}()
	awaitRecord(t, h, opAdopt, "this daemon is handing over itself, so what only the last daemon may do is the newest daemon's")

	// Assert
	wantServing(t, h, newest, "the-newest")
	h.c.abandonHandover(context.Background(), slot, nil, errFake)
	<-done
}

func TestWhatAnEndedDaemonLeftIsNotTakenOverByADaemonThatEnds(t *testing.T) {
	// Arrange
	lifetime, end := context.WithCancel(context.Background())
	h := newHarness(t, func(d *Deps) { d.Lifetime = lifetime })
	left := servedBy(t, h, elderInstance)
	sealedFor(t, h)
	end()

	// Act
	h.c.takeOverEnded(elderInstance, nil)

	// Assert
	wantServing(t, h, left, elderInstance)
	if got := h.merges.called(); len(got) != 0 {
		t.Fatalf("merge calls = %v, want the queues left to the next daemon", got)
	}
}

func TestWhatAnEndedDaemonLeftThatCannotBeTakenOverIsRecorded(t *testing.T) {
	tests := []struct {
		name          string
		db            leftDB
		act           func(h *harness, ws ids.WorkspaceID)
		op, message   string
		wantServingBy ids.InstanceID
	}{
		{name: "the release fails", db: leftDB{releaseErr: errFake},
			act: func(h *harness, _ ids.WorkspaceID) { h.c.takeOverEnded(elderInstance, nil) },
			op:  opReleaseGone, message: "could not release the serving rows naming a daemon that has ended; they wait until every older daemon has ended", wantServingBy: elderInstance},
		{name: "the rows cannot be read at the takeover", db: leftDB{othersErr: errFake},
			act: func(h *harness, _ ids.WorkspaceID) { h.c.takeOverEarlierEnded(nil, nil) },
			op:  opReleaseGone, message: "could not read which serving rows name daemons that have ended; they wait until every older daemon has ended", wantServingBy: elderInstance},
		{name: "the workspace cannot be read", db: leftDB{workspaceErr: errFake},
			act: func(h *harness, _ ids.WorkspaceID) { h.c.takeOverEnded(elderInstance, nil) },
			op:  opOrphans, message: "could not read a workspace an ended daemon still served; its shim is left running unserved"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db := tt.db
			h := newHarness(t, func(d *Deps) { db.DB = d.DB; d.DB = &db })
			ws := servedBy(t, h, elderInstance)

			// Act
			tt.act(h, ws)

			// Assert
			if !loggedError(h.log, tt.op, tt.message) {
				t.Fatalf("records = %+v, want %q at ERROR", records(h.log, tt.op), tt.message)
			}
			wantServing(t, h, ws, tt.wantServingBy)
			if got := h.fleet.Adoptions(); len(got) != 0 {
				t.Fatalf("adoptions = %v, want none", got)
			}
		})
	}
}
