package boot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"zettel/daemon/internal/tempdirs/tempdirstest"
	"zettel/daemon/internal/wsm/wsmtest"

	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/workspacestate"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/lastdaemon/lastdaemontest"
	"zettel/daemon/internal/merge"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/restarttiming/restarttimingtest"
	"zettel/daemon/internal/rollout"
	"zettel/daemon/internal/sessionlock"
	"zettel/daemon/internal/shimclient"
	"zettel/daemon/internal/shimsocket"
	"zettel/daemon/internal/stateroot"
	"zettel/daemon/internal/wsm"
)

// instant is the fixed instant every test stamps with: no test in this package
// reads the wall clock.
var instant = time.Date(2026, 9, 1, 9, 0, 0, 0, time.UTC)

// fakeSupervisor answers Adopt from a script. Spawn is deliberately absent: a
// boot that spawned a shim would have killed and restarted a conversation the
// whole sequence exists to preserve, so a call to it fails the test.
type fakeSupervisor struct {
	shimclient.Supervisor
	mu sync.Mutex
	// adopted records every workspace Adopt was called for, in order.
	adopted []ids.WorkspaceID
	// dialed records the socket path each Adopt was handed, which is what the
	// generation resolution's own test reads back.
	dialed []string
	// err, when set, is what Adopt answers instead of a client.
	err error
	// hang makes Adopt wait out its context instead of answering, which is
	// what the real supervisor does for a survivor whose lock reads HELD and
	// whose socket path is gone: shimclient.bringUp redials that forever.
	hang bool
	// standingDown is the supervisor's stand-down latch.
	standingDown bool
}

func (s *fakeSupervisor) Adopt(ctx context.Context, ws ids.WorkspaceID, _, udsPath string) (shimclient.Client, error) {
	s.mu.Lock()
	s.adopted = append(s.adopted, ws)
	s.dialed = append(s.dialed, udsPath)
	hang, err := s.hang, s.err
	s.mu.Unlock()
	if hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	return &fakeShimClient{pid: adoptedShimPID}, nil
}

// adoptedShimPID is the pid every adopted fake shim answers, so the bounce
// accounting's record of WHICH process survived has something real to name.
const adoptedShimPID = 4242

// fakeShimClient is an adopted shim client. Only PID is answered: the boot
// sequence reads nothing else off an adopted client, and a verb it does not
// call has no honest fake.
type fakeShimClient struct {
	shimclient.Client
	pid int
}

func (c *fakeShimClient) PID() int { return c.pid }

// settleAsk is one ask of the harness's missing-directory settler.
type settleAsk struct {
	op      string
	statErr error
}

// hasRecord reports whether the boot logged a record at level under operation.
func (h *harness) hasRecord(level, operation string) bool {
	_, ok := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: level, Operation: operation})
	return ok
}

func (s *fakeSupervisor) paths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.dialed...)
}

func (s *fakeSupervisor) calls() []ids.WorkspaceID {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]ids.WorkspaceID(nil), s.adopted...)
}

// orphanCloser is the store's close of a workspace's orphaned turns.
type orphanCloser interface {
	CloseOrphans(ctx context.Context, ws ids.WorkspaceID, at time.Time, cut promptstate.OrphanCut) (promptstate.OrphanReport, error)
}

// fakeQueue is the prompt queue's restore half and its orphan door. Every
// other verb is absent: the boot sequence calls exactly these two.
type fakeQueue struct {
	promptqueue.Queue
	mu  sync.Mutex
	err error
	// orphans is where the door closes them: the harness's own store, or one a
	// test has fail.
	orphans orphanCloser
	// leaseChanged records every OnLeaseChanged, in order.
	leaseChanged []ids.WorkspaceID
	// reconnects records every ReleaseReconnectHolds, in order.
	reconnects []ids.WorkspaceID
	// drives counts every DriveArrivalWaits; reconnectsAtDrive is how many
	// releases had been asked for when the first was; driveErr answers it.
	drives            int
	reconnectsAtDrive int
	driveErr          error
}

