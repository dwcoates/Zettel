package rollout

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/daemonaddr"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/lastdaemon/lastdaemontest"
	"zettel/daemon/internal/sessionlock"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/workspacestate"
)

// THE TAKEOVER RECOVERS WHAT NOTHING ADOPTED. A cold-started daemon's handover
// used to list none of its sessions, so its successor took over with their
// shims still running, locks held, served by no daemon (2026-09-24).

// orphan arranges a workspace whose shim a gone daemon left running: its lock
// is held, its serving row names a dead instance, and THIS daemon holds no
// client for it and was handed nothing for it.
func orphan(t *testing.T, h *harness) ids.WorkspaceID {
	t.Helper()
	ws, _ := h.workspace(t)
	return orphanOf(t, h, ws)
}

// orphanLinked is orphan on a LINKED worktree, which a test may close: a
// repository's lead, its main worktree, is never backlogged or closed.
func orphanLinked(t *testing.T, h *harness) ids.WorkspaceID {
	t.Helper()
	ws, _ := h.linkedWorkspace(t)
	return orphanOf(t, h, ws)
}

// orphanOf leaves ws as orphan describes.
func orphanOf(t *testing.T, h *harness, ws ids.WorkspaceID) ids.WorkspaceID {
	t.Helper()
	if err := h.db.ClaimServing(context.Background(), ws, ids.InstanceID("a-dead-instance")); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}
	h.fleet.mu.Lock()
	delete(h.fleet.live, ws)
	h.fleet.mu.Unlock()
	return ws
}

// takeOver runs the takeover of a joining successor and waits for every
// adoption it started.
func takeOver(h *harness) {
	h.c.mu.Lock()
	h.c.enterJoiningLocked()
	h.c.mu.Unlock()
	h.c.becomeIncumbent(nil)
	h.c.stragglerAdoptions.Wait()
}

func TestTheTakeoverAdoptsAShimNothingAdopted(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := orphan(t, h)

	// Act
	takeOver(h)

	// Assert
	if got := h.fleet.Adoptions(); !slices.Equal(got, []ids.WorkspaceID{ws}) {
		t.Fatalf("adoptions = %v, want the orphan adopted", got)
	}
}

// TestAnOrphanIsAdoptedUnderItsStartGate: a prompt that revives the workspace
// takes the same gate, so the two never dial one shim at once.
func TestAnOrphanIsAdoptedUnderItsStartGate(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := orphan(t, h)

	// Act
	h.c.recoverOrphan(context.Background(), lastdaemontest.Last(t, string(selfInstance)), ws, dlog.Context{dlog.KeyWorkspaceID: string(ws)})

	// Assert
	var got []string
	for _, step := range h.order.Taken() {
		if step == "hold_starts" || step == "adopt" || step == "release_starts" {
			got = append(got, step)
		}
	}
	if want := []string{"hold_starts", "adopt", "release_starts"}; !slices.Equal(got, want) {
		t.Fatalf("steps = %v, want %v", got, want)
	}
}

func TestTheTakeoverClaimsTheRecoveredOrphansWorkspace(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := orphan(t, h)

	// Act
	takeOver(h)

	// Assert
	owner, err := h.db.Serving(context.Background(), ws)
	if err != nil {
		t.Fatalf("Serving: %v", err)
	}
	if owner == nil || *owner != selfInstance {
		t.Fatalf("serving owner = %v, want this daemon so its next handover hands it over", owner)
	}
}

func TestTheTakeoverDialsNoShimForAFreeLock(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := orphan(t, h)
	lockOf(t, h, ws, sessionlock.StateFree)

	// Act
	takeOver(h)

	// Assert
	if got := h.fleet.Adoptions(); len(got) != 0 {
		t.Fatalf("adoptions = %v, want nothing dialed for a lock no shim holds", got)
	}
}

func TestTheTakeoverOfAFreeLock(t *testing.T) {
	tests := []struct {
		name      string
		parked    bool
		listening bool
		wantStood bool
	}{
		{name: "stands down the listening inert survivor of a shim that was not up", parked: true, listening: true, wantStood: true},
		{name: "holds nothing for a parked workspace no shim listens for", parked: true},
		{name: "stands down the listening inert survivor of a record that still reads running", listening: true, wantStood: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			ws := orphan(t, h)
			record, err := h.db.Workspace(context.Background(), ws)
			if err != nil {
				t.Fatalf("Workspace: %v", err)
			}
			if tt.parked {
				if err := h.db.ParkSession(context.Background(), ws, "", time.Now()); err != nil {
					t.Fatalf("ParkSession: %v", err)
				}
			}
			h.setLock(record.Dir, sessionlock.StateFree)
			h.fleet.mu.Lock()
			h.fleet.listening[ws] = tt.listening
			h.fleet.mu.Unlock()

			// Act
			takeOver(h)

			// Assert
			_, stood := h.fleet.InertAdoptionsAndStandDowns()
			if got := slices.Contains(stood, ws); got != tt.wantStood {
				t.Fatalf("stood down %v, want the survivor stood down: %v", stood, tt.wantStood)
			}
		})
	}
}

