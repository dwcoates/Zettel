package drain

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/wsm"
)

// foldedHarness is a harness whose detached work runs on goroutines a test
// joins (settle).
type foldedHarness struct {
	*harness
	detached sync.WaitGroup
	ctx      context.Context
	cancel   context.CancelFunc

	mu sync.Mutex
	// runs close as each detached run returns, in the order they started.
	runs []chan struct{}
}

func newFoldedHarness(t *testing.T, adjust ...func(*Deps)) *foldedHarness {
	t.Helper()
	f := &foldedHarness{}
	f.ctx, f.cancel = context.WithCancel(context.Background())
	f.harness = newHarness(t, func(d *Deps) {
		d.Detach = func(_ ids.WorkspaceID, run func(context.Context)) {
			done := make(chan struct{})
			f.mu.Lock()
			f.runs = append(f.runs, done)
			f.mu.Unlock()
			f.detached.Add(1)
			go func() {
				defer f.detached.Done()
				defer close(done)
				run(f.ctx)
			}()
		}
		for _, a := range adjust {
			a(d)
		}
	})
	t.Cleanup(func() {
		f.cancel()
		f.detached.Wait()
	})
	return f
}

// awaitWait blocks until the code under test asks for its next wait, and
// answers its length.
func (f *foldedHarness) awaitWait(t *testing.T) time.Duration {
	t.Helper()
	return f.clock.NextAsked()
}

// settle moves the clock on by D and joins every detached run.
func (f *foldedHarness) settle(d time.Duration) {
	f.clock.Advance(d)
	f.detached.Wait()
}

// joinRun waits for detached run N (0-based, in the order they started) to end.
func (f *foldedHarness) joinRun(n int) {
	f.mu.Lock()
	run := f.runs[n]
	f.mu.Unlock()
	<-run
}

// TestNewRefusesWithoutAFoldRule pins the rule as REQUIRED wiring: without it a
// daemon that comes to own its workspaces would resume no fold's stand-down.
func TestNewRefusesWithoutAFoldRule(t *testing.T) {
	// Arrange
	deps := newHarness(t).c.deps
	deps.Folds = nil

	// Act
	_, err := New(deps)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "fold rule is required") {
		t.Fatalf("New = %v, want the missing fold rule refused", err)
	}
}

func TestAFoldedWorkspaceWaitsTheFoldsDelay(t *testing.T) {
	// Arrange
	f := newFoldedHarness(t)
	ws := f.collapsed(t)

	// Act
	f.c.StandDownFolded(ws)
	waited := f.awaitWait(t)

	// Assert: nothing is stood down while the wait stands.
	if waited != FoldStandDownDelay {
		t.Fatalf("waited %v, want %v", waited, FoldStandDownDelay)
	}
	if killed := f.stand.Killed(); len(killed) != 0 {
		t.Fatalf("kills = %+v before the delay, want none", killed)
	}
}

func TestTheDelayIsFiveMinutes(t *testing.T) {
	// Assert: the owner's request, 2026-10-30.
	if FoldStandDownDelay != 5*time.Minute {
		t.Fatalf("FoldStandDownDelay = %v, want 5m", FoldStandDownDelay)
	}
}

func TestAConfiguredFoldDelayIsTheWait(t *testing.T) {
	// Arrange: a compressed delay.
	f := newFoldedHarness(t, func(d *Deps) { d.FoldDelay = time.Millisecond })
	ws := f.collapsed(t)

	// Act
	f.c.StandDownFolded(ws)

	// Assert
	if waited := f.awaitWait(t); waited != time.Millisecond {
		t.Fatalf("waited %v, want the configured 1ms", waited)
	}
}

func TestAFoldedWorkspaceIsStoodDownOnceTheDelayIsOver(t *testing.T) {
	// Arrange
	f := newFoldedHarness(t)
	ws := f.collapsed(t)
	f.c.StandDownFolded(ws)
	f.awaitWait(t)

	// Act
	f.settle(FoldStandDownDelay)

	// Assert
	killed := f.stand.Killed()
	if len(killed) != 1 || killed[0].WS != ws || killed[0].Force {
		t.Fatalf("kills = %+v, want one graceful stand-down", killed)
	}
	if _, ok := dlog.FindRecord(f.log.Records(), dlog.RecordQuery{Level: "info", Operation: opFolded, Message: "a folded workspace's delay is over; its stand-down is asked for"}); !ok {
		t.Fatal("no record of the delay's end")
	}
}

