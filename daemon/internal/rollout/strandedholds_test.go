package rollout

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/lastdaemon/lastdaemontest"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/wsm"
	"zettel/daemon/internal/wsm/wsmtest"
)

const releasedHold = "released a restart hold that no running daemon would have released"

// leaveHold leaves a lease another daemon took on WS and handed off, standing
// after that daemon's state handle has closed. H is on a file (newFileHarness).
func leaveHold(t *testing.T, h *harness, ws ids.WorkspaceID, holder sessionstate.LeaseHolder) ids.LeaseID {
	t.Helper()
	other := wsmtest.OpenFile(t, filepath.Join(h.state, "wsm.db"), wsm.WithLogger(dlog.NewTestLogger()))
	lease, err := other.AcquireLease(context.Background(), ws, holder, sessionstate.PolicyHold)
	if err != nil {
		t.Fatalf("AcquireLease: %v", err)
	}
	other.HandOffLease(lease.ID)
	if err := other.Close(); err != nil {
		t.Fatalf("close the other daemon's handle: %v", err)
	}
	return lease.ID
}

// wantHold asserts the lease standing on WS, none for "".
func wantHold(t *testing.T, h *harness, ws ids.WorkspaceID, want ids.LeaseID) {
	t.Helper()
	lease, _, err := h.db.Lease(context.Background(), ws)
	if err != nil {
		t.Fatalf("Lease: %v", err)
	}
	if lease.ID != want {
		t.Fatalf("hold = %q, want %q", lease.ID, want)
	}
}

// wantToldOfHold asserts the queue was told WS's hold changed.
func wantToldOfHold(t *testing.T, h *harness, ws ids.WorkspaceID) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.Contains(h.leaseChanged, ws) {
		t.Fatalf("lease changes told = %v, want %q among them", h.leaseChanged, ws)
	}
}

func TestOnlyAHoldNoRunningDaemonWillReleaseIsReleased(t *testing.T) {
	tests := []struct {
		name     string
		holder   sessionstate.LeaseHolder
		servedBy ids.InstanceID
		unserved bool
		entry    *entry
		elders   bool
		others   bool
		want     bool
	}{
		{name: "one on a workspace served here", holder: sessionstate.HolderRestart, servedBy: selfInstance, want: true},
		{name: "one on a workspace nobody serves, while an older daemon may be handing it over", holder: sessionstate.HolderRestart},
		{name: "one on a workspace nobody serves, once none may be", holder: sessionstate.HolderRestart, unserved: true, want: true},
		{name: "one on a workspace adopted here", holder: sessionstate.HolderRestart, servedBy: selfInstance, entry: &entry{adopted: true}, want: true},
		{name: "one on a workspace this daemon announced itself", holder: sessionstate.HolderRestart, servedBy: selfInstance, entry: &entry{servedHere: true}, want: true},
		{name: "one another daemon's workspace is under", holder: sessionstate.HolderRestart, servedBy: "the-newest", unserved: true},
		{name: "one an unfinished adoption drains", holder: sessionstate.HolderRestart, servedBy: selfInstance, entry: &entry{adopting: true}},
		{name: "one an older daemon is still answered for as serving", holder: sessionstate.HolderRestart, servedBy: selfInstance, elders: true},
		{name: "a merge's lease", holder: sessionstate.HolderMerge, servedBy: selfInstance},
		{name: "one on a workspace not asked about", holder: sessionstate.HolderRestart, servedBy: selfInstance, others: true},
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
			if tt.entry != nil {
				tt.entry.run = newAdoptionRun()
				h.c.rendezvous[ws] = tt.entry
			}
			if tt.elders {
				h.c.elderServed = map[ids.WorkspaceID]ids.InstanceID{ws: elderInstance}
			}
			var of holdsOf
			if tt.unserved {
				of.gone = lastdaemontest.Last(t, string(selfInstance))
			}
			if tt.others {
				of.only = []ids.WorkspaceID{"another"}
			}
			hold := leaveHold(t, h, ws, tt.holder)

			// Act
			h.c.releaseStrandedHolds(context.Background(), of, nil)

			// Assert
			if !tt.want {
				wantHold(t, h, ws, hold)
				return
			}
			wantHold(t, h, ws, "")
			wantToldOfHold(t, h, ws)
			rec, found := dlog.FindRecord(records(h.log, opReleaseGone), dlog.RecordQuery{Level: dlog.LevelInfo, Message: releasedHold})
			if !found || rec.Context[dlog.KeyWorkspaceID] != string(ws) || rec.Context["lease"] != string(hold) {
				t.Fatalf("record = %+v (%v), want the release at INFO naming the workspace and the hold", rec, found)
			}
		})
	}
}