func TestTheTakeoverLeavesAClosedWorkspaceAlone(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := orphanLinked(t, h)
	if err := h.db.MarkFinished(context.Background(), ws, workspacestate.Finish{At: time.Now(), By: workspacestate.FinishByUser, Outcome: workspacestate.OutcomeAbandoned}); err != nil {
		t.Fatalf("MarkFinished: %v", err)
	}

	// Act
	takeOver(h)

	// Assert
	if got := h.fleet.Adoptions(); len(got) != 0 {
		t.Fatalf("adoptions = %v, want a closed workspace left alone", got)
	}
}

func TestTheTakeoverDoesNotReadAnUnreadableLockAsHeld(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := orphan(t, h)
	record, err := h.db.Workspace(context.Background(), ws)
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	h.setLock(record.Dir, sessionlock.StateUnknown)
	h.mu.Lock()
	h.lockErr[record.Dir] = errors.New("arranged: the lock could not be read")
	h.mu.Unlock()

	// Act
	takeOver(h)

	// Assert
	if got := h.fleet.Adoptions(); len(got) != 0 {
		t.Fatalf("adoptions = %v, want nothing adopted on a lock that could not be read", got)
	}
	if warns := levelRecords(records(h.log, opOrphans), dlog.LevelWarn); len(warns) != 1 {
		t.Fatalf("orphan WARN records = %d, want exactly one naming the unreadable lock", len(warns))
	}
}

func TestAnOrphanThatCannotBeAdoptedIsLoudAndNotKilled(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := orphan(t, h)
	h.fleet.mu.Lock()
	h.fleet.adoptErr[ws] = errors.New("arranged: the dial was refused")
	h.fleet.mu.Unlock()

	// Act
	takeOver(h)

	// Assert
	if errs := levelRecords(records(h.log, opOrphans), dlog.LevelError); len(errs) != 1 {
		t.Fatalf("orphan ERROR records = %d, want exactly one", len(errs))
	}
	if steps := h.order.Taken(); slices.Contains(steps, "force_kill") || slices.Contains(steps, "kill_session") {
		t.Fatalf("steps = %v, want no stop of any kind attempted", steps)
	}
}

func TestTheTakeoverLeavesAHandedOverWorkspaceToItsRendezvous(t *testing.T) {
	// Arrange: the manifest named this workspace, so the rendezvous (or the
	// straggler adoption) is what brings it over, never the orphan sweep.
	h := newHarness(t)
	ws := orphan(t, h)
	h.c.mu.Lock()
	h.c.joining = map[ids.WorkspaceID]bool{ws: true}
	h.c.owned = map[ids.WorkspaceID]bool{ws: true}
	h.c.mu.Unlock()

	// Act
	takeOver(h)

	// Assert
	if got := records(h.log, opOrphans); len(levelRecords(got, dlog.LevelInfo)) != 0 {
		t.Fatalf("orphan INFO records = %+v, want the sweep to leave a handed-over workspace alone", got)
	}
}

func TestTheTakeoverClaimsAnOrphanOnTheJoiningReadOnlyHandle(t *testing.T) {
	// Arrange: a successor handed NOTHING never promoted its handle inside
	// an adoption, so the takeover is the first writer it has (live deploy
	// 2026-09-24 15:07, `wsm: handle is read-only` x3).
	h := newFileHarness(t)
	ws := orphan(t, h)
	h.joiningHandle(t)

	// Act
	takeOver(h)

	// Assert
	owner, err := h.db.Serving(context.Background(), ws)
	if err != nil {
		t.Fatalf("Serving: %v", err)
	}
	if owner == nil || *owner != selfInstance {
		t.Fatalf("serving owner = %q, want this daemon: the takeover promotes before it claims", ids.Optional(owner))
	}
}

// refusingPromote is a state client whose promotion fails.
type refusingPromote struct{ State }

func (refusingPromote) Promote(context.Context) error {
	return errors.New("arranged: the writing handle could not be opened")
}

func TestATakeoverThatCannotPromoteRecoversNoOrphan(t *testing.T) {
	// Arrange
	h := newHarness(t)
	orphan(t, h)
	h.c.deps.DB = refusingPromote{State: h.db}

	// Act
	takeOver(h)

	// Assert
	if got := h.fleet.Adoptions(); len(got) != 0 {
		t.Fatalf("adoptions = %v, want no shim adopted whose claim could not be written", got)
	}
	if errs := levelRecords(records(h.log, opAdopt), dlog.LevelError); len(errs) != 1 {
		t.Fatalf("takeover ERROR records = %d, want exactly one naming the refused promotion", len(errs))
	}
}

