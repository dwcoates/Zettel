package rollout

import (
	"context"
	"slices"
	"sync"
	"testing"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/lastdaemon/lastdaemontest"
	"zettel/daemon/internal/sessionlock"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/workspacestate"
)

// anotherElder is the older daemon that outlives elderInstance.
const anotherElder = ids.InstanceID("another")

// tookEndedMerges is the record of an ended daemon's merges taken here, the last
// act of taking over what it served.
const tookEndedMerges = "took the merges of what a daemon that has ended still served, once its shims were adopted"

// leftDB is a state database whose reads and writes of what an ended daemon
// left can fail.
type leftDB struct {
	State
	releaseErr, othersErr, foreignErr, servingOfErr error
	workspaceErr, leaseErr, strandedErr             error
	// foreign, when set, are the leases other daemons left.
	foreign []sessionstate.Lease
	// queues, when set, are the merge queues read.
	queues    map[mergestate.RepoKey][]mergestate.MergeQueueEntry
	queuesErr error
	// releasedLeases are the foreign leases released, by a proof;
	// releaseLeaseErr fails each release.
	releasedLeases  []ids.LeaseID
	releaseLeaseErr error
	// leaseNotLeft answers each release as the store does for a lease no other
	// daemon left standing any more.
	leaseNotLeft bool
	// moves are the moves owed; movesErr fails every read of them.
	moves    []workspacestate.OwedMove
	movesErr error
}

func (d *leftDB) AllMergeQueues(ctx context.Context) (map[mergestate.RepoKey][]mergestate.MergeQueueEntry, error) {
	if d.queuesErr != nil || d.queues != nil {
		return d.queues, d.queuesErr
	}
	return d.State.AllMergeQueues(ctx)
}

func (d *leftDB) ReleaseForeignLease(_ context.Context, lease sessionstate.Lease, proof lastdaemon.Departed) (bool, error) {
	switch {
	case !proof.Proven():
		return false, lastdaemon.ErrUnproven
	case d.releaseLeaseErr != nil:
		return false, d.releaseLeaseErr
	case d.leaseNotLeft:
		return false, nil
	}
	d.releasedLeases = append(d.releasedLeases, lease.ID)
	return true, nil
}

func (d *leftDB) OwedMoves(context.Context) ([]workspacestate.OwedMove, error) {
	return d.moves, d.movesErr
}

func (d *leftDB) OwedMoveOf(_ context.Context, ws ids.WorkspaceID) (workspacestate.OwedMove, bool, error) {
	for _, m := range d.moves {
		if m.Workspace == ws {
			return m, true, d.movesErr
		}
	}
	return workspacestate.OwedMove{}, false, d.movesErr
}

func (d *leftDB) ReleaseEndedServing(ctx context.Context, ended lastdaemon.Ended) ([]sessionstate.ServingRelease, error) {
	if d.releaseErr != nil {
		return nil, d.releaseErr
	}
	return d.State.ReleaseEndedServing(ctx, ended)
}

func (d *leftDB) ServedByOthers(ctx context.Context, self ids.InstanceID) ([]sessionstate.ServingRelease, error) {
	if d.othersErr != nil {
		return nil, d.othersErr
	}
	return d.State.ServedByOthers(ctx, self)
}

func (d *leftDB) ForeignLeases(ctx context.Context) ([]sessionstate.Lease, error) {
	if d.foreignErr != nil {
		return nil, d.foreignErr
	}
	if d.foreign != nil {
		return slices.Clone(d.foreign), nil
	}
	return d.State.ForeignLeases(ctx)
}

func (d *leftDB) Lease(ctx context.Context, ws ids.WorkspaceID) (sessionstate.Lease, bool, error) {
	if d.leaseErr != nil {
		return sessionstate.Lease{}, false, d.leaseErr
	}
	return d.State.Lease(ctx, ws)
}

func (d *leftDB) ReleaseStrandedHold(ctx context.Context, hold ids.LeaseID, daemon ids.InstanceID, gone lastdaemon.Departed) (bool, error) {
	if d.strandedErr != nil {
		return false, d.strandedErr
	}
	return d.State.ReleaseStrandedHold(ctx, hold, daemon, gone)
}