// DriveArrivalWaits records the boot's drive of the arrival waits.
func (q *fakeQueue) DriveArrivalWaits(context.Context) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.drives == 0 {
		q.reconnectsAtDrive = len(q.reconnects)
	}
	q.drives++
	return q.driveErr
}

// ReleaseReconnectHolds records the release the boot asked for.
func (q *fakeQueue) ReleaseReconnectHolds(ws ids.WorkspaceID) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.reconnects = append(q.reconnects, ws)
}

// CloseOrphans is the queue's door.
func (q *fakeQueue) CloseOrphans(ctx context.Context, ws ids.WorkspaceID, at time.Time, cut promptstate.OrphanCut) (promptstate.OrphanReport, error) {
	return q.orphans.CloseOrphans(ctx, ws, at, cut)
}

func (q *fakeQueue) RestoreHolds(context.Context) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.err
}

// OnLeaseChanged records the workspaces whose lease set the boot changed.
func (q *fakeQueue) OnLeaseChanged(ws ids.WorkspaceID) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.leaseChanged = append(q.leaseChanged, ws)
}

// leaseChanges answers the workspaces the queue was told about, in order.
func (q *fakeQueue) leaseChanges() []ids.WorkspaceID {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]ids.WorkspaceID(nil), q.leaseChanged...)
}

// fakeMerge is the merge orchestrator's recovery half.
type fakeMerge struct {
	merge.Orchestrator
	mu        sync.Mutex
	recovered int
	err       error
	// published counts PublishRosterQueues calls; publishErr is their answer.
	published  int
	publishErr error
}

func (m *fakeMerge) PublishRosterQueues(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.published++
	return m.publishErr
}

func (m *fakeMerge) publications() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.published
}

func (m *fakeMerge) Recover(_ context.Context, last lastdaemon.Last) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !last.Proven() {
		return lastdaemon.ErrUnproven
	}
	m.recovered++
	return m.err
}

func (m *fakeMerge) recoveries() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.recovered
}

// fakeRollout answers the two halves the boot uses: the manifest
// reconciliation every boot runs, and the join a successor runs.
type fakeRollout struct {
	rollout.Controller
	mu sync.Mutex
	// bound reports whether the boot had bound the views when Reconcile ran,
	// read through boundNow.
	boundNow         func() bool
	boundAtReconcile bool
	// dispositions is what Reconcile answers.
	dispositions []rollout.Disposition
	reconcileErr error
	joins        int
	joinErr      error
	// publishedNow reads how many roster queue publications the boot had
	// made, and publishedAtJoin is that count when Join ran.
	publishedNow    func() int
	publishedAtJoin int
	// adopted and unadopted are the survivor sets the boot handed Reconcile,
	// which is what the no-manifest accounting keys on.
	adopted   []rollout.AdoptedSession
	unadopted []rollout.UnadoptedSession
	// onReconcile runs inside Reconcile, where the real controller records
	// the bounce dispositions as faults.
	onReconcile func()
	// takenUp is the adopted set TakeUpCarries was handed, takeUpErr what it
	// answers, and onTakeUp / onFinish run inside TakeUpCarries and
	// FinishCarries, so a test reads what the boot had done by then.
	takenUp   []ids.WorkspaceID
	takeUpErr error
	onTakeUp  func()
	finishes  int
	onFinish  func()
}

func (r *fakeRollout) TakeUpCarries(_ context.Context, adopted []ids.WorkspaceID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.takenUp = append([]ids.WorkspaceID(nil), adopted...)
	if r.onTakeUp != nil {
		r.onTakeUp()
	}
	return r.takeUpErr
}

func (r *fakeRollout) FinishCarries(context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.finishes++
	if r.onFinish != nil {
		r.onFinish()
	}
}