// TestTheTakeoverStartsNoSessionForAFreeLock pins the owner's ruling of
// 2026-11-23, which replaced the 2026-10-02 one: a free lock is no session
// running, so the takeover starts none, and a record that still reads
// running has its end recorded.
func TestTheTakeoverStartsNoSessionForAFreeLock(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := orphan(t, h)
	record, err := h.db.Workspace(context.Background(), ws)
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	h.setLock(record.Dir, sessionlock.StateFree)

	// Act
	takeOver(h)

	// Assert
	if got := h.Started(); len(got) != 0 {
		t.Fatalf("started = %v, want none for a free lock", got)
	}
	session, _, err := h.db.Session(context.Background(), ws)
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if session.Terminal == nil || session.Terminal.Detail != staleDetail {
		t.Fatalf("terminal = %+v, want the stale record's end recorded", session.Terminal)
	}
}

func TestTheTakeoverStartsTheSessionOfAFreeLockAtAColdGate(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := orphan(t, h)
	lockOf(t, h, ws, sessionlock.StateFree)
	h.c.deps.DB = coldGatedDB{State: h.db, gated: []ids.WorkspaceID{ws}}

	// Act
	takeOver(h)

	// Assert
	if got := h.Started(); !slices.Equal(got, []ids.WorkspaceID{ws}) {
		t.Fatalf("started = %v, want the workspace at its cold gate started", got)
	}
}

func TestTheTakeoverStartsNoSessionForAHeldLock(t *testing.T) {
	// Arrange
	h := newHarness(t)
	orphan(t, h)

	// Act
	takeOver(h)

	// Assert
	if got := h.Started(); len(got) != 0 {
		t.Fatalf("started = %v, want none: the orphaned shim is adopted instead", got)
	}
}

func TestTheTakeoverStartsNoSessionForALiveClient(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)

	// Act
	takeOver(h)

	// Assert
	if got := h.Started(); len(got) != 0 {
		t.Fatalf("started = %v, want none for a workspace this daemon already serves", got)
	}
}

func TestTheTakeoverStartsNoSessionForAClosedWorkspace(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := orphanLinked(t, h)
	lockOf(t, h, ws, sessionlock.StateFree)
	if err := h.db.MarkFinished(context.Background(), ws, workspacestate.Finish{At: time.Now(), By: workspacestate.FinishByUser, Outcome: workspacestate.OutcomeAbandoned}); err != nil {
		t.Fatalf("MarkFinished: %v", err)
	}

	// Act
	takeOver(h)

	// Assert
	if got := h.Started(); len(got) != 0 {
		t.Fatalf("started = %v, want none for a closed workspace", got)
	}
}

func TestTheTakeoverLeavesAHandedOverWorkspaceToItsAdoption(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := orphan(t, h)
	lockOf(t, h, ws, sessionlock.StateFree)
	h.c.mu.Lock()
	if h.c.joining == nil {
		h.c.joining = map[ids.WorkspaceID]bool{}
	}
	h.c.joining[ws] = true
	if h.c.owned == nil {
		h.c.owned = map[ids.WorkspaceID]bool{}
	}
	h.c.owned[ws] = true
	h.c.mu.Unlock()

	// Act
	takeOver(h)

	// Assert
	if got := h.Started(); len(got) != 0 {
		t.Fatalf("started = %v, want none: the handover's own adoption decides a handed-over workspace", got)
	}
}

