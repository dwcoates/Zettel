package rollout

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lastdaemon/lastdaemontest"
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
	h := newHarness(t, withElder(t, release))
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

func TestAWorkspaceAnElderServesIsNeverThisDaemonsFromTheFirstAdoptionToTheTakeover(t *testing.T) {
	// Arrange: a joining successor owns the one workspace it was handed, so its
	// queue runs, and knows of no elder yet.
	release := make(chan struct{})
	h := newHarness(t, withElder(t, release))
	t.Cleanup(func() { close(release) })
	handed, _ := h.workspace(t)
	elders, _ := h.workspace(t)
	if err := h.db.ClaimServing(context.Background(), elders, elderInstance); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}
	h.c.mu.Lock()
	h.c.enterJoiningLocked()
	h.c.manifestSeen = true
	h.c.joining, h.c.owned = map[ids.WorkspaceID]bool{handed: true}, map[ids.WorkspaceID]bool{handed: true}
	h.c.unlock()

	// Act
	queue := h.c.ServesQueue()
	before, hereBefore := h.c.WhoServes(elders)
	h.c.becomeIncumbent(nil)
	h.c.stragglerAdoptions.Wait()
	after, hereAfter := h.c.WhoServes(elders)

	// Assert
	if !queue {
		t.Fatal("the queue does not run, want it running from the first adoption")
	}
	if hereBefore || before != UnknownDaemon {
		t.Fatalf("before the takeover WhoServes = %q, %v; want an unknown other daemon", before, hereBefore)
	}
	if hereAfter || after != string(elderInstance) {
		t.Fatalf("after the takeover WhoServes = %q, %v; want the elder", after, hereAfter)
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
			h := newHarness(t, withLocks(t, lastdaemontest.Locks{
				LivingFunc: func() ([]string, error) { return []string{string(elderInstance), "another"}, nil },
				AwaitFunc: func(ctx context.Context, elders []string) error {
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
				},
			}))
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

// TestAnEndedEldersShimIsAdoptedBeforeItsWorkspaceIsAnsweredHere: a call that
// arrives meanwhile waits for the adoption instead of reviving the workspace,
// though the takeover has released the ended daemon's row already.
func TestAnEndedEldersShimIsAdoptedBeforeItsWorkspaceIsAnsweredHere(t *testing.T) {
	tests := []struct {
		name string
		// others is whether another older daemon outlives the one that ended.
		others bool
	}{
		{name: "the last older daemon ended"},
		{name: "another older daemon still runs", others: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var h *harness
			var end func()
			if tt.others {
				h, end = besideAnother(t, &leftDB{})
			} else {
				ended := make(chan struct{})
				end = sync.OnceFunc(func() { close(ended) })
				h = newFileHarness(t, withElder(t, ended))
				t.Cleanup(end)
			}
			ws := servedBy(t, h, elderInstance)
			// Only the first adoption is the takeover's own: the fake fleet holds
			// no client after it, so the last daemon's orphan pass adopts again.
			during := make(chan Standing, 1)
			h.fleet.onAdopt = func(ws ids.WorkspaceID) {
				select {
				case during <- h.c.Standing(ws):
				default:
				}
			}
			takeOver(h)

			// Act
			end()

			// Assert
			if got := <-during; got != StandingNotYetAdopted {
				t.Fatalf("standing = %v while its shim was adopted, want not_yet_adopted", got)
			}
			awaitStanding(t, h, ws, StandingOwned)
		})
	}
}

// TestAnEndedEldersReleasedRowIsNotTheEldersOwnRelease: the follower of a row
// this daemon released for an ended elder waits for the takeover to end.
func TestAnEndedEldersReleasedRowIsNotTheEldersOwnRelease(t *testing.T) {
	// Arrange
	h := newFileHarness(t)
	ws := servedBy(t, h, elderInstance)
	h.c.mu.Lock()
	h.c.elderServed = map[ids.WorkspaceID]ids.InstanceID{ws: elderInstance}
	h.c.unlock()
	during := make(chan Standing, 1)
	h.fleet.onAdopt = func(ws ids.WorkspaceID) { during <- h.c.Standing(ws) }

	// Act
	h.c.takeOverEnded(lastdaemontest.Ended(t, string(elderInstance)), nil)

	// Assert
	if got := <-during; got != StandingNotYetAdopted {
		t.Fatalf("standing = %v while its shim was adopted, want not_yet_adopted", got)
	}
	if got := h.c.Standing(ws); got != StandingOwned {
		t.Fatalf("standing = %v after the takeover, want owned", got)
	}
}