func TestAFoldsStandDownHibernatesTheSessionBeforeKillingIt(t *testing.T) {
	// Arrange.
	f := newFoldedHarness(t)
	killedAtHibernate := -1
	// onHibernate runs under the stand's own lock, so the field is read as is.
	f.stand.onHibernate = func() { killedAtHibernate = len(f.stand.killed) }
	ws := f.collapsed(t)

	// Act.
	f.c.StandDownFolded(ws)
	f.awaitWait(t)
	f.settle(FoldStandDownDelay)

	// Assert: the directive reached a session nothing had stopped, and the
	// graceful stand-down followed it.
	if killedAtHibernate != 0 {
		t.Fatalf("kills when the hibernate arrived = %d, want it sent before any (-1 is never sent)", killedAtHibernate)
	}
	killed := f.stand.Killed()
	if len(killed) != 1 || killed[0].WS != ws || killed[0].Force {
		t.Fatalf("kills = %+v, want one unforced stand-down of %s", killed, ws)
	}
}

func TestASupersededWaitStandsNothingDown(t *testing.T) {
	// Arrange: folded, then folded again.
	f := newFoldedHarness(t)
	ws := f.collapsed(t)
	f.c.StandDownFolded(ws)
	f.awaitWait(t)
	f.clock.Advance(time.Minute)
	f.c.StandDownFolded(ws)
	f.awaitWait(t)

	// Act: the first fold's wait ends, and its run returns.
	f.clock.Advance(FoldStandDownDelay - time.Minute)
	f.joinRun(0)

	// Assert
	if killed := f.stand.Killed(); len(killed) != 0 {
		t.Fatalf("kills = %+v after a superseded wait, want none", killed)
	}
	if _, ok := dlog.FindRecord(f.log.Records(), dlog.RecordQuery{Level: "debug", Operation: opFolded, Message: "a later collapse superseded this wait; its own wait stands the session down"}); !ok {
		t.Fatal("no record of the superseded wait")
	}
}

func TestTheLatestWaitStandsTheSessionDown(t *testing.T) {
	// Arrange: folded, then folded again, the second wait the shorter one, so it
	// ends first.
	f := newFoldedHarness(t)
	ws := f.collapsed(t)
	f.c.StandDownFolded(ws)
	f.awaitWait(t)
	f.c.deps.FoldDelay = time.Minute
	f.c.StandDownFolded(ws)
	f.awaitWait(t)

	// Act: the latest fold's wait ends, then the superseded one's.
	f.clock.Advance(time.Minute)
	f.joinRun(1)
	f.settle(FoldStandDownDelay - time.Minute)

	// Assert
	if killed := f.stand.Killed(); len(killed) != 1 || killed[0].WS != ws {
		t.Fatalf("kills = %+v, want the latest wait's stand-down", killed)
	}
}

func TestASectionExpandedDuringTheDelayKeepsItsSession(t *testing.T) {
	// Arrange
	f := newFoldedHarness(t)
	ws := f.collapsed(t)
	f.c.StandDownFolded(ws)
	f.awaitWait(t)
	record, err := f.db.Workspace(context.Background(), ws)
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	if err := f.db.SetRepositoryFolded(context.Background(), record.Repo, false); err != nil {
		t.Fatalf("SetRepositoryFolded: %v", err)
	}

	// Act
	f.settle(FoldStandDownDelay)

	// Assert
	if killed := f.stand.Killed(); len(killed) != 0 {
		t.Fatalf("kills = %+v, want the expanded section's session kept", killed)
	}
}

func TestADaemonLeavingDuringTheDelayStandsNothingDown(t *testing.T) {
	// Arrange
	f := newFoldedHarness(t)
	ws := f.collapsed(t)
	f.c.StandDownFolded(ws)
	f.awaitWait(t)

	// Act
	f.cancel()
	f.detached.Wait()

	// Assert
	if killed := f.stand.Killed(); len(killed) != 0 {
		t.Fatalf("kills = %+v, want none once the daemon leaves", killed)
	}
	rec, ok := dlog.FindRecord(f.log.Records(), dlog.RecordQuery{Level: "info", Operation: opFolded, Message: "the daemon is leaving; a folded workspace's stand-down is not taken"})
	if !ok || rec.Context[dlog.KeyWorkspaceID] != string(ws) {
		t.Fatalf("record = %+v, want the leave recorded with the workspace", rec)
	}
}

func TestACollapsedSubsectionsWorkspaceIsStoodDown(t *testing.T) {
	// Arrange: a workspace filed in a subsection the user collapsed.
	h := newHarness(t)
	ws := h.sectionable(t, instant)
	h.inCollapsedSubsection(t, ws)

	// Act
	h.c.StandDownWithheld(ws, WithheldCacheLapse)

	// Assert
	if killed := h.stand.Killed(); len(killed) != 1 || killed[0].WS != ws {
		t.Fatalf("kills = %+v, want the collapsed subsection's workspace stood down", killed)
	}
}