func (d *leftDB) ServingOf(ctx context.Context, all []ids.WorkspaceID) (map[ids.WorkspaceID]*ids.InstanceID, error) {
	if d.servingOfErr != nil {
		return nil, d.servingOfErr
	}
	return d.State.ServingOf(ctx, all)
}

func (d *leftDB) Workspace(ctx context.Context, ws ids.WorkspaceID) (workspacestate.Workspace, error) {
	if d.workspaceErr != nil {
		return workspacestate.Workspace{}, d.workspaceErr
	}
	return d.State.Workspace(ctx, ws)
}

// newLeft is a harness over a state database whose leavings DB arranges.
func newLeft(t *testing.T, db *leftDB, adjust ...func(*Deps)) *harness {
	t.Helper()
	return newHarness(t, append([]func(*Deps){func(d *Deps) { db.State = d.DB; d.DB = db }}, adjust...)...)
}

// besideAnother runs elderInstance until END is called and anotherElder until
// the test ends, over DB.
func besideAnother(t *testing.T, db *leftDB) (h *harness, end func()) {
	t.Helper()
	another, ended := make(chan struct{}), make(chan struct{})
	end = sync.OnceFunc(func() { close(ended) })
	h = newFileHarness(t, func(d *Deps) { db.State = d.DB; d.DB = db }, withLocks(t, lastdaemontest.Locks{
		LivingFunc: func() ([]string, error) { return []string{string(anotherElder), string(elderInstance)}, nil },
		AwaitFunc: func(ctx context.Context, elders []string) error {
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
		},
	}))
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
	leaveHold(t, h, left, sessionstate.HolderRestart)
	kept := leaveHold(t, h, others, sessionstate.HolderRestart)
	takeOver(h)
	wantServing(t, h, left, elderInstance)

	// Act
	end()
	awaitRecord(t, h, opReleaseGone, tookEndedMerges)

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
	h.c.takeOverEnded(lastdaemontest.Ended(t, string(elderInstance)), nil)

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
	h.c.takeOverEnded(lastdaemontest.Ended(t, string(elderInstance)), nil)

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
	h := newHarness(t, withElder(t, ended))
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
	done := make(chan struct{})

	// Act
	go func() {
		defer close(done)
		h.c.afterElders(foundBesideElder(t, nil), true, nil)
	}()
	awaitRecord(t, h, opAdopt, "this daemon is handing over itself, so what only the last daemon may do is the newest daemon's")

	// Assert
	wantServing(t, h, newest, "the-newest")
	h.c.abandonHandover(context.Background(), slot, nil, errFake)
	<-done
}

// A handover that begins between the duties and the rest of the last daemon's
// work leaves that rest to the newest daemon.
func TestTheRestOfTheLastDaemonsWorkWaitsForAHandoverThatBeganMeanwhile(t *testing.T) {
	// Arrange: the merge queue is told once the duties are done, before the rest.
	h := newHarness(t)
	sealed := make(chan *handoverSlot, 1)
	h.merges.widened = sync.OnceFunc(func() {
		slot := &handoverSlot{sealed: true}
		h.c.mu.Lock()
		h.c.handover = slot
		h.c.unlock()
		sealed <- slot
	})
	done := make(chan struct{})

	// Act
	go func() {
		defer close(done)
		h.c.afterElders(foundBesideElder(t, nil), true, nil)
	}()
	awaitRecord(t, h, opAdopt, "this daemon began handing over itself while it did the last daemon's work, so the rest of it is the newest daemon's")

	// Assert
	if calls := h.merges.called(); slices.Contains(calls, "displaced proven=true") || slices.Contains(calls, "review") {
		t.Fatalf("merge calls = %v during the handover, want neither the displaced turns nor the queues taken", calls)
	}
	h.c.abandonHandover(context.Background(), <-sealed, nil, errFake)
	<-done
	if calls := h.merges.called(); !slices.Contains(calls, "displaced proven=true") || !slices.Contains(calls, "review") {
		t.Fatalf("merge calls = %v once the handover was abandoned, want both", calls)
	}
}