func TestAHoldThisDaemonTookIsNeverStranded(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	own, err := h.db.AcquireLease(context.Background(), ws, sessionstate.HolderRestart, sessionstate.PolicyHold)
	if err != nil {
		t.Fatalf("AcquireLease: %v", err)
	}

	// Act
	h.c.releaseStrandedHolds(context.Background(), holdsOf{gone: lastdaemontest.Last(t, string(selfInstance))}, nil)

	// Assert
	wantHold(t, h, ws, own.ID)
}

func TestAStrandedHoldThatCannotBeReleasedIsRecorded(t *testing.T) {
	tests := []struct {
		name    string
		db      leftDB
		message string
	}{
		{name: "the holds cannot be read", db: leftDB{foreignErr: errFake}, message: "could not read the holds other daemons may have left; a workspace under one takes no prompt until it is restarted or the next takeover"},
		{name: "who serves cannot be read", db: leftDB{servingOfErr: errFake}, message: "could not read who serves the workspaces under a hold another daemon may have left; the holds stand"},
		{name: "the release fails", db: leftDB{strandedErr: errFake}, message: "could not release a hold no running daemon will release; the workspace takes no prompt until it is restarted or the next takeover"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db := tt.db
			h := newFileHarness(t, func(d *Deps) { db.State = d.DB; d.DB = &db })
			ws, _ := h.workspace(t)
			hold := leaveHold(t, h, ws, sessionstate.HolderRestart)

			// Act
			h.c.releaseStrandedHolds(context.Background(), holdsOf{}, nil)

			// Assert
			rec, found := dlog.FindRecord(records(h.log, opReleaseGone), dlog.RecordQuery{Message: tt.message})
			if !found || rec.Level != dlog.LevelError || rec.Context["cause"] != errFake.Error() {
				t.Fatalf("record = %+v (%v), want the failure at ERROR with its cause", rec, found)
			}
			wantHold(t, h, ws, hold)
		})
	}
}

// 2026-12-24, reuse-planning-cost and perf-switching: a third, older daemon
// still ran, so no hold on a workspace this daemon served was ever released.
func TestATakeoverReleasesTheHoldsLeftOnWhatItServes(t *testing.T) {
	tests := []struct {
		name string
		opts func(t *testing.T) []func(*Deps)
	}{
		{name: "beside no older daemon", opts: func(*testing.T) []func(*Deps) { return nil }},
		{name: "beside an older daemon that runs on", opts: func(t *testing.T) []func(*Deps) {
			running := make(chan struct{})
			t.Cleanup(func() { close(running) })
			return []func(*Deps){withElder(t, running)}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newFileHarness(t, tt.opts(t)...)
			ws, _ := h.workspace(t)
			leaveHold(t, h, ws, sessionstate.HolderRestart)

			// Act
			takeOver(h)
			<-h.servingSettled

			// Assert
			wantHold(t, h, ws, "")
			wantToldOfHold(t, h, ws)
		})
	}
}

func TestATakeoverLeavesTheHoldsOfARunningOlderDaemon(t *testing.T) {
	// Arrange
	running := make(chan struct{})
	h := newFileHarness(t, withElder(t, running))
	t.Cleanup(func() { close(running) })
	served, unserved := servedBy(t, h, elderInstance), servedBy(t, h, elderInstance)
	if err := h.db.ReleaseServing(context.Background(), unserved, elderInstance); err != nil {
		t.Fatalf("ReleaseServing: %v", err)
	}
	servedHold, unservedHold := leaveHold(t, h, served, sessionstate.HolderRestart), leaveHold(t, h, unserved, sessionstate.HolderRestart)

	// Act
	takeOver(h)
	<-h.servingSettled

	// Assert
	wantHold(t, h, served, servedHold)
	wantHold(t, h, unserved, unservedHold)
}

func TestTheLastDaemonReleasesAHoldOnAWorkspaceNobodyServesOnceTheLastElderEnds(t *testing.T) {
	// Arrange
	ended := make(chan struct{})
	h := newFileHarness(t, withElder(t, ended))
	ws := servedBy(t, h, elderInstance)
	if err := h.db.ReleaseServing(context.Background(), ws, elderInstance); err != nil {
		t.Fatalf("ReleaseServing: %v", err)
	}
	leaveHold(t, h, ws, sessionstate.HolderRestart)
	takeOver(h)

	// Act
	close(ended)
	awaitRecord(t, h, opReleaseGone, releasedHold)

	// Assert
	wantHold(t, h, ws, "")
}