func TestATakeoverThatCannotReadWhoServesWhatSaysSo(t *testing.T) {
	// Arrange
	release := make(chan struct{})
	db := &servingDB{servingErr: errors.New("the rows are unreadable")}
	h := newHarness(t, withElder(t, release), func(d *Deps) {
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

// A MERGE THAT MAY BE AN OLDER DAEMON'S IS NOT TAKEN UP: which workspaces those
// daemons serve could not be read, so none is told from this daemon's own.
func TestATakeoverThatCannotReadWhoServesWhatTakesUpNoMergeOfAnElders(t *testing.T) {
	tests := []struct {
		name string
		// locks and db are how the takeover fails to read it.
		locks func(t *testing.T, end <-chan struct{}) func(*Deps)
		db    func(real wsm.DB) wsm.DB
		// known is whether the look named the elder, so its end answers.
		known bool
	}{
		{name: "the workspaces the elder serves", locks: func(t *testing.T, end <-chan struct{}) func(*Deps) { return withElder(t, end) },
			db: func(real wsm.DB) wsm.DB { return &servingDB{DB: real, servingErr: errFake} }, known: true},
		{name: "which daemons run, nor which the rows name", locks: func(t *testing.T, _ <-chan struct{}) func(*Deps) { return withLocks(t, unreadableLocks(nil)) },
			db: func(real wsm.DB) wsm.DB { return &leftDB{DB: real, othersErr: errFake} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			end := make(chan struct{})
			endElder := sync.OnceFunc(func() { close(end) })
			t.Cleanup(endElder)
			h := newHarness(t, tt.locks(t, end), func(d *Deps) { d.DB = tt.db(d.DB) })

			// Act
			ws := tookOverBesideAnElder(t, h)

			// Assert
			handed, reviewed := h.merges.handedLater()
			if !reviewed || !handed(ws) {
				t.Fatalf("reviewed %v; want the takeover's review to leave the workspace's merges", reviewed)
			}
			h.c.Created(ws)
			if handed(ws) {
				t.Fatal("the merges of a workspace created here are left to an older daemon")
			}
			h.c.mu.Lock()
			delete(h.c.created, ws)
			h.c.mu.Unlock()
			if !tt.known {
				return
			}

			// Act
			endElder()
			<-h.c.eldersGoneSignal()

			// Assert
			if handed(ws) {
				t.Fatal("the merges are still left to a daemon that has ended")
			}
		})
	}
}

func TestAnElderWhoseEndCannotBeAwaitedIsRecorded(t *testing.T) {
	// Arrange
	h := newHarness(t, withLocks(t, lastdaemontest.Locks{
		AwaitFunc: func(context.Context, []string) error { return errors.New("the life lock is unreadable") },
	}))

	// Act
	ended, ok := h.c.awaitElderEnd(elderInstance)

	// Assert
	if ok || ended.Proven() {
		t.Fatal("the elder reads as ended though its end could not be awaited")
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
	slot, err := h.c.claimHandover(context.Background())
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
	changed, waits, woke := h.c.standings.Changed(), 0, false
	h.c.onAdoptionWait = func() {
		waits++
		select {
		case <-changed:
			woke = true
		default:
		}
		end()
	}

	// Act
	err := h.c.admitAdoption("ws-1", nil)

	// Assert
	if !errors.Is(err, errAdoptionCutShort) || !errors.Is(err, context.Canceled) {
		t.Fatalf("admitAdoption = %v, want the adoption cut short by the ended lifetime", err)
	}
	if waits != 1 || woke {
		t.Fatalf("waited %d times, woken by its own look = %v; want once, woken by the daemon's end alone", waits, woke)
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
	slot, err := h.c.claimHandover(context.Background())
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
	slot, err := h.c.claimHandover(context.Background())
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

func TestAnAdoptionWaitsForAThirdDaemonThatClaimedTheWorkspace(t *testing.T) {
	// Arrange: the manifest names one daemon, and a third claimed the row.
	h := newHarness(t)
	ws, _ := h.workspace(t)
	if err := h.db.ClaimServing(context.Background(), ws, elderInstance); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}
	writeHandoverManifest(t, h, ws, Participants{Host: true})

	// Act
	if err := h.c.Join(context.Background()); err != nil {
		t.Fatalf("Join: %v", err)
	}
	awaitRecord(t, h, opAdopt, "another daemon serves the workspace now; its adoption waits for that daemon's release")

	// Assert: it waits, taking the workspace from the daemon that serves it.
	if got, err := h.c.outgoingDaemon(ws); err != nil || got != elderInstance {
		t.Fatalf("outgoing = %q, %v; want the daemon serving it", got, err)
	}
	if got := h.c.Standing(ws); got != StandingNotYetAdopted {
		t.Fatalf("standing = %v, want not_yet_adopted while the third daemon serves it", got)
	}

	// Act
	releaseServing(t, h, ws)

	// Assert
	awaitStanding(t, h, ws, StandingOwned)
	for _, r := range records(h.log, opJoin) {
		if r.Message == "a workspace could not be adopted; retrying" {
			t.Fatalf("the adoption failed and retried: %+v", r)
		}
	}
}

func TestTakeFromMovesOnlyAnUnfinishedAdoption(t *testing.T) {
	tests := []struct {
		name string
		e    *entry
		want bool
	}{
		{name: "an adoption from another daemon", e: &entry{outgoing: previousInstance}, want: true},
		{name: "one already from that daemon", e: &entry{outgoing: elderInstance}},
		{name: "an adopted workspace", e: &entry{outgoing: previousInstance, adopted: true}},
		{name: "this daemon's own announcement", e: &entry{servedHere: true}},
		{name: "a workspace not armed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			if tt.e != nil {
				tt.e.run = newAdoptionRun()
				h.c.rendezvous["ws-1"] = tt.e
			}

			// Act
			got := h.c.takeFrom("ws-1", elderInstance)

			// Assert
			if got != tt.want {
				t.Fatalf("takeFrom = %v, want %v", got, tt.want)
			}
			if tt.want && tt.e.outgoing != elderInstance {
				t.Fatalf("outgoing = %q, want %q", tt.e.outgoing, elderInstance)
			}
		})
	}
}

func TestAnAnnouncedMoveTakesAnArmedWorkspaceFromItsAnnouncer(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	h.c.rendezvous[ws] = &entry{outgoing: previousInstance, run: newAdoptionRun()}

	// Act
	err := h.c.AcceptHanded(context.Background(), ws, elderInstance, Participants{})

	// Assert
	if err != nil {
		t.Fatalf("AcceptHanded = %v", err)
	}
	if got, err := h.c.outgoingDaemon(ws); err != nil || got != elderInstance {
		t.Fatalf("outgoing = %q, %v; want the announcing daemon", got, err)
	}
}

func TestAnElderServedWorkspacesMergesWaitForTheElder(t *testing.T) {
	tests := []struct {
		name      string
		reviewErr error
	}{
		{name: "the queues are reviewed again once it is let go"},
		{name: "a review that fails is recorded", reviewErr: errFake},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			end := make(chan struct{})
			h := newHarness(t, withElder(t, end))
			t.Cleanup(func() { close(end) })
			ws := tookOverBesideAnElder(t, h)
			handed, reviewed := h.merges.handedLater()
			if !reviewed || !handed(ws) {
				t.Fatalf("reviewed %v; want the takeover's review to leave the elder's merges", reviewed)
			}
			h.merges.mu.Lock()
			h.merges.reviewErr = tt.reviewErr
			h.merges.calls = nil
			h.merges.mu.Unlock()
			widened := make(chan struct{})
			// Told again at the elder's end, which the cleanup makes.
			h.merges.widened = sync.OnceFunc(func() { close(widened) })

			// Act
			releaseServing(t, h, ws)
			select {
			case <-widened:
			case <-time.After(10 * time.Second):
				t.Fatal("the merge queue was never told the workspace is served here")
			}

			// Assert
			h.merges.mu.Lock()
			calls := slices.Clone(h.merges.calls)
			h.merges.mu.Unlock()
			if !slices.Contains(calls, "review") || handed(ws) {
				t.Fatalf("calls = %v, still handed later %v; want the merges taken up here", calls, handed(ws))
			}
			failed := loggedError(h.log, opAdopt, "the merge queues could not be read again once an older daemon let a workspace go; its merges wait for the next boot or handover")
			if failed != (tt.reviewErr != nil) {
				t.Fatalf("recorded the failed review: %v, want %v", failed, tt.reviewErr != nil)
			}
		})
	}
}

func TestNameOutgoingRecordsAWorkspaceThatNamesNoDaemon(t *testing.T) {
	tests := []struct {
		name    string
		e       *entry
		wantErr bool
	}{
		{name: "an armed workspace", e: &entry{outgoing: elderInstance, run: newAdoptionRun()}},
		{name: "an entry with no outgoing daemon", e: &entry{run: newAdoptionRun()}, wantErr: true},
		{name: "a workspace not armed", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			if tt.e != nil {
				h.c.rendezvous["ws-1"] = tt.e
			}
			fields := dlog.Context{dlog.KeyWorkspaceID: "ws-1"}

			// Act
			got, err := h.c.nameOutgoing("ws-1", fields)

			// Assert
			if (err != nil) != tt.wantErr || loggedError(h.log, opAdopt, "could not resolve the incumbent serving owner") != tt.wantErr {
				t.Fatalf("nameOutgoing = %q, %v; want an error %v, recorded", got, err, tt.wantErr)
			}
			if !tt.wantErr && (got != elderInstance || fields["outgoing_daemon"] != string(elderInstance)) {
				t.Fatalf("nameOutgoing = %q with fields %v, want the entry's daemon named", got, fields)
			}
		})
	}
}
