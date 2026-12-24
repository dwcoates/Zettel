package rollout

import (
	"context"
	"slices"
	"sync"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/sessionlock"
	"zettel/daemon/internal/wsm"
)

// anotherElder is the older daemon that outlives elderInstance.
const anotherElder = ids.InstanceID("another")

// leftDB is a state database whose foreign leases are arranged and whose reads
// and writes of what an ended daemon left can fail.
type leftDB struct {
	wsm.DB
	foreign                                         []wsm.Lease
	releaseErr, othersErr, foreignErr, servingOfErr error
	workspaceErr                                    error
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

func (d *leftDB) ForeignLeases(context.Context) ([]wsm.Lease, error) {
	return d.foreign, d.foreignErr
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
	h = newHarness(t, func(d *Deps) {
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

// drainedHoldsOf answers each hold drained, by its workspace.
func drainedHoldsOf(h *harness) map[ids.WorkspaceID]ids.LeaseID {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := map[ids.WorkspaceID]ids.LeaseID{}
	for i, ws := range h.drained {
		if hold := h.drainedHolds[i]; hold != nil {
			out[ws] = *hold
		}
	}
	return out
}

func strandedHold(ws ids.WorkspaceID) wsm.Lease {
	return wsm.Lease{ID: "stranded", Workspace: ws, Holder: wsm.HolderRestart, Policy: wsm.PolicyHold}
}

// 2026-12-23: an older daemon ended still serving workspaces while a third one
// ran, and their rows named it, their shims unserved and their prompts held.
func TestWhatAnElderStillServedIsTakenOverAtItsEndWhileAnotherRuns(t *testing.T) {
	// Arrange
	db := &leftDB{}
	h, end := besideAnother(t, db)
	left, others := servedBy(t, h, elderInstance), servedBy(t, h, anotherElder)
	db.foreign = []wsm.Lease{strandedHold(left)}
	takeOver(h)
	wantServing(t, h, left, elderInstance)

	// Act
	end()
	awaitRecord(t, h, opReleaseGone, "released a handover's hold that no running daemon would have released")

	// Assert
	wantServing(t, h, left, selfInstance)
	wantServing(t, h, others, anotherElder)
	if got := h.fleet.Adoptions(); !slices.Equal(got, []ids.WorkspaceID{left}) {
		t.Fatalf("adoptions = %v, want only the shim the ended daemon left", got)
	}
	if got := drainedHoldsOf(h); len(got) != 1 || got[left] != "stranded" {
		t.Fatalf("drained = %v, want the stranded hold", got)
	}
	awaitStanding(t, h, left, StandingOwned)
	if !h.c.adoptionHandsMerges(others) || h.c.adoptionHandsMerges(left) {
		t.Fatal("want the ended daemon's merges taken up here and the running one's left to it")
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

func TestOnlyAHoldNoRunningDaemonWillReleaseIsReleased(t *testing.T) {
	tests := []struct {
		name     string
		holder   wsm.LeaseHolder
		servedBy ids.InstanceID
		entry    *entry
		only     []ids.WorkspaceID
		want     bool
	}{
		{name: "one on a workspace served here", holder: wsm.HolderRestart, servedBy: selfInstance, want: true},
		{name: "one on a workspace nobody serves", holder: wsm.HolderRestart, want: true},
		{name: "one on a workspace adopted here", holder: wsm.HolderRestart, servedBy: selfInstance, entry: &entry{adopted: true}, want: true},
		{name: "one another daemon's workspace is under", holder: wsm.HolderRestart, servedBy: "the-newest"},
		{name: "one an unfinished adoption drains", holder: wsm.HolderRestart, entry: &entry{}},
		{name: "a merge's lease", holder: wsm.HolderMerge, servedBy: selfInstance},
		{name: "one on a workspace not asked about", holder: wsm.HolderRestart, servedBy: selfInstance, only: []ids.WorkspaceID{"another"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db := &leftDB{}
			h := newHarness(t, func(d *Deps) { db.DB = d.DB; d.DB = db })
			ws, _ := h.workspace(t)
			if tt.servedBy != "" {
				if err := h.db.ClaimServing(context.Background(), ws, tt.servedBy); err != nil {
					t.Fatalf("ClaimServing: %v", err)
				}
			}
			if tt.entry != nil {
				tt.entry.run = newAdoptionRun()
				h.c.rendezvous[ws] = tt.entry
			}
			lease := strandedHold(ws)
			lease.Holder = tt.holder
			db.foreign = []wsm.Lease{lease}

			// Act
			h.c.releaseStrandedHolds(context.Background(), tt.only, nil)

			// Assert
			if _, got := drainedHoldsOf(h)[ws]; got != tt.want {
				t.Fatalf("released = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAStrandedHoldThatCannotBeReleasedIsRecorded(t *testing.T) {
	tests := []struct {
		name     string
		db       leftDB
		drainErr error
		message  string
	}{
		{name: "the holds cannot be read", db: leftDB{foreignErr: errFake}, message: "could not read the holds an ended daemon may have left; a workspace under one takes no prompt until the next boot"},
		{name: "who serves cannot be read", db: leftDB{servingOfErr: errFake}, message: "could not read who serves the workspaces under a hold an ended daemon may have left; the holds stand"},
		{name: "the release fails", drainErr: errFake, message: "could not release a hold no running daemon will release; the workspace takes no prompt until the next boot"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db := tt.db
			h := newHarness(t, func(d *Deps) {
				db.DB = d.DB
				d.DB = &db
				if tt.drainErr != nil {
					d.DrainIntake = func(context.Context, ids.WorkspaceID, *ids.LeaseID) error { return tt.drainErr }
				}
			})
			ws, _ := h.workspace(t)
			db.foreign = []wsm.Lease{strandedHold(ws)}

			// Act
			h.c.releaseStrandedHolds(context.Background(), nil, nil)

			// Assert
			rec, found := dlog.FindRecord(records(h.log, opReleaseGone), dlog.RecordQuery{Message: tt.message})
			if !found || rec.Level != dlog.LevelError || rec.Context["cause"] != errFake.Error() {
				t.Fatalf("record = %+v (%v), want the failure at ERROR with its cause", rec, found)
			}
			if got := drainedHoldsOf(h); len(got) != 0 {
				t.Fatalf("released = %v, want none", got)
			}
		})
	}
}

func TestTheLastDaemonReleasesTheHoldsOthersLeft(t *testing.T) {
	tests := []struct {
		name  string
		elder bool
	}{
		{name: "at a takeover beside no elder"},
		{name: "once the last elder has ended", elder: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db, ended := &leftDB{}, make(chan struct{})
			opts := []func(*Deps){func(d *Deps) { db.DB = d.DB; d.DB = db }}
			if tt.elder {
				opts = append(opts, withElder(ended))
			}
			h := newHarness(t, opts...)
			ws, _ := h.workspace(t)
			db.foreign = []wsm.Lease{strandedHold(ws)}

			// Act
			takeOver(h)
			close(ended)
			awaitRecord(t, h, opReleaseGone, "released a handover's hold that no running daemon would have released")

			// Assert
			if got := drainedHoldsOf(h)[ws]; got != "stranded" {
				t.Fatalf("released = %q, want the stranded hold", got)
			}
		})
	}
}