// EACH ROW NOBODY HANDED OVER IS SETTLED BY THE ORPHAN PASS'S OWN DECISION
// FOR IT, once (sidebar carry.go): after its start for a row it starts, after
// its adoption for a shim it recovers, and at once for a row it starts
// nothing for.
func TestTheTakeoverSettlesEachRowItDecidesOnce(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(t *testing.T, h *harness) ids.WorkspaceID
		// started is whether the row's settle must follow its start.
		started bool
	}{
		{name: "a row at a cold gate after its start raised the gate", started: true, arrange: func(t *testing.T, h *harness) ids.WorkspaceID {
			ws := orphan(t, h)
			lockOf(t, h, ws, sessionlock.StateFree)
			h.c.deps.DB = coldGatedDB{State: h.db, gated: []ids.WorkspaceID{ws}}
			return ws
		}},
		{name: "a row whose shim was not up at once", arrange: func(t *testing.T, h *harness) ids.WorkspaceID {
			ws := orphan(t, h)
			lockOf(t, h, ws, sessionlock.StateFree)
			return ws
		}},
		{name: "a row whose orphaned shim is adopted", arrange: func(t *testing.T, h *harness) ids.WorkspaceID {
			return orphan(t, h)
		}},
		{name: "a row this daemon already serves", arrange: func(t *testing.T, h *harness) ids.WorkspaceID {
			ws, _ := h.workspace(t)
			return ws
		}},
		{name: "a closed row", arrange: func(t *testing.T, h *harness) ids.WorkspaceID {
			ws := orphanLinked(t, h)
			if err := h.db.MarkFinished(context.Background(), ws, workspacestate.Finish{At: time.Now(), By: workspacestate.FinishByUser, Outcome: workspacestate.OutcomeAbandoned}); err != nil {
				t.Fatalf("MarkFinished: %v", err)
			}
			return ws
		}},
		{name: "a row whose lock could not be read", arrange: func(t *testing.T, h *harness) ids.WorkspaceID {
			ws := orphan(t, h)
			lockOf(t, h, ws, sessionlock.StateUnknown)
			return ws
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			ws := tc.arrange(t, h)

			// Act
			takeOver(h)

			// Assert
			// The closed row's repository's lead is settled too: it is its own row.
			if got := h.Settled(); slices.Index(got, ws) < 0 || slices.Index(got[slices.Index(got, ws)+1:], ws) >= 0 {
				t.Fatalf("settled = %v, want the row settled once", got)
			}
			taken := h.order.Taken()
			if started, settled := indexOf(taken, "start_session"), indexOf(taken, "facts_settled"); tc.started && (started < 0 || settled < started) {
				t.Fatalf("steps = %v, want the row settled after its start", taken)
			}
		})
	}
}

// A row handed over is its adoption's to settle: the takeover's orphan pass
// settles nothing for it.
func TestTheTakeoverSettlesNoHandedOverRow(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := orphan(t, h)
	lockOf(t, h, ws, sessionlock.StateFree)
	h.c.mu.Lock()
	h.c.joining = map[ids.WorkspaceID]bool{ws: true}
	h.c.owned = map[ids.WorkspaceID]bool{ws: true}
	h.c.mu.Unlock()

	// Act
	takeOver(h)

	// Assert
	if got := h.Settled(); len(got) != 0 {
		t.Fatalf("settled = %v, want nothing settled for a row its adoption owns", got)
	}
}

// WHILE AN OLDER DAEMON STILL RUNS, NO ROW NOBODY HANDED OVER IS SETTLED: the
// orphan pass that decides it waits for the older daemons, and the takeover's
// own settle settles no row (2026-11-25 12:32:56, three rows at a cold gate
// drawn `done` for seven seconds).
func TestATakeoverWithAnElderRunningSettlesNoRowUntilTheOrphanPassDecidesIt(t *testing.T) {
	// Arrange
	release := make(chan struct{})
	h := newHarness(t, withElder(t, release))
	ws := orphan(t, h)
	lockOf(t, h, ws, sessionlock.StateFree)
	h.c.deps.DB = coldGatedDB{State: h.db, gated: []ids.WorkspaceID{ws}}

	// Act: the takeover settles with the elder still running.
	takeOver(h)
	<-h.servingSettled

	// Assert
	if got := h.Settled(); len(got) != 0 {
		t.Fatalf("settled = %v, want no row settled while the elder runs", got)
	}

	// Act: the elder ends.
	close(release)
	<-h.c.eldersGoneSignal()

	// Assert
	if got := h.Settled(); !slices.Equal(got, []ids.WorkspaceID{ws}) {
		t.Fatalf("settled = %v, want the row settled once its start ended", got)
	}
}