func TestWhatAnEndedDaemonLeftIsNotTakenOverByADaemonThatEnds(t *testing.T) {
	// Arrange
	lifetime, end := context.WithCancel(context.Background())
	h := newHarness(t, func(d *Deps) { d.Lifetime = lifetime })
	left := servedBy(t, h, elderInstance)
	sealedFor(t, h)
	end()

	// Act
	h.c.takeOverEnded(lastdaemontest.Ended(t, string(elderInstance)), nil)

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
			act: func(h *harness, _ ids.WorkspaceID) {
				h.c.takeOverEnded(lastdaemontest.Ended(t, string(elderInstance)), nil)
			},
			op: opReleaseGone, message: "could not release the serving rows naming a daemon that has ended; they wait until every older daemon has ended", wantServingBy: elderInstance},
		{name: "the rows cannot be read at the takeover", db: leftDB{othersErr: errFake},
			act: func(h *harness, _ ids.WorkspaceID) { h.c.takeOverEarlierEnded(nil, nil) },
			op:  opReleaseGone, message: "could not read which serving rows name daemons that have ended; they wait until every older daemon has ended", wantServingBy: elderInstance},
		{name: "the workspace cannot be read", db: leftDB{workspaceErr: errFake},
			act: func(h *harness, _ ids.WorkspaceID) {
				h.c.takeOverEnded(lastdaemontest.Ended(t, string(elderInstance)), nil)
			},
			op: opOrphans, message: "could not read a workspace an ended daemon still served; its shim is left running unserved"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db := tt.db
			h := newLeft(t, &db)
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

// THE MERGES OF WHAT AN ENDED DAEMON SERVED ARE TAKEN AFTER ITS SHIMS ARE: a
// merge resumed with no session here to await returned to line while its turn
// still ran. Neither the takeover's review nor the one the daemon's end brings
// may take them up before.
func TestAnEndedDaemonsMergesAreTakenOnceItsShimIsAdopted(t *testing.T) {
	tests := []struct {
		name string
		// servedBy ended before the takeover, or ends when ELDERENDS says so.
		servedBy  ids.InstanceID
		elderEnds bool
	}{
		{name: "it had ended before the takeover", servedBy: "a-dead-instance"},
		{name: "it ends after the takeover", servedBy: elderInstance, elderEnds: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the shim's adoption is held until the reviews have run.
			h, end := besideAnother(t, &leftDB{})
			left := servedBy(t, h, tt.servedBy)
			adopting, adopt := make(chan bool, 1), make(chan struct{})
			h.fleet.onAdopt = func(ws ids.WorkspaceID) {
				adopting <- h.c.adoptionHandsMerges(ws)
				<-adopt
			}
			h.c.mu.Lock()
			h.c.enterJoiningLocked()
			h.c.mu.Unlock()

			// Act
			h.c.becomeIncumbent(nil)
			if tt.elderEnds {
				end()
			}
			leftToTheAdoption := <-adopting
			before := h.merges.called()
			close(adopt)
			awaitRecord(t, h, opReleaseGone, tookEndedMerges)

			// Assert
			if !leftToTheAdoption || slices.Contains(before, "adopt "+string(left)) {
				t.Fatalf("left to the adoption = %v with merge calls %v, want its merges taken by nothing while its shim is being adopted", leftToTheAdoption, before)
			}
			if got := h.merges.called(); !slices.Contains(got, "adopt "+string(left)) || h.c.adoptionHandsMerges(left) {
				t.Fatalf("merge calls = %v, want the workspace's merges taken once its shim was adopted", got)
			}
		})
	}
}

// A queue review running while an ended daemon's merges are being taken leaves
// them to that take: taken up by both, an admitted merge is resumed twice.
func TestAnEndedDaemonsMergesAreLeftOutOfAReviewWhileTheyAreTaken(t *testing.T) {
	// Arrange: the take is held inside AdoptWorkspace.
	h := newHarness(t)
	left := servedBy(t, h, elderInstance)
	h.c.mu.Lock()
	h.c.markRecoveringLocked(left, elderInstance)
	h.c.mu.Unlock()
	h.merges.adopting = make(chan ids.WorkspaceID, 1)
	h.merges.release = make(chan struct{})
	release := sync.OnceFunc(func() { close(h.merges.release) })
	t.Cleanup(release)
	taken := make(chan struct{})

	// Act
	go func() {
		defer close(taken)
		h.c.takeOverEnded(lastdaemontest.Ended(t, string(elderInstance)), nil)
	}()
	<-h.merges.adopting
	during := h.c.adoptionHandsMerges(left)
	release()
	<-taken

	// Assert
	if !during || h.c.adoptionHandsMerges(left) {
		t.Fatalf("left out of a review while taken = %v and after = %v, want true and false", during, h.c.adoptionHandsMerges(left))
	}
}

