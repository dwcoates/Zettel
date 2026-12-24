package rollout

import (
	"context"
	"errors"
	"testing"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/wsm"
)

// elderInstance is the older daemon withElder keeps running.
const elderInstance = ids.InstanceID("elder")

// servingDB is a state database whose read of who serves what can fail.
type servingDB struct {
	wsm.DB
	servingErr error
}

func (d *servingDB) ServingOf(ctx context.Context, all []ids.WorkspaceID) (map[ids.WorkspaceID]*ids.InstanceID, error) {
	if d.servingErr != nil {
		return nil, d.servingErr
	}
	return d.DB.ServingOf(ctx, all)
}

// tookOverBesideAnElder answers a daemon that took over while the elder still
// serves WS, which no manifest handed here. RELEASE ends the elder.
func tookOverBesideAnElder(t *testing.T, h *harness) ids.WorkspaceID {
	t.Helper()
	ws, _ := h.workspace(t)
	if err := h.db.ClaimServing(context.Background(), ws, elderInstance); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}
	takeOver(h)
	return ws
}

// awaitStanding waits for WS to reach WANT, told by the controller itself.
func awaitStanding(t *testing.T, h *harness, ws ids.WorkspaceID, want Standing) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		h.c.mu.Lock()
		got, changed := h.c.standingLocked(ws), h.c.standings.Changed()
		h.c.mu.Unlock()
		if got == want {
			return
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("standing = %v, want %v", got, want)
		}
	}
}

func TestAWorkspaceAnElderServesIsTheEldersThoughNoManifestNamedIt(t *testing.T) {
	// Arrange
	release := make(chan struct{})
	h := newHarness(t, withElder(release))
	t.Cleanup(func() { close(release) })

	// Act
	ws := tookOverBesideAnElder(t, h)

	// Assert
	if got := h.c.Standing(ws); got != StandingNotYetAdopted {
		t.Fatalf("standing = %v, want not_yet_adopted while the elder serves it", got)
	}
	if h.c.ServesWorkspace(ws) {
		t.Fatal("ServesWorkspace = true for a workspace the elder serves")
	}
	if !h.c.servedByOlder(ws) {
		t.Fatal("servedByOlder = false, want the elder's row drawn")
	}
}