// WHEN THE ORPHAN PASS WILL NOT RUN, every row nobody handed over is settled
// on the event that says so, and a handed-over row is still left to its
// adoption: nothing more will be established for the rest, and kept carried
// they would draw the incumbent's last arm for good.
func TestARowTheOrphanPassWillNotDecideIsSettledOnTheEventThatSaysSo(t *testing.T) {
	cases := []struct {
		name    string
		deps    func(d *Deps)
		arrange func(h *harness)
		record  string
	}{
		{
			name:    "a takeover that cannot promote its state handle",
			arrange: func(h *harness) { h.c.deps.DB = refusingPromote{State: h.db} },
			record:  "the state handle could not be promoted to writing",
		},
		{
			name: "a takeover whose wait for the older daemons fails",
			deps: withLocks(t, lastdaemontest.Locks{
				LivingFunc: func() ([]string, error) { return []string{"elder"}, nil },
				AwaitFunc: func(context.Context, []string) error {
					return errors.New("arranged: the life locks could not be watched")
				},
			}),
			arrange: func(*harness) {},
			record:  "the wait for the older daemons failed",
		},
		{
			name:    "a takeover that cannot read which older daemons run",
			deps:    withLocks(t, unreadableLocks(nil)),
			arrange: func(*harness) {},
			record:  "which older daemons still run could not be read",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			var h *harness
			settles := make(chan ids.WorkspaceID, 8)
			opts := []func(d *Deps){func(d *Deps) {
				record := d.FactsSettled
				d.FactsSettled = func(ws ids.WorkspaceID) {
					if h.isBuiltInLead(ws) {
						return
					}
					record(ws)
					settles <- ws
				}
			}}
			if tc.deps != nil {
				opts = append(opts, tc.deps)
			}
			h = newHarness(t, opts...)
			// Its session is only ever started by the orphan pass: a shim left
			// running would be recovered, and settled, at its daemon's end.
			undecided := orphan(t, h)
			lockOf(t, h, undecided, sessionlock.StateFree)
			handed, _ := h.workspace(t)
			h.c.mu.Lock()
			h.c.joining = map[ids.WorkspaceID]bool{handed: true}
			h.c.owned = map[ids.WorkspaceID]bool{handed: true}
			h.c.mu.Unlock()
			tc.arrange(h)

			// Act
			takeOver(h)
			<-settles

			// Assert
			if got := h.Settled(); !slices.Equal(got, []ids.WorkspaceID{undecided}) {
				t.Fatalf("settled = %v, want only the row nobody handed over", got)
			}
			rec, found := dlog.FindRecord(records(h.log, opOrphans), dlog.RecordQuery{Message: "the orphan pass will not run; the rows it would have decided are drawn from this daemon's own facts"})
			if !found || rec.Level != dlog.LevelInfo || rec.Context["why"] != tc.record || rec.Context["workspaces"] != 5 {
				t.Fatalf("record = %+v (found %v), want one INFO record naming why, for the undecided row and the merge queue and one-shots leads of each of the two repositories", rec, found)
			}
		})
	}
}

// retireRecordingDB is the harness's store with the takeover's park retire
// and roster read recorded in order; retired and retireErr, when set, answer
// the retire in place of the store.
type retireRecordingDB struct {
	State
	mu        sync.Mutex
	calls     []string
	retired   []ids.WorkspaceID
	retireErr error
}

func (d *retireRecordingDB) RetireParksInRemoteControl(ctx context.Context) ([]ids.WorkspaceID, error) {
	d.mu.Lock()
	d.calls = append(d.calls, "retire")
	d.mu.Unlock()
	if d.retireErr != nil {
		return nil, d.retireErr
	}
	if d.retired != nil {
		return d.retired, nil
	}
	return d.State.RetireParksInRemoteControl(ctx)
}

func (d *retireRecordingDB) ListWorkspaces(ctx context.Context) ([]workspacestate.Workspace, error) {
	d.mu.Lock()
	d.calls = append(d.calls, "list")
	d.mu.Unlock()
	return d.State.ListWorkspaces(ctx)
}

func (d *retireRecordingDB) Calls() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.calls)
}

// retireRecordingHarness is a harness whose controller reads its store through
// a retireRecordingDB that ARRANGE scripts.
func retireRecordingHarness(t *testing.T, arrange func(*retireRecordingDB)) (*harness, *retireRecordingDB) {
	t.Helper()
	recording := &retireRecordingDB{}
	h := newHarness(t, func(d *Deps) {
		recording.State = d.DB
		arrange(recording)
		d.DB = recording
	})
	return h, recording
}

func TestTheTakeoverRetiresTheParksInRemoteControlBeforeItListsTheWorkspaces(t *testing.T) {
	// Arrange
	h, db := retireRecordingHarness(t, func(*retireRecordingDB) {})
	orphan(t, h)

	// Act
	takeOver(h)

	// Assert
	calls := db.Calls()
	if retire, list := indexOf(calls, "retire"), indexOf(calls, "list"); retire < 0 || list < 0 || retire > list {
		t.Fatalf("calls = %v, want the retire before the roster read", calls)
	}
}

func TestTheTakeoverRecordsTheParksItRetired(t *testing.T) {
	// Arrange
	retired := []ids.WorkspaceID{"ws-parked-by-the-predecessor"}
	h, _ := retireRecordingHarness(t, func(d *retireRecordingDB) { d.retired = retired })

	// Act
	takeOver(h)

	// Assert
	rec, found := dlog.FindRecord(records(h.log, opOrphans), dlog.RecordQuery{
		Level:   dlog.LevelInfo,
		Message: "the takeover retired the parks an earlier build recorded for workspaces in remote control",
	})
	if !found {
		t.Fatalf("records = %+v, want the retire recorded", records(h.log, opOrphans))
	}
	if got, ok := rec.Context["workspaces"].([]ids.WorkspaceID); !ok || !slices.Equal(got, retired) {
		t.Fatalf("workspaces = %v, want %v", rec.Context["workspaces"], retired)
	}
}