// ROWS THAT CANNOT BE RELEASED leave the merges to the review that follows every
// older daemon's end.
func TestAnEndedDaemonsMergesAreLeftToTheLaterReviewWhenItsRowsStand(t *testing.T) {
	// Arrange
	h := newHarness(t, func(d *Deps) { d.DB = &leftDB{State: d.DB, releaseErr: errFake} })
	left := servedBy(t, h, elderInstance)
	h.c.mu.Lock()
	h.c.markRecoveringLocked(left, elderInstance)
	h.c.mu.Unlock()

	// Act
	h.c.takeOverEnded(lastdaemontest.Ended(t, string(elderInstance)), nil)

	// Assert
	if got := h.merges.called(); !slices.Equal(got, []string{"review"}) || !h.c.adoptionHandsMerges(left) {
		t.Fatalf("merge calls = %v and left out of the review = %v, want them left out until every older daemon has ended", got, h.c.adoptionHandsMerges(left))
	}
}

func TestTheQueuesAreReviewedAgainOnceEveryOlderDaemonHasEnded(t *testing.T) {
	// Arrange: rows that could not be released left a workspace's merges marked.
	h := newHarness(t)
	ws, _ := h.workspace(t)
	h.c.mu.Lock()
	h.c.markRecoveringLocked(ws, elderInstance)
	h.c.mu.Unlock()

	// Act
	h.c.afterElders(foundBesideElder(t, nil), true, nil)

	// Assert
	if got := h.merges.called(); !slices.Contains(got, "review") || h.c.adoptionHandsMerges(ws) {
		t.Fatalf("merge calls = %v and left out of the review = %v, want every queue reviewed whole", got, h.c.adoptionHandsMerges(ws))
	}
}

// NOTHING ANOTHER DAEMON MAY HOLD IS TOUCHED WITHOUT A PROOF: a zero one, which
// a caller that skipped its look holds, is refused at ERROR.
func TestNothingAnotherDaemonHoldsIsTouchedWithoutAProof(t *testing.T) {
	tests := []struct {
		name string
		act  func(h *harness, ws ids.WorkspaceID)
	}{
		{name: "its shims are not adopted", act: func(h *harness, _ ids.WorkspaceID) { h.c.recoverOrphans(lastdaemon.Last{}, &sync.WaitGroup{}, nil) }},
		{name: "one shim is not adopted", act: func(h *harness, ws ids.WorkspaceID) {
			h.c.recoverOrphan(context.Background(), lastdaemon.Ended{}, ws, nil)
		}},
		{name: "its unfinished handovers are not taken", act: func(h *harness, _ ids.WorkspaceID) {
			h.c.adoptStragglers(lastdaemon.Last{}, &sync.WaitGroup{}, nil)
		}},
		{name: "its holds are not released", act: func(h *harness, ws ids.WorkspaceID) {
			h.c.releaseLeasesLeftBy(context.Background(), lastdaemon.Ended{}, []ids.WorkspaceID{ws}, nil)
		}},
		{name: "no hold on what nobody serves is released", act: func(h *harness, _ ids.WorkspaceID) {
			h.c.releaseStrandedHolds(context.Background(), holdsOf{gone: lastdaemon.Last{}}, nil)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newFileHarness(t)
			ws := servedBy(t, h, elderInstance)
			hold := leaveHold(t, h, ws, sessionstate.HolderRestart)

			// Act
			tt.act(h, ws)

			// Assert
			wantServing(t, h, ws, elderInstance)
			wantHold(t, h, ws, hold)
			if got := h.fleet.Adoptions(); len(got) != 0 {
				t.Fatalf("adoptions = %v, want none", got)
			}
			if !loggedError(h.log, opAdopt, "refused to touch what another daemon may hold, with no proof that it has ended") {
				t.Fatalf("records = %+v, want the refusal at ERROR", records(h.log, opAdopt))
			}
		})
	}
}