func TestAnElderDoneWithAWorkspaceServedHereLeavesNoHold(t *testing.T) {
	// Arrange
	h, _ := besideAnother(t, &leftDB{})
	ws := servedBy(t, h, elderInstance)
	leaveHold(t, h, ws, sessionstate.HolderRestart)
	takeOver(h)

	// Act
	if err := h.db.ClaimServing(context.Background(), ws, selfInstance); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}
	awaitRecord(t, h, opReleaseGone, releasedHold)

	// Assert
	wantHold(t, h, ws, "")
}

// 2026-12-23 22:47: the daemon a handover's carry was not written for won the
// workspace, and the hold the carry named stood under it.
func TestAnAdoptionLeavesNoHoldItsCarryDoesNotName(t *testing.T) {
	none := ids.LeaseID("")
	tests := []struct {
		name  string
		carry *Carry
	}{
		{name: "no carry"},
		{name: "a carry another daemon wrote", carry: &Carry{Daemon: "daemon-long-gone"}},
		{name: "a carry that names no hold", carry: &Carry{Hold: &none}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newFileHarness(t)
			ws, _ := h.workspace(t)
			leaveHold(t, h, ws, sessionstate.HolderRestart)
			if tt.carry != nil {
				carryFor(t, h, ws, *tt.carry)
			}

			// Act
			arm(t, h, ws, Participants{})

			// Assert
			awaitStanding(t, h, ws, StandingOwned)
			wantHold(t, h, ws, "")
			wantToldOfHold(t, h, ws)
		})
	}
}

func TestDrainAdoptedLeavesWhatIsNotAStrandedRestartHold(t *testing.T) {
	none, named := ids.LeaseID(""), ids.LeaseID("the-carried-hold")
	tests := []struct {
		name   string
		hold   *ids.LeaseID
		holder sessionstate.LeaseHolder
	}{
		{name: "a merge's lease", hold: &none, holder: sessionstate.HolderMerge},
		{name: "beside a hold the carry names", hold: &named, holder: sessionstate.HolderRestart},
		{name: "under a carry that predates the field", holder: sessionstate.HolderRestart},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newFileHarness(t)
			ws, _ := h.workspace(t)
			hold := leaveHold(t, h, ws, tt.holder)

			// Act
			err := h.c.drainAdopted(context.Background(), ws, tt.hold, nil)

			// Assert
			if err != nil {
				t.Fatalf("drainAdopted: %v", err)
			}
			wantHold(t, h, ws, hold)
		})
	}
}

// 2026-12-26, a merge gate: the taker drained the carried hold and died before
// it retired the carry, and the next daemon failed the adoption on that hold.
func TestACarryWhoseDeadTakerDrainedItsHoldIsTakenUp(t *testing.T) {
	gone := ids.LeaseID("the-drained-hold")
	tests := []struct {
		name string
		// standing is whether the hold the carry names still stands.
		standing bool
		// relaunching is whether the dead taker left a restart hold of its own.
		relaunching bool
	}{
		{name: "the hold still stands", standing: true},
		{name: "the hold is gone"},
		{name: "the hold is gone and the taker left one of its own", relaunching: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var h *harness
			h = newFileHarness(t, func(d *Deps) {
				d.AdoptAwaitsParticipants = true
				d.DrainIntake = func(ctx context.Context, _ ids.WorkspaceID, hold *ids.LeaseID) error {
					if *hold == "" {
						return nil
					}
					return h.db.ReleaseLease(ctx, *hold)
				}
			})
			ws, _ := h.workspace(t)
			named := gone
			if tt.standing {
				named = leaveHold(t, h, ws, sessionstate.HolderRestart)
			}
			if tt.relaunching {
				leaveHold(t, h, ws, sessionstate.HolderRestart)
			}
			leftHalfTaken(t, h, ws, Carry{Hold: &named})
			arm(t, h, ws, Participants{Host: true})

			// Act
			err := h.c.adopt(context.Background(), ws, "test")

			// Assert
			if err != nil {
				t.Fatalf("adopt = %v, want the workspace adopted", err)
			}
			wantHold(t, h, ws, "")
			if exists(t, h.c.carryPath(ws)) {
				t.Fatal("the carry is still on disk, want it retired")
			}
			if standing := h.c.Standing(ws); standing != StandingOwned {
				t.Fatalf("Standing = %v, want the workspace served here", standing)
			}
			if errs := levelRecords(records(h.log, opAdopt), "error"); len(errs) != 0 {
				t.Fatalf("records = %+v, want no ERROR", errs)
			}
		})
	}
}