func TestATakeoverWhoseParkRetireFailsIsLoggedAndGoesOn(t *testing.T) {
	// Arrange
	h, _ := retireRecordingHarness(t, func(d *retireRecordingDB) { d.retireErr = errors.New("rollout test: the retire failed") })
	ws := orphan(t, h)

	// Act
	takeOver(h)

	// Assert
	rec, found := dlog.FindRecord(records(h.log, opOrphans), dlog.RecordQuery{
		Message: "could not retire the parks an earlier build recorded for workspaces in remote control; the takeover goes on",
	})
	if !found || rec.Level != dlog.LevelError || rec.Context["cause"] != "rollout test: the retire failed" {
		t.Fatalf("record = %+v (%v), want the failure at ERROR with its cause", rec, found)
	}
	if got := h.fleet.Adoptions(); !slices.Equal(got, []ids.WorkspaceID{ws}) {
		t.Fatalf("adoptions = %v, want the pass to go on and adopt the orphan", got)
	}
}

// servedByAGoneDaemon leaves a workspace this daemon does not bring up (its
// worktree is gone) with a serving row naming a daemon that no longer runs.
func servedByAGoneDaemon(t *testing.T, h *harness) ids.WorkspaceID {
	t.Helper()
	ws, dir := h.linkedWorkspace(t)
	if err := h.db.ClaimServing(context.Background(), ws, ids.InstanceID("a-dead-instance")); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}
	h.fleet.mu.Lock()
	delete(h.fleet.live, ws)
	h.fleet.mu.Unlock()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("remove the worktree: %v", err)
	}
	return ws
}

func TestTheTakeoverReleasesTheServingRowsOfGoneDaemons(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := servedByAGoneDaemon(t, h)

	// Act
	takeOver(h)

	// Assert
	t.Run("the row no longer names the gone daemon", func(t *testing.T) {
		owner, err := h.db.Serving(context.Background(), ws)
		if err != nil {
			t.Fatalf("Serving: %v", err)
		}
		if owner != nil {
			t.Fatalf("serving owner = %q, want the row released", *owner)
		}
	})
	t.Run("the release is recorded with the workspace and the gone daemon", func(t *testing.T) {
		rec, found := dlog.FindRecord(records(h.log, opReleaseGone), dlog.RecordQuery{
			Level:   dlog.LevelInfo,
			Message: "the takeover released the serving rows naming daemons that no longer run",
		})
		if !found {
			t.Fatalf("records = %+v, want the release recorded", records(h.log, opReleaseGone))
		}
		if got, _ := rec.Context["workspaces"].([]string); !slices.Equal(got, []string{string(ws)}) {
			t.Fatalf("workspaces = %v, want %s", rec.Context["workspaces"], ws)
		}
		if got, _ := rec.Context["gone_instances"].([]string); !slices.Equal(got, []string{"a-dead-instance"}) {
			t.Fatalf("gone_instances = %v, want a-dead-instance", rec.Context["gone_instances"])
		}
	})
}

func TestTheTakeoverKeepsThisDaemonsOwnServingRows(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	if err := h.db.ClaimServing(context.Background(), ws, selfInstance); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}

	// Act
	takeOver(h)

	// Assert
	owner, err := h.db.Serving(context.Background(), ws)
	if err != nil {
		t.Fatalf("Serving: %v", err)
	}
	if owner == nil || *owner != selfInstance {
		t.Fatalf("serving owner = %v, want this daemon's own row kept", owner)
	}
}

// failingReleaseDB is a store whose release of the other instances' serving
// rows fails.
type failingReleaseDB struct {
	State
}

func (failingReleaseDB) ReleaseOthersServing(context.Context, lastdaemon.Last) ([]sessionstate.ServingRelease, error) {
	return nil, errors.New("rollout test: the release failed")
}

func TestATakeoverWhoseReleaseOfGoneServingRowsFailsIsLoggedAndGoesOn(t *testing.T) {
	// Arrange
	h := newHarness(t, func(d *Deps) { d.DB = failingReleaseDB{State: d.DB} })
	ws := orphan(t, h)

	// Act
	takeOver(h)

	// Assert
	t.Run("the failure is recorded at ERROR with its cause", func(t *testing.T) {
		rec, found := dlog.FindRecord(records(h.log, opReleaseGone), dlog.RecordQuery{
			Message: "could not release the serving rows naming daemons that no longer run; the takeover goes on",
		})
		if !found || rec.Level != dlog.LevelError || rec.Context["cause"] != "rollout test: the release failed" {
			t.Fatalf("record = %+v (%v), want the failure at ERROR with its cause", rec, found)
		}
	})
	t.Run("the takeover goes on and adopts the orphan", func(t *testing.T) {
		if got := h.fleet.Adoptions(); !slices.Equal(got, []ids.WorkspaceID{ws}) {
			t.Fatalf("adoptions = %v, want the orphan adopted", got)
		}
	})
}