// inCollapsedSubsection files ws in a new subsection of its repository and
// collapses it.
func (h *harness) inCollapsedSubsection(t *testing.T, ws ids.WorkspaceID) {
	t.Helper()
	ctx := context.Background()
	record, err := h.db.Workspace(ctx, ws)
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	sub, err := h.db.CreateSubsection(ctx, record.Repo, "folded")
	if err != nil {
		t.Fatalf("CreateSubsection: %v", err)
	}
	if err := h.db.PlaceWorkspaces(ctx, []ids.WorkspaceID{ws}, &sub.ID, viewstate.AtEnd{}); err != nil {
		t.Fatalf("PlaceWorkspaces: %v", err)
	}
	if err := h.db.SetSubsectionFolded(ctx, sub.ID, true); err != nil {
		t.Fatalf("SetSubsectionFolded: %v", err)
	}
}

// resumeFailingDB fails one of the reads ResumeFolded makes.
type resumeFailingDB struct {
	wsm.DB
	list, arrangement, sessions error
}

func (d resumeFailingDB) ListWorkspaces(ctx context.Context) ([]workspacestate.Workspace, error) {
	if d.list != nil {
		return nil, d.list
	}
	return d.DB.ListWorkspaces(ctx)
}

func (d resumeFailingDB) ReadArrangement(ctx context.Context) (viewstate.Arrangement, error) {
	if d.arrangement != nil {
		return viewstate.Arrangement{}, d.arrangement
	}
	return d.DB.ReadArrangement(ctx)
}

func (d resumeFailingDB) Sessions(ctx context.Context) ([]sessionstate.Session, error) {
	if d.sessions != nil {
		return nil, d.sessions
	}
	return d.DB.Sessions(ctx)
}

func TestResumeFoldedWaitsTheDelayForEveryRunningSessionAFoldWithholds(t *testing.T) {
	// Arrange: a folded workspace whose session outlived the daemon that
	// started its wait.
	f := newFoldedHarness(t)
	ws := f.collapsed(t)

	// Act
	f.c.ResumeFolded(context.Background())
	waited := f.awaitWait(t)
	f.settle(FoldStandDownDelay)

	// Assert
	if waited != FoldStandDownDelay {
		t.Fatalf("waited %v, want the fold's delay %v", waited, FoldStandDownDelay)
	}
	if killed := f.stand.Killed(); len(killed) != 1 || killed[0].WS != ws || killed[0].Force {
		t.Fatalf("kills = %+v, want one graceful stand-down of %s", killed, ws)
	}
	rec, ok := dlog.FindRecord(f.log.Records(), dlog.RecordQuery{Level: "info", Operation: opFolded, Message: "resumed the folds' stand-downs for the running sessions they withhold"})
	if !ok {
		t.Fatal("no record of the resumed folds")
	}
	if resumed, _ := rec.Context["resumed"].([]string); len(resumed) != 1 || resumed[0] != string(ws) {
		t.Fatalf("resumed = %v, want [%s]", rec.Context["resumed"], ws)
	}
}

func TestResumeFoldedResumesNothingForASessionAFoldDoesNotWithhold(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(t *testing.T, f *foldedHarness) ids.WorkspaceID
		spared  bool
	}{
		{
			name: "a workspace no fold withholds",
			arrange: func(t *testing.T, f *foldedHarness) ids.WorkspaceID {
				return f.workspace(t, instant)
			},
		},
		{
			name: "a folded workspace whose session already ended",
			arrange: func(t *testing.T, f *foldedHarness) ids.WorkspaceID {
				ws := f.collapsed(t)
				if err := f.db.ParkSession(context.Background(), ws, "parked", instant); err != nil {
					t.Fatalf("SetSessionTerminal: %v", err)
				}
				return ws
			},
		},
		{
			name: "a folded one-shot, which a fold spares",
			arrange: func(t *testing.T, f *foldedHarness) ids.WorkspaceID {
				// A one-shot is a created workspace, so a linked worktree.
				ws := f.fold(t, f.linkedWorkspace(t, instant))
				f.oneShot(t, ws)
				return ws
			},
			spared: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newFoldedHarness(t)
			ws := tc.arrange(t, f)

			// Act
			f.c.ResumeFolded(context.Background())

			// Assert
			if asked := f.clock.Asked(); len(asked) != 0 {
				t.Fatalf("waits of %v were asked for, want none", asked)
			}
			rec, ok := dlog.FindRecord(f.log.Records(), dlog.RecordQuery{Level: "info", Operation: opFolded, Message: "resumed the folds' stand-downs for the running sessions they withhold"})
			if !ok {
				t.Fatal("no record of the resumed folds")
			}
			if resumed, _ := rec.Context["resumed"].([]string); len(resumed) != 0 {
				t.Fatalf("resumed = %v, want none", resumed)
			}
			spared, _ := rec.Context["spared"].(map[string]string)
			if _, got := spared[string(ws)]; got != tc.spared {
				t.Fatalf("spared = %v, want %s spared: %v", spared, ws, tc.spared)
			}
		})
	}
}