func TestAHoldThatCannotBeReadKeepsTheCarryThatNamesIt(t *testing.T) {
	// Arrange
	h := newFileHarness(t, func(d *Deps) {
		d.AdoptAwaitsParticipants = true
		d.DB = &leftDB{State: d.DB, leaseErr: errFake}
	})
	ws, _ := h.workspace(t)
	hold := leaveHold(t, h, ws, sessionstate.HolderRestart)
	leftHalfTaken(t, h, ws, Carry{Hold: &hold})
	arm(t, h, ws, Participants{Host: true})

	// Act
	err := h.c.adopt(context.Background(), ws, "test")

	// Assert
	if !errors.Is(err, errFake) {
		t.Fatalf("adopt = %v, want the read's failure", err)
	}
	wantHold(t, h, ws, hold)
	if !exists(t, h.c.carryPath(ws)) {
		t.Fatal("the carry is gone, want it kept for the retry")
	}
	if !hasRecord(h, opAdopt, "error", "could not read whether the hold a dead daemon was draining still stands; the carry that names it is kept for the retry") {
		t.Fatalf("records = %+v, want the failed read at ERROR", records(h.log, opAdopt))
	}
}

func TestDrainAdoptedFailsWithItsStep(t *testing.T) {
	tests := []struct {
		name     string
		db       leftDB
		drainErr error
	}{
		{name: "the drain", drainErr: errFake},
		{name: "the read of what stands", db: leftDB{leaseErr: errFake}},
		{name: "the release", db: leftDB{strandedErr: errFake}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db := tt.db
			h := newFileHarness(t, func(d *Deps) {
				db.State = d.DB
				d.DB = &db
				if tt.drainErr != nil {
					d.DrainIntake = func(context.Context, ids.WorkspaceID, *ids.LeaseID) error { return tt.drainErr }
				}
			})
			ws, _ := h.workspace(t)
			hold, none := leaveHold(t, h, ws, sessionstate.HolderRestart), ids.LeaseID("")

			// Act
			err := h.c.drainAdopted(context.Background(), ws, &none, nil)

			// Assert
			if err == nil || !strings.Contains(err.Error(), errFake.Error()) {
				t.Fatalf("drainAdopted = %v, want the step's failure", err)
			}
			wantHold(t, h, ws, hold)
		})
	}
}

// 2026-12-24 01:19: a bring-up moved the row here and left the hold.
func TestAShimAttachedHereBringsNoHoldWithIt(t *testing.T) {
	// Arrange
	h := newFileHarness(t)
	ws, _ := h.workspace(t)
	leaveHold(t, h, ws, sessionstate.HolderRestart)

	// Act
	h.c.ShimReported(ws, "installed-build")
	h.c.staleChecks.Wait()

	// Assert
	wantHold(t, h, ws, "")
	wantToldOfHold(t, h, ws)
}

func TestAShimAttachedBeforeItsAdoptionEndsLeavesTheHoldToIt(t *testing.T) {
	// Arrange
	h := newFileHarness(t)
	ws, _ := h.workspace(t)
	hold := leaveHold(t, h, ws, sessionstate.HolderRestart)
	h.c.joining = map[ids.WorkspaceID]bool{ws: true}
	h.c.rendezvous[ws] = &entry{run: newAdoptionRun()}

	// Act
	h.c.ShimReported(ws, "installed-build")
	h.c.staleChecks.Wait()

	// Assert
	wantHold(t, h, ws, hold)
}

// 2026-12-24 01:19:36, reuse-planning-cost: "take the restart hold: lease
// already held by restart", over a hold nobody running owned.
func TestARelaunchReleasesAHoldNobodyRunningOwns(t *testing.T) {
	// Arrange
	h := newFileHarness(t)
	ws, _ := h.workspace(t)
	leaveHold(t, h, ws, sessionstate.HolderRestart)

	// Act
	err := runRelaunch(t, h, ws, ReasonRestartVerb)

	// Assert
	if err != nil {
		t.Fatalf("bounce = %v, want it to run", err)
	}
	if len(h.fleet.resumes) != 1 {
		t.Fatalf("resumes = %v, want the session resumed once", h.fleet.resumes)
	}
	wantHold(t, h, ws, "")
}