// claimedThenDB runs THEN once an unconditional claim is made.
type claimedThenDB struct {
	State
	then func()
}

func (d claimedThenDB) ClaimServing(ctx context.Context, ws ids.WorkspaceID, instance ids.InstanceID) error {
	if err := d.State.ClaimServing(ctx, ws, instance); err != nil {
		return err
	}
	d.then()
	return nil
}

// withBootClaimHeld keeps the outgoing daemon's boot claim held, so an adoption
// that leaves every workspace owned takes nothing over by itself.
func withBootClaimHeld(d *Deps) {
	d.WriteDaemonAddr = func(context.Context) error { return daemonaddr.ErrClaimed }
}

// unreadableDB fails every read of one workspace's record.
type unreadableDB struct {
	State
	err error
}

func (d unreadableDB) Workspace(context.Context, ids.WorkspaceID) (workspacestate.Workspace, error) {
	return workspacestate.Workspace{}, d.err
}

// TestALookForALeftoverShimWaitsForNothingUnlessTheWorkspaceIsFinished: it ends
// every adoption, and a start may hold the gate of an open workspace.
func TestALookForALeftoverShimWaitsForNothingUnlessTheWorkspaceIsFinished(t *testing.T) {
	const (
		unread = "could not read whether the workspace is finished; a shim it may have left is not looked for"
		cut    = "the wait for the workspace's record ended before it told whether the workspace is finished; a shim it may have left is not looked for"
	)
	tests := []struct {
		name    string
		finish  bool
		readErr error
		// wantLevel and wantMessage are the one record of it, empty for none.
		wantLevel, wantMessage string
	}{
		{name: "an open workspace"},
		{name: "a finished one", finish: true},
		{name: "one purged meanwhile", readErr: state.ErrNotFound},
		{name: "one that cannot be read", readErr: errFake, wantLevel: "error", wantMessage: unread},
		{name: "a daemon that is exiting", readErr: context.Canceled, wantLevel: "info", wantMessage: cut},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			ws := orphanLinked(t, h)
			if tt.finish {
				finishAsALandingDoes(t, h, ws)
			}
			if tt.readErr != nil {
				h.c.deps.DB = unreadableDB{State: h.c.deps.DB, err: tt.readErr}
			}

			// Act
			finished := h.c.standDownLeftover(context.Background(), ws, dlog.Context{dlog.KeyWorkspaceID: string(ws)})

			// Assert
			if finished != tt.finish || (len(h.fleet.finishedLooks) == 1) != tt.finish {
				t.Fatalf("finished %v, looks %v; want %v", finished, h.fleet.finishedLooks, tt.finish)
			}
			if held := countOf(h.order.Taken(), "hold_starts") > 0; held != tt.finish {
				t.Fatalf("steps = %v, want the starts held %v", h.order.Taken(), tt.finish)
			}
			if tt.wantMessage != "" && !hasRecord(h, opOrphans, tt.wantLevel, tt.wantMessage) {
				t.Fatalf("records = %+v, want %q at %s", records(h.log, opOrphans), tt.wantMessage, tt.wantLevel)
			}
			if tt.wantMessage == "" && len(levelRecords(records(h.log, opOrphans), "error")) != 0 {
				t.Fatalf("records = %+v, want no ERROR", records(h.log, opOrphans))
			}
		})
	}
}