func (r *fakeRollout) Reconcile(_ context.Context, survivors rollout.Survivors) ([]rollout.Disposition, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.adopted = append([]rollout.AdoptedSession(nil), survivors.Adopted...)
	r.unadopted = append([]rollout.UnadoptedSession(nil), survivors.Unadopted...)
	if r.onReconcile != nil {
		r.onReconcile()
	}
	if r.boundNow != nil {
		r.boundAtReconcile = r.boundNow()
	}
	if r.reconcileErr != nil {
		return nil, r.reconcileErr
	}
	return append([]rollout.Disposition(nil), r.dispositions...), nil
}

func (r *fakeRollout) Join(context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.publishedNow != nil {
		r.publishedAtJoin = r.publishedNow()
	}
	r.joins++
	return r.joinErr
}

func (r *fakeRollout) joinCalls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.joins
}

// failingHolds is a state client whose held-prompt read fails, which is how a
// CORRUPT durable record manifests: the whole load refuses and nothing is
// restored.
type failingHolds struct {
	State
	err error
}

func (d failingHolds) AllHeldPrompts(context.Context) ([]promptstate.HeldPrompt, error) {
	return nil, d.err
}

// bringingEdge is one BringingUp call the boot made.
type bringingEdge struct {
	ws       ids.WorkspaceID
	underWay bool
}

// harness is one boot sequence under test with every fake reachable.
type harness struct {
	// restarts keeps what the boot's bring-up timed.
	restarts *restarttimingtest.Recorder
	// onFile is whether db is a real wsm.db in the state root (newFileHarness).
	onFile bool
	// binds counts the boot's BindViews calls; bindErr is what they answer.
	binds   atomic.Int32
	bindErr error
	// mainEnsures counts the boot's EnsureMainWorktrees calls; mainEnsureErr
	// is what they answer.
	mainEnsures   atomic.Int64
	mainEnsureErr error
	// homeEnsures counts the boot's EnsureHomeRepository calls; homeEnsureErr
	// is what they answer, and mainEnsuresAtHome is how many EnsureMainWorktrees
	// calls had run when the last one was made.
	homeEnsures       atomic.Int64
	homeEnsureErr     error
	mainEnsuresAtHome int64
	// nukeFinishes counts the boot's FinishOwedPurges calls; finishNukes, when
	// set, is what each does, and nukeFinishErr is what they answer.
	nukeFinishes  atomic.Int64
	finishNukes   func(ctx context.Context)
	nukeFinishErr error
	// moveFinishes counts the boot's FinishMovingMoves calls; finishMoves,
	// when set, is what each does, and moveFinishErr is what they answer.
	moveFinishes  atomic.Int64
	finishMoves   func(ctx context.Context)
	moveFinishErr error
	// threadOpens counts the boot's OpenThreads calls;
	// threadOpenErr fails them.
	threadOpens   atomic.Int64
	threadOpenErr error
	// reposAtMainEnsure is the registry's repositories as the last
	// EnsureMainWorktrees call found them.
	reposAtMainEnsure []workspacestate.Repository
	// restore answers the boot's missing-directory settler whether it
	// recreated the tree; nil answers "nothing to restore from", which is
	// what every arrangement that does not name a branch means, and a tree
	// not recreated is closed by the daemon as the settlement does.
	// restoreAsked records every workspace it was asked about, in order, and
	// settleAsked the operation and stat error each ask carried. settleErr
	// fails the settlement, as a close that could not be written does.
	restore      func(workspacestate.Workspace) (bool, error)
	restoreAsked []ids.WorkspaceID
	settleAsked  []settleAsk
	settleErr    error
	// settleLeavesOpen has the settlement close nothing, as it does while an
	// interrupted move of the workspace stands.
	settleLeavesOpen bool
	// vacated are the repositories whose ready worktrees the boot removed, and
	// vacationsReleased how many of them it let go again; vacateErr fails it.
	vacated           []string
	vacationsReleased int
	vacateErr         error
	// repoDir is the repository every registered workspace belongs to. It is
	// a directory of its own that outlives every workspace directory a test
	// removes: a worktree's removal is not its repository's, and a
	// repository whose directory is gone is retired at boot
	// (retireGoneRepositories).
	repoDir    string
	seq        Sequence
	deps       Deps
	db         wsm.DB
	supervisor *fakeSupervisor
	queue      *fakeQueue
	merge      *fakeMerge
	rollout    *fakeRollout
	log        *dlog.TestSurfaces
	// installed records every workspace whose adopted client was installed.
	installed []ids.WorkspaceID
	// sessionsAdopted records every adopted survivor stated to hold a session.
	sessionsAdopted []ids.WorkspaceID
	// probes is the scripted lock state per workspace directory.
	probes map[string]sessionlock.State
	// probeErrs is the scripted probe error per workspace directory.
	probeErrs map[string]error
	// socketProbes is the scripted listener state per socket path. An unset
	// path answers ABSENT, which is the ordinary "nothing ever bound here".
	socketProbes map[string]shimsocket.State
	// socketProbeErrs is the scripted socket-probe error per socket path.
	socketProbeErrs map[string]error
	// bringingMu guards bringing: the bring-up lowers it from concurrent
	// goroutines.
	bringingMu sync.Mutex
	// bringing records every BringingUp edge, in order.
	bringing []bringingEdge
	// unserved records every workspace the reconciliation marked unserved.
	unserved []ids.WorkspaceID
	// ensures counts the bring-up's EnsureServices calls; ensureErr is what
	// they answer.
	ensures   atomic.Int32
	ensureErr error
	// startedMu guards started: the bring-up starts its workspaces on
	// concurrent goroutines.
	startedMu sync.Mutex
	// started records every workspace the bring-up started, in the order the
	// starts happened to begin.
	started []ids.WorkspaceID
	// startErrs is the scripted start failure per workspace.
	startErrs map[ids.WorkspaceID]error
}