func TestResumeFoldedResumesNothingForAFoldedWorkspaceOfTopPriority(t *testing.T) {
	tests := []struct {
		name     string
		priority workspacestate.Priority
		resumed  int
	}{
		{name: "P0.5", priority: workspacestate.PriorityP05, resumed: 0},
		{name: "P1", priority: workspacestate.PriorityP1, resumed: 0},
		{name: "P2", priority: workspacestate.PriorityP2, resumed: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFoldedHarness(t)
			ws := f.collapsed(t)
			if err := f.db.SetPriority(context.Background(), ws, &tt.priority); err != nil {
				t.Fatalf("SetPriority: %v", err)
			}

			// Act
			f.c.ResumeFolded(context.Background())

			// Assert
			rec, ok := dlog.FindRecord(f.log.Records(), dlog.RecordQuery{Level: "info", Operation: opFolded, Message: "resumed the folds' stand-downs for the running sessions they withhold"})
			if !ok {
				t.Fatal("no record of the resumed folds")
			}
			if resumed, _ := rec.Context["resumed"].([]string); len(resumed) != tt.resumed {
				t.Fatalf("resumed = %v, want %d", resumed, tt.resumed)
			}
		})
	}
}

func TestResumeFoldedRecordsAFailedReadAndResumesNothing(t *testing.T) {
	cases := []struct {
		name    string
		db      func(wsm.DB) wsm.DB
		message string
	}{
		{
			name:    "the workspaces cannot be listed",
			db:      func(db wsm.DB) wsm.DB { return resumeFailingDB{DB: db, list: errors.New("list failed")} },
			message: "could not list the workspaces to resume the folds' stand-downs; none is resumed",
		},
		{
			name:    "the folds cannot be read",
			db:      func(db wsm.DB) wsm.DB { return resumeFailingDB{DB: db, arrangement: errors.New("arrangement failed")} },
			message: "could not read the folds to resume their stand-downs; none is resumed",
		},
		{
			name:    "the sessions cannot be read",
			db:      func(db wsm.DB) wsm.DB { return resumeFailingDB{DB: db, sessions: errors.New("sessions failed")} },
			message: "could not read the sessions to resume the folds' stand-downs; none is resumed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a folded workspace with a running session.
			f := newFoldedHarness(t)
			f.collapsed(t)
			f.c.deps.DB = tc.db(f.c.deps.DB)

			// Act
			f.c.ResumeFolded(context.Background())

			// Assert
			if asked := f.clock.Asked(); len(asked) != 0 {
				t.Fatalf("waits of %v were asked for, want none", asked)
			}
			rec, ok := dlog.FindRecord(f.log.Records(), dlog.RecordQuery{Level: "error", Operation: opFolded, Message: tc.message})
			if !ok {
				t.Fatalf("no error record %q; records = %+v", tc.message, f.log.Records())
			}
			if rec.Context["cause"] == nil {
				t.Fatalf("record context = %+v, want the cause", rec.Context)
			}
		})
	}
}

func TestResumeFoldedCutByTheDaemonsExitIsRecordedAtDebug(t *testing.T) {
	cases := []struct {
		name    string
		db      func(wsm.DB) wsm.DB
		message string
	}{
		{name: "the workspaces' list", db: func(db wsm.DB) wsm.DB { return resumeFailingDB{DB: db, list: context.Canceled} },
			message: "the workspaces' list for the folds' stand-downs ended with this daemon's context; none is resumed"},
		{name: "the folds' read", db: func(db wsm.DB) wsm.DB { return resumeFailingDB{DB: db, arrangement: context.Canceled} },
			message: "the folds' read for the folds' stand-downs ended with this daemon's context; none is resumed"},
		{name: "the sessions' read", db: func(db wsm.DB) wsm.DB { return resumeFailingDB{DB: db, sessions: context.Canceled} },
			message: "the sessions' read for the folds' stand-downs ended with this daemon's context; none is resumed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a folded workspace with a running session, its daemon exiting.
			f := newFoldedHarness(t)
			f.collapsed(t)
			f.c.deps.DB = tc.db(f.c.deps.DB)

			// Act
			f.c.ResumeFolded(context.Background())

			// Assert
			if _, ok := dlog.FindRecord(f.log.Records(), dlog.RecordQuery{Level: "debug", Operation: opFolded, Message: tc.message}); !ok {
				t.Fatalf("no debug record %q; records = %+v", tc.message, f.log.Records())
			}
			if rec, ok := dlog.FindRecord(f.log.Records(), dlog.RecordQuery{Level: "error", Operation: opFolded}); ok {
				t.Fatalf("an exit's cut was recorded at ERROR: %+v", rec)
			}
		})
	}
}