// TestAnOrphanWhoseWorkspaceFinishesHasItsShimStopped covers the two claims a
// recovery makes, the fleet's and its own, and a finish right after both.
func TestAnOrphanWhoseWorkspaceFinishesHasItsShimStopped(t *testing.T) {
	const refused = "the workspace finished before its unadopted shim was taken up; the shim is stopped"
	tests := []struct {
		name string
		meet func(*harness, *Deps, ids.WorkspaceID)
		// adopted is whether both claims were made before the finish.
		adopted bool
	}{
		{name: "the finish comes after both claims", adopted: true, meet: func(h *harness, d *Deps, ws ids.WorkspaceID) {
			d.DB = claimedThenDB{State: d.DB, then: func() { finishAsALandingDoes(t, h, ws) }}
		}},
		{name: "the fleet's claim is refused", meet: func(h *harness, _ *Deps, ws ids.WorkspaceID) {
			h.fleet.onAdopt = func(ids.WorkspaceID) { finishAsALandingDoes(t, h, ws) }
			h.fleet.adoptErr[ws] = fmt.Errorf("claim serving: %w", workspacestate.ErrFinished)
		}},
		{name: "the finish stops the shim under the dial", meet: func(h *harness, _ *Deps, ws ids.WorkspaceID) {
			h.fleet.onAdopt = func(ids.WorkspaceID) { finishAsALandingDoes(t, h, ws) }
			h.fleet.adoptErr[ws] = errFake
		}},
		{name: "its own claim is refused", meet: func(h *harness, _ *Deps, ws ids.WorkspaceID) {
			h.fleet.onAdopt = func(ids.WorkspaceID) { finishAsALandingDoes(t, h, ws) }
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			ws := orphanLinked(t, h)
			h.fleet.leftover = map[ids.WorkspaceID]bool{ws: true}
			tt.meet(h, &h.c.deps, ws)

			// Act
			adopted := h.c.adoptOrphan(context.Background(), lastdaemontest.Last(t, string(selfInstance)), ws, dlog.Context{dlog.KeyWorkspaceID: string(ws)})

			// Assert
			if errs := levelRecords(records(h.log, opOrphans), "error"); len(errs) != 0 {
				t.Fatalf("records = %+v, want no ERROR", errs)
			}
			if adopted || h.fleet.leftover[ws] {
				t.Fatalf("adopted %v, shim left running %v; want the finished workspace's shim stopped", adopted, h.fleet.leftover[ws])
			}
			if hasRecord(h, opOrphans, "info", refused) == tt.adopted {
				t.Fatalf("records = %+v, want a refused claim at INFO %v", records(h.log, opOrphans), !tt.adopted)
			}
		})
	}
}

// TestTheLastDaemonStopsAFinishedWorkspacesLeftoverShim: no daemon serves a
// finished workspace, so nothing else would ever stop a shim its finish left.
func TestTheLastDaemonStopsAFinishedWorkspacesLeftoverShim(t *testing.T) {
	const (
		stopped = "stood down the shim a finished workspace still had"
		failed  = "could not stand down the shim a finished workspace still has; it may live on with the workspace lock"
	)
	tests := []struct {
		name string
		// named is whether the handover's manifest named the workspace.
		named    bool
		leftover bool
		err      error
		// wantLevel and wantMessage are the one record of it, empty for none.
		wantLevel, wantMessage string
	}{
		{name: "one still runs", leftover: true, wantLevel: "info", wantMessage: stopped},
		{name: "one still runs for a workspace handed over here", named: true, leftover: true, wantLevel: "info", wantMessage: stopped},
		{name: "none does"},
		{name: "one that will not stop is recorded", err: errFake, wantLevel: "error", wantMessage: failed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: an open workspace beside it, which is never looked at.
			h := newHarness(t, withBootClaimHeld)
			ws := orphanLinked(t, h)
			finishAsALandingDoes(t, h, ws)
			if tt.named {
				arm(t, h, ws, Participants{})
			}
			h.workspace(t)
			h.fleet.leftover = map[ids.WorkspaceID]bool{ws: tt.leftover}
			h.fleet.leftoverErr = map[ids.WorkspaceID]error{ws: tt.err}

			// Act
			takeOver(h)

			// Assert
			if got := h.fleet.finishedLooks; !slices.Equal(got, []ids.WorkspaceID{ws}) {
				t.Fatalf("looked at %v, want the finished workspace alone", got)
			}
			for _, message := range []string{stopped, failed} {
				level := tt.wantLevel
				if message != tt.wantMessage {
					level = ""
				}
				for _, l := range []string{"info", "error"} {
					if got := hasRecord(h, opOrphans, l, message); got != (l == level) {
						t.Fatalf("%q at %s recorded = %v, want %v", message, l, got, l == level)
					}
				}
			}
		})
	}
}

// TestAFinishedWorkspacesShimIsLeftWhileAnElderRuns: the elder may be the one
// whose finish is stopping it.
func TestAFinishedWorkspacesShimIsLeftWhileAnElderRuns(t *testing.T) {
	// Arrange
	release := make(chan struct{})
	h := newHarness(t, withElder(t, release))
	ws := orphanLinked(t, h)
	finishAsALandingDoes(t, h, ws)

	// Act: the takeover settles with the elder still running.
	takeOver(h)
	<-h.servingSettled
	h.fleet.mu.Lock()
	looked := slices.Clone(h.fleet.finishedLooks)
	h.fleet.mu.Unlock()
	close(release)

	// Assert
	if len(looked) != 0 {
		t.Fatalf("looked at %v while the elder ran, want nothing", looked)
	}
}