// newHarness builds a boot sequence over a REAL WSM store: the registry, the
// leases and the held prompts are what the sequence's behavior is made of, so
// they are exercised for real rather than faked.
//
// THE STORE LIVES IN MEMORY (wsm.OpenInMemory) -- the same schema and the same
// tail of Open as the file. A test whose subject is a second process's handle
// on the same file (previousProcessLease) uses newFileHarness, and
// previousProcessLease refuses a memory harness loudly.
func newHarness(t *testing.T, adjust ...func(*Deps, *harness)) *harness {
	t.Helper()
	return newHarnessOn(t, false, adjust...)
}

// newFileHarness is newHarness on a real wsm.db in the state root.
func newFileHarness(t *testing.T, adjust ...func(*Deps, *harness)) *harness {
	t.Helper()
	return newHarnessOn(t, true, adjust...)
}

func newHarnessOn(t *testing.T, onFile bool, adjust ...func(*Deps, *harness)) *harness {
	t.Helper()
	t.Setenv("ZETTEL_FORBID_VENDOR_CALLS", "1")

	log := dlog.NewTestSurfaces()
	// A SHORT state root, not t.TempDir(): the layout's shim socket paths live
	// under it, t.TempDir() embeds the test's name, and an AF_UNIX path over
	// the kernel's 104-byte sun_path limit cannot be bound or dialed at all —
	// which would make a socket probe answer "undetermined" for a reason that
	// has nothing to do with the behavior under test.
	root, err := os.MkdirTemp("", "boot")
	if err != nil {
		t.Fatalf("temp state root: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	opts := []wsm.Option{wsm.WithLogger(log.Global()), wsm.WithTemporaryGuard(tempdirstest.Guard(t))}
	var db wsm.DB
	if onFile {
		db = wsmtest.OpenFile(t, filepath.Join(root, "wsm.db"), opts...)
	} else {
		db = wsmtest.OpenMemory(t, opts...)
	}

	layout, err := stateroot.Root(root, "")
	if err != nil {
		t.Fatalf("stateroot.Root: %v", err)
	}

	h := &harness{
		onFile:     onFile,
		db:         db,
		repoDir:    t.TempDir(),
		supervisor: &fakeSupervisor{},
		queue:      &fakeQueue{orphans: db},
		merge:      &fakeMerge{},
		rollout:    &fakeRollout{},
		log:        log,
		probes:     map[string]sessionlock.State{},
		probeErrs:  map[string]error{},

		socketProbes:    map[string]shimsocket.State{},
		socketProbeErrs: map[string]error{},
		startErrs:       map[ids.WorkspaceID]error{},
		restarts:        &restarttimingtest.Recorder{},
	}
	h.rollout.boundNow = func() bool { return h.binds.Load() > 0 }
	h.rollout.publishedNow = h.merge.publications
	h.deps = Deps{
		// A recorded spawn the suite awaits lives until its wait ends: the
		// pids it records are no process's.
		ShimExit: func(ctx context.Context, _ int) error {
			<-ctx.Done()
			return ctx.Err()
		},
		BindViews: func(context.Context) error {
			h.binds.Add(1)
			return h.bindErr
		},
		OpenThreads: func(context.Context) error {
			h.threadOpens.Add(1)
			return h.threadOpenErr
		},
		FinishOwedPurges: func(ctx context.Context) error {
			h.nukeFinishes.Add(1)
			if h.finishNukes != nil {
				h.finishNukes(ctx)
			}
			return h.nukeFinishErr
		},
		FinishMovingMoves: func(ctx context.Context) error {
			h.moveFinishes.Add(1)
			if h.finishMoves != nil {
				h.finishMoves(ctx)
			}
			return h.moveFinishErr
		},
		EnsureHomeRepository: func(context.Context) error {
			h.homeEnsures.Add(1)
			h.mainEnsuresAtHome = h.mainEnsures.Load()
			return h.homeEnsureErr
		},
		EnsureMainWorktrees: func(ctx context.Context) error {
			h.mainEnsures.Add(1)
			repos, err := h.db.ListRepositories(ctx)
			if err != nil {
				return err
			}
			h.reposAtMainEnsure = repos
			return h.mainEnsureErr
		},
		SettleMissingDirectory: func(ctx context.Context, op string, ws workspacestate.Workspace, statErr error) (bool, error) {
			h.restoreAsked = append(h.restoreAsked, ws.ID)
			h.settleAsked = append(h.settleAsked, settleAsk{op: op, statErr: statErr})
			if h.settleErr != nil {
				return false, h.settleErr
			}
			if h.restore != nil {
				if restored, _ := h.restore(ws); restored {
					return true, nil
				}
			}
			// A repository's lead stays open, its checkout gone or not, as
			// workspace.Verbs.SettleMissingDirectory leaves it.
			if ws.Leads == workspacestate.SpaceRepository || h.settleLeavesOpen {
				return false, nil
			}
			return false, db.MarkFinished(ctx, ws.ID, workspacestate.Finish{At: time.Now(), By: workspacestate.FinishByDaemon, Outcome: workspacestate.OutcomeAbandoned})
		},
		VacateRepository: func(_ context.Context, repoDir string) (func(), error) {
			h.vacated = append(h.vacated, repoDir)
			return func() { h.vacationsReleased++ }, h.vacateErr
		},
		Layout:     layout,
		DB:         db,
		Instance:   testInstance,
		Last:       lastdaemontest.Last(t, string(testInstance)),
		Supervisor: h.supervisor,
		Queue:      h.queue,
		Merge:      h.merge,
		Rollout:    h.rollout,
		RunDir:     filepath.Join(root, "run"),
		Restarts:   h.restarts,
		Probe: func(_, dir string) (sessionlock.State, error) {
			if err, ok := h.probeErrs[dir]; ok {
				return sessionlock.StateUnknown, err
			}
			state, ok := h.probes[dir]
			if !ok {
				return sessionlock.StateFree, nil
			}
			return state, nil
		},
		SocketProbe: func(path string) (shimsocket.State, error) {
			if err, ok := h.socketProbeErrs[path]; ok {
				return shimsocket.StateUndetermined, err
			}
			state, ok := h.socketProbes[path]
			if !ok {
				return shimsocket.StateAbsent, nil
			}
			return state, nil
		},
		Adopted: func(_ context.Context, ws ids.WorkspaceID, _ shimclient.Client) error {
			h.installed = append(h.installed, ws)
			return nil
		},
		SessionAdopted: func(ws ids.WorkspaceID) { h.sessionsAdopted = append(h.sessionsAdopted, ws) },
		StartSession: func(_ context.Context, ws ids.WorkspaceID) error {
			h.noteStarted(ws)
			return h.startErrs[ws]
		},
		BringingUp: func(ws ids.WorkspaceID, underWay bool) {
			h.bringingMu.Lock()
			defer h.bringingMu.Unlock()
			h.bringing = append(h.bringing, bringingEdge{ws, underWay})
		},
		Unserved: func(ws ids.WorkspaceID) {
			h.unserved = append(h.unserved, ws)
		},
		EnsureServices: func(context.Context) error {
			h.ensures.Add(1)
			return h.ensureErr
		},
		EnsureSidecar:     func(context.Context) error { return nil },
		EnsureStandalones: func(context.Context) error { return nil },
		Now:               func() time.Time { return instant },
		Log:               log,
	}
	for _, a := range adjust {
		a(&h.deps, h)
	}
	seq, err := New(h.deps)
	if err != nil {
		t.Fatalf("boot.New: %v", err)
	}
	h.seq = seq
	return h
}

// register puts one workspace in the registry and scripts its lock state.
func (h *harness) register(t *testing.T, dir string, state sessionlock.State) workspacestate.Workspace {
	t.Helper()
	ws := h.registerNeverStarted(t, dir, state)
	// ITS SHIM WAS UP WHEN THE LAST DAEMON STOPPED: a session on record with
	// no terminal, which is what a boot brings back (bringup.OnlyWasUp). A test
	// of a parked, killed or never-started workspace says so itself.
	if err := h.db.PutSession(context.Background(), sessionstate.Session{
		Workspace: ws.ID, HostSessionID: "host-" + string(ws.ID), VendorSessionID: "vendor-" + string(ws.ID), StartedAt: instant,
	}); err != nil {
		t.Fatalf("PutSession(%s): %v", ws.ID, err)
	}
	return ws
}

// registerNeverStarted registers a workspace at DIR whose session never
// started: no session is on record.
func (h *harness) registerNeverStarted(t *testing.T, dir string, state sessionlock.State) workspacestate.Workspace {
	t.Helper()
	h.registerMain(t, h.repoDir)
	ws, _, err := h.db.RegisterWorkspace(context.Background(), dir, workspacestate.RegisterFacts{Branch: "feature", ParentBranch: "master", RepoDir: h.repoDir, DefaultBranch: "master"})
	if err != nil {
		t.Fatalf("RegisterWorkspace(%s): %v", dir, err)
	}
	h.probes[ws.Dir] = state
	return ws
}

// registerMain registers repoDir's main worktree, idempotently, as its
// repository's open lead: the one registration that mints a repository, made
// first as the daemon makes it. A repository's lead is never closed.
func (h *harness) registerMain(t *testing.T, repoDir string) workspacestate.Workspace {
	t.Helper()
	ws, _, err := h.db.RegisterWorkspace(context.Background(), repoDir, workspacestate.RegisterFacts{
		Branch: "master", ParentBranch: "master", RepoDir: repoDir, DefaultBranch: "master",
	})
	if err != nil {
		t.Fatalf("RegisterWorkspace(main worktree %s): %v", repoDir, err)
	}
	return ws
}

// hibernate records the idle sweep's own terminal on a workspace's session,
// which is what makes it read as asleep to everything that asks.
func (h *harness) hibernate(t *testing.T, ws workspacestate.Workspace) {
	t.Helper()
	ctx := context.Background()
	if err := h.db.PutSession(ctx, sessionstate.Session{
		Workspace: ws.ID, HostSessionID: "host-" + string(ws.ID), StartedAt: instant,
	}); err != nil {
		t.Fatalf("PutSession(%s): %v", ws.ID, err)
	}
	// A WORKSPACE IN REMOTE CONTROL NEVER PARKS, and a repository's main worktree
	// is in it by default: the mode is recorded off before the park.
	if _, err := h.db.SetRemoteControlMode(ctx, ws.ID, sessionstate.RemoteControlOff); err != nil {
		t.Fatalf("SetRemoteControlMode(%s): %v", ws.ID, err)
	}
	if err := h.db.ParkSession(ctx, ws.ID, "idle past the cutoff", instant); err != nil {
		t.Fatalf("ParkSession(%s): %v", ws.ID, err)
	}
}

// cycleParked parks WS's session as the keep-alive cycle does.
func (h *harness) cycleParked(t *testing.T, ws workspacestate.Workspace) {
	t.Helper()
	ctx := context.Background()
	if err := h.db.PutSession(ctx, sessionstate.Session{
		Workspace: ws.ID, HostSessionID: "host-" + string(ws.ID), StartedAt: instant,
	}); err != nil {
		t.Fatalf("PutSession(%s): %v", ws.ID, err)
	}
	// A WORKSPACE IN REMOTE CONTROL NEVER PARKS, and a repository's main worktree
	// is in it by default: the mode is recorded off before the park.
	if _, err := h.db.SetRemoteControlMode(ctx, ws.ID, sessionstate.RemoteControlOff); err != nil {
		t.Fatalf("SetRemoteControlMode(%s): %v", ws.ID, err)
	}
	if err := h.db.ParkSession(ctx, ws.ID, "stood down between keep-alives", instant); err != nil {
		t.Fatalf("ParkSession(%s): %v", ws.ID, err)
	}
}

// userSaid composes a one-block text submission.
func userSaid(text string) *conversationv1.UserSaid {
	return &conversationv1.UserSaid{Content: &conversationv1.UserContent{
		Blocks: []*conversationv1.UserContentBlock{{
			Block: &conversationv1.UserContentBlock_Text{Text: &conversationv1.TextBlock{Text: text}},
		}},
	}}
}

// errBoom is the failure every scripted collaborator answers with.
var errBoom = errors.New("boom")

// minimalDeps is one harness's Deps, for the constructor's own tests: they
// vary a single optional collaborator and never run the sequence.
func minimalDeps(t *testing.T) Deps {
	t.Helper()
	return newHarness(t).deps
}

// failingList is a state client whose workspace registry cannot be read, which
// is the first thing a boot does and the one failure that stops it before any
// reconciliation runs.
type failingList struct {
	State
	err error
}

func (d failingList) ListWorkspaces(context.Context) ([]workspacestate.Workspace, error) {
	return nil, d.err
}

// failingCloseOrphans is a store whose orphan-closing transaction
// fails for the one workspace *only names, every other going through: a
// client-less workspace's turns would be left without a terminal. The boot
// closes the orphaned turns of every workspace the registry lists, the
// repository's own lead and its merge queue lead among them.
type failingCloseOrphans struct {
	orphanCloser
	only *ids.WorkspaceID
	err  error
}

func (d failingCloseOrphans) CloseOrphans(ctx context.Context, ws ids.WorkspaceID, at time.Time, cut promptstate.OrphanCut) (promptstate.OrphanReport, error) {
	if d.only != nil && ws != *d.only {
		return d.orphanCloser.CloseOrphans(ctx, ws, at, cut)
	}
	return promptstate.OrphanReport{}, d.err
}

// failingLease is a state client whose occupancy lease cannot be read, which
// is how a boot fails to tell whether a merge was in flight across the crash.
// failingLease fails the lease read of the one workspace *only names, every
// other read going through: the boot reads every workspace's lease, the
// repository's main worktree among them.
type failingLease struct {
	State
	err  error
	only *ids.WorkspaceID
}

func (d failingLease) Lease(ctx context.Context, id ids.WorkspaceID) (sessionstate.Lease, bool, error) {
	if id != *d.only {
		return d.State.Lease(ctx, id)
	}
	return sessionstate.Lease{}, false, d.err
}

// previousProcessLease takes a lease on ws through a SECOND state handle on the
// boot's database file, standing for a previous daemon process that died
// without its orderly close: the handle is never closed through Close, which
// would release what it holds.
func (h *harness) previousProcessLease(t *testing.T, ws ids.WorkspaceID, holder sessionstate.LeaseHolder) sessionstate.Lease {
	t.Helper()
	if !h.onFile {
		t.Fatal("boot test: a previous process's lease is taken on the harness's wsm.db, and this harness's state lives in memory; build it with newFileHarness")
	}
	previous := wsmtest.OpenFile(t, h.deps.Layout.DB(), wsm.WithTemporaryGuard(tempdirstest.Guard(t)))
	lease, err := previous.AcquireLease(context.Background(), ws, holder, sessionstate.PolicyHold)
	if err != nil {
		t.Fatalf("AcquireLease by the previous process: %v", err)
	}
	return lease
}

// failingRelease is a state client that releases no foreign lease: it fails with
// ERR, which is how a boot fails to clear a hold nobody owns, or answers, with
// none, that no other daemon left the lease.
type failingRelease struct {
	State
	err error
}

func (d failingRelease) ReleaseForeignLease(context.Context, sessionstate.Lease, lastdaemon.Departed) (bool, error) {
	return false, d.err
}

// testInstance is the instance every harness's boot runs as.
const testInstance = ids.InstanceID("daemon-under-test")

// joins makes a boot one with an older daemon beside it: the address of the
// daemon it takes over from, and no proof that it is the last.
func joins(d *Deps) {
	d.Last, d.JoiningAddress = lastdaemon.Last{}, "127.0.0.1:41111"
}

// failingOthersServing is a state client that cannot release the serving
// rows naming other instances.
type failingOthersServing struct {
	State
	err error
}

func (d failingOthersServing) ReleaseOthersServing(context.Context, lastdaemon.Last) ([]sessionstate.ServingRelease, error) {
	return nil, d.err
}

// failingForeign is a state client whose lease table cannot be read.
type failingForeign struct {
	State
	err error
}

func (d failingForeign) ForeignLeases(context.Context) ([]sessionstate.Lease, error) {
	return nil, d.err
}

// StandDownEverySpawn is the supervisor's own sweep of processes it started
// and still owns. These fakes spawn no process, so there is never one to
// sweep.
func (s *fakeSupervisor) StandDownEverySpawn(context.Context, string) error { return nil }

// BeginStandDown latches the fake supervisor's stand-down, answering whether
// this call was the one that latched it.
func (s *fakeSupervisor) BeginStandDown() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.standingDown {
		return false
	}
	s.standingDown = true
	return true
}

// SpawnedFor answers the supervisor's live spawn registry. These fakes spawn
// no process, so this daemon owns no spawn for any workspace.
func (s *fakeSupervisor) SpawnedFor(ids.WorkspaceID) (int, bool) { return 0, false }

// StandingDown answers the fake supervisor's latch.
func (s *fakeSupervisor) StandingDown() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.standingDown
}

// noteStarted records that the bring-up started ws.
func (h *harness) noteStarted(ws ids.WorkspaceID) {
	h.startedMu.Lock()
	defer h.startedMu.Unlock()
	h.started = append(h.started, ws)
}

// runAndBringUp runs the reconciliation and then the bring-up step over the
// set it named, which is the order the daemon runs them in: the
// reconciliation, then the listener, then the bring-up. It is a helper because
// the two halves are one boot as far as every bring-up test is concerned; the
// tests whose subject is the SPLIT itself call the two directly.
func (h *harness) runAndBringUp(t *testing.T) (Report, BringUpReport) {
	t.Helper()
	report, err := h.seq.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return report, h.seq.BringUp(context.Background(), report.PendingBringUp)
}