func TestAnElderServedWorkspaceIsThisDaemonsOnceTheElderIsDoneWithIt(t *testing.T) {
	tests := []struct {
		name string
		done func(t *testing.T, h *harness, ws ids.WorkspaceID, endElder func())
	}{
		{name: "the elder lets it go without moving it", done: func(t *testing.T, h *harness, ws ids.WorkspaceID, _ func()) {
			if err := h.db.ReleaseServing(context.Background(), ws, elderInstance); err != nil {
				t.Fatalf("ReleaseServing: %v", err)
			}
		}},
		{name: "the elder ends still serving it", done: func(_ *testing.T, _ *harness, _ ids.WorkspaceID, endElder func()) { endElder() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: another elder outlives this one, so no end of them all
			// answers for it.
			another, ended := make(chan struct{}), make(chan struct{})
			h := newHarness(t, func(d *Deps) {
				d.LiveElders = func() ([]string, error) { return []string{string(elderInstance), "another"}, nil }
				d.AwaitElders = func(ctx context.Context, elders []string) error {
					gone := another
					if len(elders) == 1 && elders[0] == string(elderInstance) {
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
			t.Cleanup(func() { close(another) })
			ws := tookOverBesideAnElder(t, h)
			if got := h.c.Standing(ws); got != StandingNotYetAdopted {
				t.Fatalf("standing = %v before, want not_yet_adopted", got)
			}

			// Act
			tt.done(t, h, ws, func() { close(ended) })

			// Assert
			awaitStanding(t, h, ws, StandingOwned)
			awaitRecord(t, h, opAdopt, "the older daemon no longer serves the workspace")
		})
	}
}

func TestATakeoverThatCannotReadWhoServesWhatSaysSo(t *testing.T) {
	// Arrange
	release := make(chan struct{})
	db := &servingDB{servingErr: errors.New("the rows are unreadable")}
	h := newHarness(t, withElder(release), func(d *Deps) {
		db.DB = d.DB
		d.DB = db
	})
	t.Cleanup(func() { close(release) })

	// Act
	ws := tookOverBesideAnElder(t, h)

	// Assert
	if !loggedError(h.log, opAdopt, "could not read which workspaces the older daemons still serve; a call for one that no manifest named is answered here") {
		t.Fatalf("records = %+v, want the failed read at ERROR", records(h.log, opAdopt))
	}
	if got := h.c.Standing(ws); got != StandingOwned {
		t.Fatalf("standing = %v, want the takeover to have gone on", got)
	}
}

func TestAnElderWhoseEndCannotBeAwaitedIsRecorded(t *testing.T) {
	// Arrange
	h := newHarness(t, func(d *Deps) {
		d.AwaitElders = func(context.Context, []string) error { return errors.New("the life lock is unreadable") }
	})
	gone := make(chan struct{})

	// Act
	h.c.awaitElderEnd(elderInstance, gone)

	// Assert
	select {
	case <-gone:
		t.Fatal("the elder reads as ended though its end could not be awaited")
	default:
	}
	if !loggedError(h.log, opAdopt, "could not wait for one older daemon to end; what it served is answered as its own until every older daemon ends") {
		t.Fatalf("records = %+v, want the failed wait at ERROR", records(h.log, opAdopt))
	}
}

func TestAnEntryIsClaimableOnlyForAWorkspaceHandedHereAndUnclaimed(t *testing.T) {
	tests := []struct {
		name string
		e    entry
		want bool
	}{
		{name: "a workspace handed here", want: true},
		{name: "this daemon's own announcement", e: entry{servedHere: true}},
		{name: "an adopted workspace", e: entry{adopted: true}},
		{name: "a claimed workspace", e: entry{adoptionClaimed: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act and assert
			if got := tt.e.claimable(); got != tt.want {
				t.Fatalf("claimable = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestADaemonHandingOverNeverAdoptsWhatItAnnounced: its follower of an older
// daemon's transfers still runs, and every look that claims an armed workspace
// passes its own announcement's by.
func TestADaemonHandingOverNeverAdoptsWhatItAnnounced(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	h.c.mu.Lock()
	h.c.rendezvous[ws] = &entry{servedHere: true, run: newAdoptionRun()}
	h.c.mu.Unlock()

	// Act
	followed, claimed, reclaimed := h.c.followCarriesOnce(), h.c.claimArmed(), h.c.reclaimArmed(ws)

	// Assert
	if len(followed) != 0 || len(claimed) != 0 || reclaimed {
		t.Fatalf("followed %v, claimed %v, reclaimed %v; want this daemon's own workspace claimed by none", followed, claimed, reclaimed)
	}
}

// sealedFor puts H in a handover that has sealed its adoptions.
func sealedFor(t *testing.T, h *harness) *handoverSlot {
	t.Helper()
	slot, err := h.c.claimHandover()
	if err != nil {
		t.Fatalf("claimHandover: %v", err)
	}
	if err := h.c.sealAdoptions(context.Background(), slot, nil); err != nil {
		t.Fatalf("sealAdoptions: %v", err)
	}
	return slot
}

const leftToTheNewest = "this daemon is handing over itself, so the workspace an older daemon released is the newest daemon's to adopt"

func TestAWorkspaceReleasedToTheNewestIsNotAdoptedByADaemonHandingOver(t *testing.T) {
	// Arrange: this daemon's adoption waits on the elder's release, and then
	// this daemon hands over itself.
	h := newHarness(t)
	ws, _ := h.workspace(t)
	if err := h.db.ClaimServing(context.Background(), ws, outgoingPrevious); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}
	writeHandoverManifest(t, h, ws, Participants{Host: true})
	if err := h.c.Join(context.Background()); err != nil {
		t.Fatalf("Join: %v", err)
	}
	slot := sealedFor(t, h)

	// Act
	releaseServing(t, h, ws)
	awaitRecord(t, h, opAdopt, leftToTheNewest)

	// Assert: the row stands free for the newest.
	owner, err := h.db.Serving(context.Background(), ws)
	if err != nil || owner != nil {
		t.Fatalf("serving = %v, %v; want the row left for the newest daemon", owner, err)
	}

	// Act: the handover is abandoned, so this daemon is the newest again.
	h.c.abandonHandover(context.Background(), slot, nil, errFake)

	// Assert
	awaitStanding(t, h, ws, StandingOwned)
}

func TestAnAdoptionWaitingOutAHandoverEndsWithTheDaemon(t *testing.T) {
	// Arrange
	lifetime, end := context.WithCancel(context.Background())
	h := newHarness(t, func(d *Deps) { d.Lifetime = lifetime })
	sealedFor(t, h)
	end()

	// Act
	err := h.c.admitAdoption("ws-1", nil)

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("admitAdoption = %v, want the ended lifetime", err)
	}
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	if h.c.claimedAdoptions != 0 {
		t.Fatalf("admitted adoptions = %d, want none", h.c.claimedAdoptions)
	}
}

func TestSealingWaitsForTheAdoptionsUnderWay(t *testing.T) {
	// Arrange
	h := newHarness(t)
	claimAdoption(h)
	slot, err := h.c.claimHandover()
	if err != nil {
		t.Fatalf("claimHandover: %v", err)
	}
	sealed := make(chan error, 1)
	go func() { sealed <- h.c.sealAdoptions(context.Background(), slot, nil) }()
	awaitRecord(t, h, opHandover, "waiting for the adoptions under way to finish before listing what this daemon serves")
	select {
	case err := <-sealed:
		t.Fatalf("sealAdoptions = %v with an adoption under way, want it to wait", err)
	default:
	}

	// Act
	ownClaimedAdoption(h)

	// Assert
	if err := <-sealed; err != nil {
		t.Fatalf("sealAdoptions = %v, want the seal once the adoption was owned", err)
	}
}

func TestSealingEndsWithItsCaller(t *testing.T) {
	// Arrange
	h := newHarness(t)
	claimAdoption(h)
	slot, err := h.c.claimHandover()
	if err != nil {
		t.Fatalf("claimHandover: %v", err)
	}

	// Act
	err = h.c.sealAdoptions(cancelled(), slot, nil)

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("sealAdoptions = %v, want its caller's end", err)
	}
}