func TestARelaunchFailsOnAHoldThatIsNotStranded(t *testing.T) {
	tests := []struct {
		name    string
		db      leftDB
		arrange func(t *testing.T, h *harness, ws ids.WorkspaceID)
		cause   string
	}{
		{name: "one an unfinished adoption drains", cause: "already held by restart", arrange: func(_ *testing.T, h *harness, ws ids.WorkspaceID) {
			h.c.rendezvous[ws] = &entry{adopting: true, run: newAdoptionRun()}
		}},
		{name: "one on a workspace another daemon serves", cause: "already held by restart", arrange: func(t *testing.T, h *harness, ws ids.WorkspaceID) {
			if err := h.db.ClaimServing(context.Background(), ws, "the-newest"); err != nil {
				t.Fatalf("ClaimServing: %v", err)
			}
		}},
		{name: "one whose release fails", db: leftDB{strandedErr: errFake}, cause: errFake.Error(), arrange: func(*testing.T, *harness, ids.WorkspaceID) {}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db := tt.db
			h := newFileHarness(t, func(d *Deps) { db.State = d.DB; d.DB = &db })
			ws, _ := h.workspace(t)
			hold := leaveHold(t, h, ws, sessionstate.HolderRestart)
			tt.arrange(t, h, ws)

			// Act
			_, err := h.c.takeRestartHold(context.Background(), ws, nil)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.cause) {
				t.Fatalf("takeRestartHold = %v, want it refused with %q", err, tt.cause)
			}
			wantHold(t, h, ws, hold)
		})
	}
}

// releasingDB releases the stranded hold itself just before each judgement of
// it, as a takeover's own release does beside a relaunch.
type releasingDB struct{ State }

func (d *releasingDB) ReleaseStrandedHold(ctx context.Context, hold ids.LeaseID, daemon ids.InstanceID, gone lastdaemon.Departed) (bool, error) {
	if _, err := d.State.ReleaseStrandedHold(ctx, hold, daemon, gone); err != nil {
		return false, err
	}
	return d.State.ReleaseStrandedHold(ctx, hold, daemon, gone)
}

func TestARelaunchTakesAWorkspaceWhoseStrandedHoldWasReleasedMeanwhile(t *testing.T) {
	// Arrange
	h := newFileHarness(t, func(d *Deps) { d.DB = &releasingDB{State: d.DB} })
	ws, _ := h.workspace(t)
	leaveHold(t, h, ws, sessionstate.HolderRestart)

	// Act
	taken, err := h.c.takeRestartHold(context.Background(), ws, nil)

	// Assert
	if err != nil {
		t.Fatalf("takeRestartHold = %v, want the free workspace taken", err)
	}
	wantHold(t, h, ws, taken.ID)
}