func TestARowWhoseDaemonIsNotProvenEndedIsLeftAsItIs(t *testing.T) {
	// Arrange
	h := newHarness(t, withLocks(t, lastdaemontest.Locks{
		RunningFunc: func(string) (bool, error) { return false, errFake },
	}))
	left := servedBy(t, h, elderInstance)

	// Act
	h.c.takeOverEarlierEnded(nil, nil)
	h.c.elderEnds.Wait()

	// Assert
	wantServing(t, h, left, elderInstance)
	if !loggedError(h.log, opReleaseGone, "a daemon a serving row names is not proven to have ended; its rows wait until every older daemon has ended") {
		t.Fatalf("records = %+v, want the unproven end at ERROR", records(h.log, opReleaseGone))
	}
}

// ONE DAEMON'S END RELEASES ONLY WHAT HOLDS THE WORKSPACES IT SERVED, and only
// the kinds no other running daemon may have taken there.
func TestAnEndedDaemonsLeasesAreReleasedInTheWorkspacesItServed(t *testing.T) {
	tests := []struct {
		name   string
		holder sessionstate.LeaseHolder
		// servedBy is who serves the workspace now, nobody when empty.
		servedBy ids.InstanceID
		// elsewhere puts the lease on a workspace the ended daemon did not serve.
		elsewhere, released bool
	}{
		{name: "a handover's hold", holder: sessionstate.HolderRestart, released: true},
		{name: "a park's lease", holder: sessionstate.HolderHibernate, released: true},
		{name: "a park's lease, once this daemon serves the workspace", holder: sessionstate.HolderHibernate, servedBy: selfInstance, released: true},
		{name: "a park's lease, once a newer daemon serves the workspace", holder: sessionstate.HolderHibernate, servedBy: "the-newest"},
		{name: "a finish's lease", holder: sessionstate.HolderFinish, released: true},
		{name: "a drain's lease, which another older daemon may hold", holder: sessionstate.HolderDrain},
		{name: "a merge's lease, which its resume adopts", holder: sessionstate.HolderMerge},
		{name: "a hold on a workspace it did not serve", holder: sessionstate.HolderRestart, elsewhere: true},
		{name: "a park's lease on a workspace it did not serve", holder: sessionstate.HolderHibernate, elsewhere: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newFileHarness(t)
			ws, _ := h.workspace(t)
			if err := h.db.ReleaseServing(context.Background(), ws, selfInstance); err != nil {
				t.Fatalf("ReleaseServing: %v", err)
			}
			if tt.servedBy != "" {
				if err := h.db.ClaimServing(context.Background(), ws, tt.servedBy); err != nil {
					t.Fatalf("ClaimServing: %v", err)
				}
			}
			want := leaveHold(t, h, ws, tt.holder)
			served := []ids.WorkspaceID{ws}
			if tt.elsewhere {
				served = []ids.WorkspaceID{"another"}
			}
			if tt.released {
				want = ""
			}

			// Act
			h.c.releaseLeasesLeftBy(context.Background(), lastdaemontest.Ended(t, string(elderInstance)), served, nil)

			// Assert
			wantHold(t, h, ws, want)
		})
	}
}

func TestAnEndedDaemonsLeasesThatCannotBeJudgedAreRecorded(t *testing.T) {
	tests := []struct {
		name    string
		db      leftDB
		message string
	}{
		{name: "the leases cannot be read", db: leftDB{foreignErr: errFake}, message: "could not read the leases an ended daemon may have left; they stand until every older daemon has ended"},
		{name: "who serves cannot be read", db: leftDB{servingOfErr: errFake}, message: "could not read who serves the workspaces under a lease an ended daemon may have left; the leases stand until every older daemon has ended"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db := tt.db
			h := newFileHarness(t, func(d *Deps) { db.State = d.DB; d.DB = &db })
			ws, _ := h.workspace(t)
			hold := leaveHold(t, h, ws, sessionstate.HolderHibernate)

			// Act
			h.c.releaseLeasesLeftBy(context.Background(), lastdaemontest.Ended(t, string(elderInstance)), []ids.WorkspaceID{ws}, nil)

			// Assert
			if !loggedError(h.log, opDeadLeases, tt.message) {
				t.Fatalf("records = %+v, want the failure at ERROR", records(h.log, opDeadLeases))
			}
			wantHold(t, h, ws, hold)
		})
	}
}