func TestAnUnfinishedAdoptionKeepsOnlyTheHoldItWillDrain(t *testing.T) {
	another := ids.LeaseID("another-hold")
	tests := []struct {
		name    string
		arrange func(t *testing.T, h *harness, ws ids.WorkspaceID, hold ids.LeaseID)
		kept    bool
		failed  bool
	}{
		{name: "its carry names the hold", kept: true, arrange: func(t *testing.T, h *harness, ws ids.WorkspaceID, hold ids.LeaseID) {
			carryFor(t, h, ws, Carry{Hold: &hold})
		}},
		{name: "its carry predates the field", kept: true, arrange: func(t *testing.T, h *harness, ws ids.WorkspaceID, _ ids.LeaseID) {
			carryFor(t, h, ws, Carry{})
		}},
		{name: "its carry names another hold", arrange: func(t *testing.T, h *harness, ws ids.WorkspaceID, _ ids.LeaseID) {
			carryFor(t, h, ws, Carry{Hold: &another})
		}},
		{name: "the carry is another daemon's", arrange: func(t *testing.T, h *harness, ws ids.WorkspaceID, hold ids.LeaseID) {
			carryFor(t, h, ws, Carry{Daemon: "daemon-long-gone", Hold: &hold})
		}},
		{name: "the carry is one the outgoing daemon died taking up", kept: true, arrange: func(t *testing.T, h *harness, ws ids.WorkspaceID, hold ids.LeaseID) {
			leftHalfTaken(t, h, ws, Carry{Hold: &hold})
		}},
		{name: "it has no carry", arrange: func(*testing.T, *harness, ids.WorkspaceID, ids.LeaseID) {}},
		{name: "its carry cannot be read", failed: true, arrange: func(t *testing.T, h *harness, ws ids.WorkspaceID, _ ids.LeaseID) {
			carryFor(t, h, ws, Carry{})
			if err := os.WriteFile(h.c.carryPath(ws), []byte("{"), 0o600); err != nil {
				t.Fatalf("corrupt the carry: %v", err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newFileHarness(t)
			ws, _ := h.workspace(t)
			hold := leaveHold(t, h, ws, sessionstate.HolderRestart)
			h.c.rendezvous[ws] = &entry{outgoing: previousDaemon, run: newAdoptionRun()}
			tt.arrange(t, h, ws, hold)

			// Act
			h.c.releaseStrandedHolds(context.Background(), holdsOf{}, nil)

			// Assert
			if tt.kept {
				wantHold(t, h, ws, hold)
			} else {
				wantHold(t, h, ws, "")
			}
			if got := loggedError(h.log, opReleaseGone, "could not read the carry of an unfinished adoption; a hold left on its workspace is judged without it"); got != tt.failed {
				t.Fatalf("unreadable carry recorded = %v, want %v", got, tt.failed)
			}
		})
	}
}

func TestAHoldWhoseCarrysTakerCannotBeReadIsJudgedWithoutTheCarry(t *testing.T) {
	// Arrange
	h := newFileHarness(t)
	ws, _ := h.workspace(t)
	hold := leaveHold(t, h, ws, sessionstate.HolderRestart)
	h.c.rendezvous[ws] = &entry{outgoing: unreadableTaker, run: newAdoptionRun()}
	carryFor(t, h, ws, Carry{Hold: &hold})

	// Act
	h.c.releaseStrandedHolds(context.Background(), holdsOf{}, nil)

	// Assert
	wantHold(t, h, ws, "")
	if !loggedError(h.log, opReleaseGone, "could not read who was taking up the carry of an unfinished adoption; a hold left on its workspace is judged without it") {
		t.Fatalf("the failed read was not recorded at ERROR")
	}
}

func TestARegistrationsClaimLeavesNoHold(t *testing.T) {
	// Arrange
	h := newFileHarness(t)
	ws, _ := h.workspace(t)
	leaveHold(t, h, ws, sessionstate.HolderRestart)
	left, leave := context.WithCancel(context.Background())
	leave()

	// Act: the registration's caller leaves once the claim is made.
	h.c.ServingClaimed(left, ws)

	// Assert
	wantHold(t, h, ws, "")
	wantToldOfHold(t, h, ws)
}

// A handover begun while the last daemon waited for its stragglers may leave a
// workspace nobody serves mid-move between two newer daemons.
func TestADaemonHandingOverReleasesNoHoldOnAWorkspaceNobodyServes(t *testing.T) {
	// Arrange: a straggler's adoption runs while the handover begins.
	h := newFileHarness(t)
	straggler, _ := h.workspace(t)
	if err := h.db.ReleaseServing(context.Background(), straggler, selfInstance); err != nil {
		t.Fatalf("ReleaseServing: %v", err)
	}
	h.c.joining = map[ids.WorkspaceID]bool{straggler: true}
	h.c.rendezvous[straggler] = &entry{outgoing: previousInstance, run: newAdoptionRun()}
	adopting, finish := make(chan struct{}), make(chan struct{})
	h.fleet.onAdopt = func(ids.WorkspaceID) { close(adopting); <-finish }
	// The last daemon's own release comes before this, so the hold left below is
	// only the later one's to judge.
	widened := make(chan struct{})
	h.merges.widened = sync.OnceFunc(func() { close(widened) })
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.c.afterElders(foundBesideElder(t, nil), true, nil)
	}()
	<-adopting
	<-widened
	slot, err := h.c.claimHandover(context.Background())
	if err != nil {
		t.Fatalf("claimHandover: %v", err)
	}
	h.c.mu.Lock()
	slot.sealed = true
	h.c.mu.Unlock()
	moving := servedBy(t, h, "the-newest")
	if err := h.db.ReleaseServing(context.Background(), moving, "the-newest"); err != nil {
		t.Fatalf("ReleaseServing: %v", err)
	}
	hold := leaveHold(t, h, moving, sessionstate.HolderRestart)

	// Act
	close(finish)
	awaitRecord(t, h, opAdopt, "this daemon began handing over itself while it did the last daemon's work, so the rest of it is the newest daemon's")

	// Assert
	wantServing(t, h, straggler, selfInstance)
	wantHold(t, h, moving, hold)
	h.c.abandonHandover(context.Background(), slot, nil, errFake)
	<-done
}
