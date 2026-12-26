package merge

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/promptapi"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/promptstate"
	testrunv1 "zettel/proto/testrun/v1"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/landingbound"
	"zettel/daemon/internal/wsm"
)

// opTransferSuspension is the operation a transfer's suspension records under.
var opTransferSuspension = suspendTransfer.op

// Records of a finish that moves with its workspace.
const (
	finishLetsGoRecord    = "the merge queue lead's finish lets go before its workspace moves"
	finishMovedRecord     = "the merge queue lead's finish moves with its workspace; the daemon that serves the workspace next carries it on from the step recorded"
	finishHandedOnRecord  = "the merge queue lead's workspace is handed on, so its finish does not start here; the daemon that serves the workspace next carries it on"
	finishRunsAgainRecord = "the merge queue lead's finish was asked for again while its last run ended; it runs again"
	finishUnbriefedRecord = "the merge queue lead could not be told to fix its finish; the finish is put before the user"
	finishFailedExiting   = "a step of the merge queue lead's finish failed while the daemon was exiting; the next daemon runs it again"
	finishFailedMoving    = "a step of the merge queue lead's finish failed while its workspace moved; the daemon that serves the workspace next runs it again"
)

// runRemediationFinish runs finish F from its step, as a run registered for it
// does, until it ends.
func (o *orchestrator) runRemediationFinish(life context.Context, f deploystate.RemediationFinish) {
	o.mu.Lock()
	ctx, r := o.newFinishRunLocked(life, f.Workspace)
	o.mu.Unlock()
	r.step = f.Step
	o.finishFromStep(ctx, r, f)
	r.end()
}

// finishAsync finishes the harness's lead off the test's goroutine, answering
// the request's answer once the finish's run is over: a synchronous
// orchestrator runs it inside the request.
func finishAsync(h *harness) <-chan error {
	done := make(chan error, 1)
	go func() { done <- h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch) }()
	return done
}

// suspendAsync suspends the harness's lead for its transfer off the test's
// goroutine.
func suspendAsync(h *harness) <-chan error {
	suspended := make(chan error, 1)
	go func() { suspended <- h.o.SuspendForTransfer(context.Background(), "ws-fixer") }()
	return suspended
}

// holdGates parks every gate run until its cut or the test's end, or until the
// release answered is called; ENTERED says when each began.
func holdGates(t *testing.T, h *harness) (entered <-chan struct{}, release func()) {
	t.Helper()
	began, let := make(chan struct{}, 8), make(chan struct{})
	var released bool
	release = func() {
		if !released {
			released = true
			close(let)
		}
	}
	t.Cleanup(release)
	h.runner.mu.Lock()
	h.runner.before = func() { began <- struct{}{}; <-let }
	h.runner.mu.Unlock()
	return began, release
}

// runGoing answers the run of the lead's finish registered in H's daemon.
func runGoing(t *testing.T, h *harness) *finishRun {
	t.Helper()
	h.o.mu.Lock()
	defer h.o.mu.Unlock()
	r := h.o.remediationRuns["ws-fixer"]
	if r == nil {
		t.Fatal("no run of the finish is registered")
	}
	return r
}

// awaitLogged waits for the record Q names.
func awaitLogged(t *testing.T, h *harness, q dlog.RecordQuery) dlog.Record {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waitBound)
	defer cancel()
	record, err := h.logs.Await(ctx, q)
	if err != nil {
		t.Fatalf("awaiting %q: %v", q.Message, err)
	}
	return record
}

// logged reports whether a record of MESSAGE stands at LEVEL under the
// finish's operation.
func logged(h *harness, level, message string) bool {
	_, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: level, Operation: opRemediationFinish, Message: message})
	return ok
}

// noErrors fails the test on any ERROR record.
func noErrors(t *testing.T, h *harness) {
	t.Helper()
	if record, failed := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error"}); failed {
		t.Fatalf("recorded %+v, want no ERROR", record)
	}
}

// rolloutsFired answers how many landings the rollout was told of.
func rolloutsFired(h *harness) int {
	h.rollout.mu.Lock()
	defer h.rollout.mu.Unlock()
	return h.rollout.fired
}

// gatesRun answers how many gates ran to their end.
func gatesRun(h *harness) int {
	h.runner.mu.Lock()
	defer h.runner.mu.Unlock()
	return len(h.runner.argv)
}

// TestATransferEndsTheFinishsRunBeforeTheWorkspaceMoves covers the defect the
// move was built for: the incumbent's gate went on while the successor, which
// serves the lead once it moved, gated and landed the same finish.
func TestATransferEndsTheFinishsRunBeforeTheWorkspaceMoves(t *testing.T) {
	tests := []struct {
		name string
		// park makes the finish's run wait where the transfer finds it, and
		// answers what says it waits and what lets the next daemon's run pass.
		park func(t *testing.T, h *harness) (parked func(), pass func())
	}{
		{name: "inside its gate", park: func(t *testing.T, h *harness) (func(), func()) {
			entered, release := holdGates(t, h)
			return func() { receiveWithin(t, entered, "the gate") }, release
		}},
		{name: "awaiting the turn that finished", park: func(t *testing.T, h *harness) (func(), func()) {
			h.db.mu.Lock()
			h.db.turns["ws-fixer"] = []promptstate.Turn{{ID: "t-finish", Workspace: "ws-fixer"}}
			h.db.mu.Unlock()
			started, gate := make(chan ids.TurnID, 2), make(chan struct{})
			h.mu.Lock()
			h.awaitStarted, h.awaitGate = started, gate
			h.mu.Unlock()
			return func() { receiveWithin(t, started, "the await of the finishing turn") }, func() { close(gate) }
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := finishing(t)
			parked, pass := tt.park(t, h)
			done := finishAsync(h)
			parked()
			run := runGoing(t, h)

			// Act
			err := h.o.SuspendForTransfer(context.Background(), "ws-fixer")

			// Assert: the run is over by the time the transfer goes on.
			if err != nil {
				t.Fatalf("SuspendForTransfer: %v", err)
			}
			select {
			case <-run.ended:
			default:
				t.Fatal("the workspace was answered as suspended with its finish still running here")
			}
			if err := receiveWithin(t, done, "the finish request's end"); err != nil {
				t.Fatalf("FinishRemediation: %v", err)
			}
			if f := finishOf(t, h); f == nil || f.Step != deploystate.RemediationGating || f.GateRounds != 0 {
				t.Fatalf("finish %+v, want it still gating with no round counted", f)
			}
			record, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "info", Operation: opRemediationFinish, Message: finishMovedRecord})
			if !ok || record.Context[dlog.KeyWorkspaceID] != "ws-fixer" || record.Context["step"] != string(deploystate.RemediationGating) {
				t.Fatalf("moved record %+v (found %v), want it naming the workspace and its step", record, ok)
			}
			noErrors(t, h)
			if len(h.briefNames) != 0 || len(h.queue.submissions) != 0 || len(h.hooks.ran()) != 0 || rolloutsFired(h) != 0 {
				t.Fatalf("briefs %v, submissions %+v, landings %d, rollouts %d; want nothing past the cut", h.briefNames, h.queue.submissions, len(h.hooks.ran()), rolloutsFired(h))
			}

			// Act: the successor serves the lead.
			pass()
			if err := successorOf(t, h).AdoptWorkspace(context.Background(), "ws-fixer"); err != nil {
				t.Fatalf("AdoptWorkspace: %v", err)
			}

			// Assert: it carried the finish on, once.
			if f := finishOf(t, h); f == nil || f.Step != deploystate.RemediationDeploying {
				t.Fatalf("finish %+v, want the successor to have landed it", f)
			}
			if gatesRun(h) != 1 || len(h.hooks.ran()) != 1 || rolloutsFired(h) != 1 {
				t.Fatalf("gates %d, landings %d, rollouts %d; want one of each", gatesRun(h), len(h.hooks.ran()), rolloutsFired(h))
			}
		})
	}
}

// parkedWrites is a store whose writes of a gate's verdict, and the one that
// sends a finish back, each wait on the hook set for them first.
type parkedWrites struct {
	wsm.DB
	passing, recordingCases, sendingBack func()
}

func (p *parkedWrites) SendRemediationBack(ctx context.Context, ws ids.WorkspaceID, from deploystate.RemediationStep, turn deploystate.FixerTurn, at time.Time) (moved, watched bool, err error) {
	if p.sendingBack != nil {
		p.sendingBack()
	}
	return p.DB.SendRemediationBack(ctx, ws, from, turn, at)
}

func (p *parkedWrites) PassRemediationGate(ctx context.Context, ws ids.WorkspaceID, head string, at time.Time) (bool, error) {
	if p.passing != nil {
		p.passing()
	}
	return p.DB.PassRemediationGate(ctx, ws, head, at)
}

func (p *parkedWrites) RecordTestCases(ctx context.Context, ws ids.WorkspaceID, cases []*testrunv1.TestSelection, at int64) error {
	if p.recordingCases != nil {
		p.recordingCases()
	}
	return p.DB.RecordTestCases(ctx, ws, cases, at)
}

func TestATransferWaitsForTheActAFinishCarriesWhole(t *testing.T) {
	// holdLanding parks the landing's script until its release.
	holdLanding := func(h *harness) (entered <-chan struct{}, release func()) {
		began, let := h.hooks.hold("feature", "")
		return began, func() { close(let) }
	}
	// holdWrite parks the store write PARK hooks until its release.
	holdWrite := func(park func(p *parkedWrites, wait func())) func(h *harness) (<-chan struct{}, func()) {
		return func(h *harness) (<-chan struct{}, func()) {
			began, let := make(chan struct{}), make(chan struct{})
			parked := &parkedWrites{DB: h.o.deps.DB}
			park(parked, func() { close(began); <-let })
			h.o.deps.DB = parked
			return began, func() { close(let) }
		}
	}
	tests := []struct {
		name    string
		arrange func(h *harness)
		hold    func(h *harness) (entered <-chan struct{}, release func())
		// want is the step the act left the finish at, after ROUNDS rounds.
		want   deploystate.RemediationStep
		rounds int
		// failed says the act failed by itself, which is an ERROR.
		failed bool
	}{
		{name: "a landing is recorded before the workspace moves", hold: holdLanding, want: deploystate.RemediationDeploying},
		{name: "a landing refused stands at its landing for the next daemon", hold: holdLanding, want: deploystate.RemediationLanding,
			arrange: func(h *harness) { h.hooks.exits["feature"] = landDirectRefused }},
		{name: "a landing that failed stands at its landing, recorded at ERROR", hold: holdLanding, want: deploystate.RemediationLanding, failed: true,
			arrange: func(h *harness) { h.hooks.exits["feature"] = 2 }},
		{name: "a send-back is recorded before the workspace moves, and the next daemon briefs the lead", want: deploystate.RemediationFixing, rounds: 1,
			arrange: func(h *harness) { h.runner.runs = []scriptedRun{{Output: "FAIL", Code: 1}} },
			hold:    holdWrite(func(p *parkedWrites, wait func()) { p.sendingBack = wait })},
		{name: "a gate's pass is recorded before the workspace moves, and nothing lands here", want: deploystate.RemediationLanding,
			hold: holdWrite(func(p *parkedWrites, wait func()) { p.passing = wait })},
		{name: "a failed gate's cases are recorded before the workspace moves, and the next daemon gates again", want: deploystate.RemediationGating,
			arrange: func(h *harness) {
				h.runner.runs = []scriptedRun{{Output: failedUnit("daemon:internal/merge#00", "daemon", "--- FAIL: TestA (0.01s)"), Code: 1}}
			},
			hold: holdWrite(func(p *parkedWrites, wait func()) { p.recordingCases = wait })},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := finishing(t)
			if tt.arrange != nil {
				tt.arrange(h)
			}
			entered, release := tt.hold(h)
			done := finishAsync(h)
			receiveWithin(t, entered, "the act")
			run := runGoing(t, h)

			// Act: the workspace is suspended inside the act.
			suspended := suspendAsync(h)
			letsGo := awaitLogged(t, h, dlog.RecordQuery{Level: "info", Operation: opTransferSuspension, Message: finishLetsGoRecord})

			// Assert: the suspension waits for the act.
			if letsGo.Context["carried_whole"] != true {
				t.Fatalf("record %+v, want the act carried whole", letsGo)
			}
			select {
			case <-run.ended:
				t.Fatal("the run ended inside its act")
			case err := <-suspended:
				t.Fatalf("SuspendForTransfer answered %v inside the act", err)
			default:
			}

			// Act
			release()

			// Assert
			if err := receiveWithin(t, suspended, "the suspension"); err != nil {
				t.Fatalf("SuspendForTransfer: %v", err)
			}
			if err := receiveWithin(t, done, "the finish request's end"); err != nil {
				t.Fatalf("FinishRemediation: %v", err)
			}
			if f := finishOf(t, h); f == nil || f.Step != tt.want || f.GateRounds != tt.rounds {
				t.Fatalf("finish %+v, want it at %s after %d rounds", f, tt.want, tt.rounds)
			}
			if len(h.queue.submissions) != 0 || rolloutsFired(h) != 0 {
				t.Fatalf("submissions %+v, rollouts %d; want no brief and no deploy from here", h.queue.submissions, rolloutsFired(h))
			}
			if !logged(h, "info", finishMovedRecord) {
				t.Fatalf("records = %v, want the finish recorded as moved", h.logs.Records())
			}
			if tt.failed {
				if !logged(h, "error", finishFailedMoving) {
					t.Fatalf("records = %v, want the act's own failure at ERROR", h.logs.Records())
				}
				return
			}
			noErrors(t, h)
		})
	}
}

func TestCarry(t *testing.T) {
	failure := errors.New("the act failed")
	tests := []struct {
		name string
		// before and during hand the workspace on before the act and inside
		// it; exited and exits are the daemon's exit at those two points, and
		// outlives is the exit giving the act up inside it.
		before, during, exited, exits, outlives bool
		act                                     error
		want                                    error
		wantRan, wantCut                        bool
		wantRecord                              string
	}{
		{name: "an act of a workspace served here runs", wantRan: true},
		{name: "a failed act answers its error", act: failure, want: failure, wantRan: true},
		{name: "no act of a workspace handed on begins", before: true, want: errHandedOver, wantCut: true},
		{name: "an act its workspace moves under runs to its end, then the run is cut", during: true, want: errHandedOver, wantRan: true, wantCut: true},
		{name: "an act that failed as its workspace moved answers its error, recorded", during: true, act: failure, want: failure, wantRan: true, wantCut: true, wantRecord: finishFailedMoving},
		{name: "no act begins once the daemon exits", exited: true, want: errFinishCutByExit, wantCut: true},
		{name: "an act the daemon exits under runs to its end, then the run is cut", exits: true, want: errFinishCutByExit, wantRan: true, wantCut: true},
		{name: "an act that failed as the daemon exited answers its error, recorded", exits: true, act: failure, want: failure, wantRan: true, wantCut: true, wantRecord: finishFailedExiting},
		{name: "an act the exit gave up on is no failure of its own", exits: true, outlives: true, act: context.Canceled, want: errFinishCutByExit, wantRan: true, wantCut: true},
		{name: "an act its workspace moves under as the daemon exits is the move's", exits: true, during: true, want: errHandedOver, wantRan: true, wantCut: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.o.mu.Lock()
			ctx, r := h.o.newFinishRunLocked(context.Background(), "ws-fixer")
			h.o.mu.Unlock()
			r.step = deploystate.RemediationLanding
			handOn := func() {
				h.o.mu.Lock()
				defer h.o.mu.Unlock()
				h.o.handFinishOnLocked("ws-fixer", suspendTransfer)
			}
			exit := func() {
				h.o.mu.Lock()
				defer h.o.mu.Unlock()
				h.o.endFinishesLocked()
			}
			if tt.before {
				handOn()
			}
			if tt.exited {
				exit()
			}
			ran, cutInside := false, false

			// Act
			err := r.carry(ctx, actStoreWrite, func() error {
				ran = true
				if tt.exits {
					exit()
				}
				if tt.during {
					handOn()
				}
				cutInside = ctx.Err() != nil
				if tt.outlives {
					r.cancel(errFinishCutByExit)
				}
				return tt.act
			})

			// Assert
			if !errors.Is(err, tt.want) || ran != tt.wantRan || cutInside {
				t.Fatalf("carry = %v, ran %v, cut inside its act %v; want %v, ran %v, never cut inside", err, ran, cutInside, tt.want, tt.wantRan)
			}
			if (ctx.Err() != nil) != tt.wantCut {
				t.Fatalf("the run's context ended %v, want cut %v", ctx.Err(), tt.wantCut)
			}
			record, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error"})
			if ok != (tt.wantRecord != "") {
				t.Fatalf("ERROR record %+v (found %v), want one %q", record, ok, tt.wantRecord)
			}
			if ok && (record.Message != tt.wantRecord || record.Context["act"] != actStoreWrite.name || record.Context[dlog.KeyWorkspaceID] != "ws-fixer" || record.Context["step"] != string(deploystate.RemediationLanding) || record.Context["error"] != failure.Error()) {
				t.Fatalf("record %+v, want the failed act with its workspace, step and error", record)
			}
		})
	}
}

func TestAFinishRefusedItsNextActForTheMoveIsMovedThoughTheExitCutItFirst(t *testing.T) {
	// Arrange: the daemon's exit cut the run, then its workspace was handed on.
	h := finishing(t)
	landedFinish(t, h)
	h.o.mu.Lock()
	ctx, r := h.o.newFinishRunLocked(context.Background(), "ws-fixer")
	h.o.endFinishesLocked()
	h.o.handFinishOnLocked("ws-fixer", suspendTransfer)
	h.o.mu.Unlock()
	refused := r.carry(ctx, actStoreWrite, func() error { return nil })

	// Act
	h.o.finishStepEnded(ctx, r, *finishOf(t, h), dlog.Context{dlog.KeyWorkspaceID: "ws-fixer"}, refused)

	// Assert
	if !errors.Is(refused, errHandedOver) || !logged(h, "info", finishMovedRecord) {
		t.Fatalf("refused %v, records %v; want the finish recorded as moved", refused, h.logs.Records())
	}
	noErrors(t, h)
}

func TestAnActCarriedInsideAnotherPanics(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.o.mu.Lock()
	ctx, r := h.o.newFinishRunLocked(context.Background(), "ws-fixer")
	h.o.mu.Unlock()

	// Act
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("an act carried inside another did not panic")
		}
	}()
	_ = r.carry(ctx, actStoreWrite, func() error {
		return r.carry(ctx, actStoreWrite, func() error { return nil })
	})
}

func TestAFinishThatDoesNotLetGoRefusesTheTransfer(t *testing.T) {
	// Arrange: a run that does not end once it is cut.
	h := finishing(t)
	standFinish(t, h, deployCheckKey(h), deploystate.RemediationGating, false)
	h.o.drainBound = time.Millisecond
	h.o.mu.Lock()
	ctx, r := h.o.newFinishRunLocked(context.Background(), "ws-fixer")
	h.o.mu.Unlock()

	// Act
	err := h.o.SuspendForTransfer(context.Background(), "ws-fixer")

	// Assert
	if err == nil || !movedUnder(ctx) {
		t.Fatalf("SuspendForTransfer = %v with the run cut by %v, want it refused after the cut", err, context.Cause(ctx))
	}
	record, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: opTransferSuspension,
		Message: "the merge queue lead's finish did not let go before the transfer's bound; the transfer is refused"})
	if !ok || record.Context[dlog.KeyWorkspaceID] != "ws-fixer" || record.Context["error"] != err.Error() || record.Context["bound"] != time.Millisecond.String() {
		t.Fatalf("record %+v (found %v), want the refusal at ERROR with its workspace, bound and error", record, ok)
	}

	// Act: the caller takes the workspace back while the run still ends.
	if err := h.o.AdoptWorkspace(context.Background(), "ws-fixer"); err != nil {
		t.Fatalf("AdoptWorkspace: %v", err)
	}

	// Assert: no second run began beside it, and one follows it.
	if gatesRun(h) != 0 {
		t.Fatalf("gates %d, want the next run to wait for this one", gatesRun(h))
	}
	if !r.end() {
		t.Fatal("the cut run ended with no other asked for, want the finish run again")
	}
}

func TestATakenBackFinishRunsAgainOnceItsCutRunEnded(t *testing.T) {
	// Arrange: a landing under way when a suspension that failed was taken back.
	h := finishing(t)
	entered, release := h.hooks.hold("feature", "")
	done := finishAsync(h)
	receiveWithin(t, entered, "the landing")
	h.o.mu.Lock()
	h.o.handFinishOnLocked("ws-fixer", suspendTransfer)
	h.o.mu.Unlock()
	h.o.finishCameBack("ws-fixer")

	// Act
	h.o.takeUpHandedBack(context.Background())
	close(release)
	if err := receiveWithin(t, done, "the finish's runs"); err != nil {
		t.Fatalf("FinishRemediation: %v", err)
	}

	// Assert: the landing was made once, and the second run deployed it.
	if f := finishOf(t, h); f == nil || f.Step != deploystate.RemediationDeploying {
		t.Fatalf("finish %+v, want it deploying", f)
	}
	if len(h.hooks.ran()) != 1 || rolloutsFired(h) != 1 {
		t.Fatalf("landings %d, rollouts %d; want one of each", len(h.hooks.ran()), rolloutsFired(h))
	}
	if !logged(h, "info", finishRunsAgainRecord) {
		t.Fatalf("records = %v, want the second run recorded", h.logs.Records())
	}
	noErrors(t, h)
}

func TestAFinishHandedOnStartsHereOnlyOnceItsWorkspaceIsTakenBack(t *testing.T) {
	tests := []struct {
		name   string
		serves bool
	}{
		{name: "by a daemon that serves the queues", serves: true},
		{name: "by a daemon whose handover still stands, which serves none"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a finish whose run waits for its deploy step.
			h := finishing(t)
			landedFinish(t, h)
			if err := h.o.SuspendForTransfer(context.Background(), "ws-fixer"); err != nil {
				t.Fatalf("SuspendForTransfer: %v", err)
			}

			// Act: a pass of this daemon finds the finish.
			h.o.Check(context.Background())

			// Assert
			if rolloutsFired(h) != 0 || !logged(h, "info", finishHandedOnRecord) {
				t.Fatalf("rollouts %d, records %v; want no run of a finish handed on", rolloutsFired(h), h.logs.Records())
			}

			// Act: the transfer failed.
			h.standing.set(tt.serves)
			if err := h.o.AdoptWorkspace(context.Background(), "ws-fixer"); err != nil {
				t.Fatalf("AdoptWorkspace: %v", err)
			}

			// Assert
			if rolloutsFired(h) != 1 {
				t.Fatalf("rollouts %d, want the finish taken up once", rolloutsFired(h))
			}
			h.standing.set(false)
			h.o.Check(context.Background())
			if rolloutsFired(h) != 1 {
				t.Fatalf("rollouts %d after another pass, want the finish not taken up again", rolloutsFired(h))
			}
		})
	}
}

func TestADaemonServingNoQueueTakesUpNoFinishItNeverHandedOn(t *testing.T) {
	// Arrange
	h := finishing(t)
	landedFinish(t, h)
	h.standing.set(false)

	// Act
	h.o.Check(context.Background())

	// Assert
	if rolloutsFired(h) != 0 {
		t.Fatalf("rollouts %d, want the finish left to the daemon that serves the queue", rolloutsFired(h))
	}
}

func TestAFinishTakenBackByAStoppingDaemonIsLeftForTheNext(t *testing.T) {
	// Arrange: a finish handed on and taken back, and the daemon stopping.
	h := finishing(t)
	landedFinish(t, h)
	h.o.mu.Lock()
	h.o.finishMoves["ws-fixer"] = finishBack
	h.o.mu.Unlock()
	h.o.stopDeployCheck()

	// Act
	h.o.takeUpHandedBack(context.Background())

	// Assert
	if rolloutsFired(h) != 0 || !logged(h, "info", deployCheckNotRun) {
		t.Fatalf("rollouts %d, records %v; want the finish left, recorded", rolloutsFired(h), h.logs.Records())
	}
}

func TestAFinishOfAWorkspaceHandedOnIsRefused(t *testing.T) {
	// Arrange
	h := finishing(t)
	if err := h.o.SuspendForTransfer(context.Background(), "ws-fixer"); err != nil {
		t.Fatalf("SuspendForTransfer: %v", err)
	}

	// Act
	err := h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch)

	// Assert: nothing is recorded that the next daemon's adoption may miss.
	if !errors.Is(err, bounce.ErrMovedAway) {
		t.Fatalf("FinishRemediation = %v, want it refused as a workspace that moved", err)
	}
	if f := finishOf(t, h); f != nil || gatesRun(h) != 0 {
		t.Fatalf("finish %+v, gates %d; want nothing begun", f, gatesRun(h))
	}
	if !logged(h, "info", "refused a remediation finish: its workspace is moving to another daemon") {
		t.Fatalf("records = %v, want the refusal at INFO", h.logs.Records())
	}
	noErrors(t, h)
}

func TestARestartOfTheLeadsSessionLeavesItsFinishRunning(t *testing.T) {
	// Arrange
	h := finishing(t)
	entered, release := holdGates(t, h)
	done := finishAsync(h)
	receiveWithin(t, entered, "the gate")
	run := runGoing(t, h)

	// Act
	if err := h.o.SuspendForRestart(context.Background(), "ws-fixer"); err != nil {
		t.Fatalf("SuspendForRestart: %v", err)
	}
	if err := h.o.ResumeAfterRestart(context.Background(), "ws-fixer"); err != nil {
		t.Fatalf("ResumeAfterRestart: %v", err)
	}

	// Assert: the same run goes on.
	if got := runGoing(t, h); got != run || run.letGo != nil || run.again {
		t.Fatalf("run %p (let go for %v, again %v), want run %p left alone", got, run.letGo, run.again, run)
	}
	release()
	if err := receiveWithin(t, done, "the finish"); err != nil {
		t.Fatalf("FinishRemediation: %v", err)
	}
	if f := finishOf(t, h); f == nil || f.Step != deploystate.RemediationDeploying || gatesRun(h) != 1 || rolloutsFired(h) != 1 {
		t.Fatalf("finish %+v, gates %d, rollouts %d; want one gate and one deploy", f, gatesRun(h), rolloutsFired(h))
	}
}

func TestTheDeployAFinishStartsMayHandItsOwnWorkspaceOver(t *testing.T) {
	// Arrange: the rollout the finish starts suspends the finish's workspace,
	// off the caller, as the deployer's does.
	h := finishing(t)
	var suspended <-chan error
	h.rollout.onLanded = func() { suspended = suspendAsync(h) }

	// Act
	err := h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch)

	// Assert
	if err != nil {
		t.Fatalf("FinishRemediation: %v", err)
	}
	if err := receiveWithin(t, suspended, "the deploy's suspension of the finish's workspace"); err != nil {
		t.Fatalf("SuspendForTransfer: %v", err)
	}
	if f := finishOf(t, h); f == nil || f.Step != deploystate.RemediationDeploying || rolloutsFired(h) != 1 {
		t.Fatalf("finish %+v, rollouts %d; want it deploying once", f, rolloutsFired(h))
	}
	noErrors(t, h)
}

func TestAFinishCutBeforeItsRolloutStartsNone(t *testing.T) {
	// Arrange: the finish landed, and its workspace is handed on.
	h := finishing(t)
	asMergeQueueLead(h, "ws-fixer")
	landedFinish(t, h)
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errHandedOver)

	// Act
	err := h.o.remediationDeploy(ctx, *finishOf(t, h), dlog.Context{dlog.KeyWorkspaceID: "ws-fixer"})

	// Assert
	if !errors.Is(err, errHandedOver) || rolloutsFired(h) != 0 {
		t.Fatalf("remediationDeploy = %v with %d rollouts, want it cut before the rollout", err, rolloutsFired(h))
	}
	noErrors(t, h)
}

func TestARunReadsItsFinishAgainBeforeItsFirstStep(t *testing.T) {
	unreadable := errors.New("database is locked")
	tests := []struct {
		name      string
		arrange   func(t *testing.T, h *harness)
		wantStep  deploystate.RemediationStep
		wantFired int
		wantLevel string
		wantLog   string
	}{
		{name: "one that moved on since is not gated again", wantStep: deploystate.RemediationDeploying, wantFired: 1,
			arrange: landedFinish},
		{name: "one that ended since runs nothing", wantLevel: "info", wantLog: "the merge queue lead's finish ended before its run began; nothing is left to carry on",
			arrange: func(*testing.T, *harness) {}},
		{name: "one that cannot be read goes back to its lead", wantStep: deploystate.RemediationFixing, wantLevel: "error", wantLog: stepFailedRecord,
			arrange: func(t *testing.T, h *harness) {
				standFinish(t, h, deployCheckKey(h), deploystate.RemediationGating, false)
				h.db.mu.Lock()
				h.db.remediationFinishOfErrs = []error{unreadable}
				h.db.mu.Unlock()
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a finish read at its gate.
			h := finishing(t)
			stale := deploystate.RemediationFinish{Workspace: "ws-fixer", Repo: deployCheckKey(h), Step: deploystate.RemediationGating, StartedAt: deployStarted, StepAt: deployStarted}
			tt.arrange(t, h)

			// Act
			h.o.startRemediationFinish(stale, false)

			// Assert
			f := finishOf(t, h)
			if (f == nil) != (tt.wantStep == "") || (f != nil && f.Step != tt.wantStep) {
				t.Fatalf("finish %+v, want it at %q", f, tt.wantStep)
			}
			if gatesRun(h) != 0 || rolloutsFired(h) != tt.wantFired {
				t.Fatalf("gates %d, rollouts %d; want no gate and %d rollouts", gatesRun(h), rolloutsFired(h), tt.wantFired)
			}
			if tt.wantLog != "" && !logged(h, tt.wantLevel, tt.wantLog) {
				t.Fatalf("records = %v, want %q at %s", h.logs.Records(), tt.wantLog, tt.wantLevel)
			}
		})
	}
}

func TestAFinishMadeAgainWhileTheRunThatSentItBackEndsIsGated(t *testing.T) {
	// Arrange: the lead finishes again the moment its brief reaches it.
	h := finishing(t)
	h.runner.runs = []scriptedRun{{Output: "FAIL", Code: 1}}
	h.git.mu.Lock()
	h.git.ancestry[tipAfter+">HEAD"] = true
	h.git.mu.Unlock()
	var again error
	h.queue.onSubmit = func(promptapi.Submission) {
		again = h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch)
	}

	// Act
	err := h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch)

	// Assert
	if err != nil || again != nil {
		t.Fatalf("FinishRemediation = %v, then %v; want both accepted", err, again)
	}
	if f := finishOf(t, h); f == nil || f.Step != deploystate.RemediationDeploying || gatesRun(h) != 2 {
		t.Fatalf("finish %+v after %d gates, want the second finish gated and landed", f, gatesRun(h))
	}
	if !logged(h, "info", finishRunsAgainRecord) {
		t.Fatalf("records = %v, want the second run recorded as following the first", h.logs.Records())
	}
}

func TestAFinishAwaitsNoTurnBegunAfterIt(t *testing.T) {
	// Arrange: the user began a turn with the lead since the finish.
	h := finishing(t)
	h.db.mu.Lock()
	h.db.turns["ws-fixer"] = []promptstate.Turn{{ID: "t-later", Workspace: "ws-fixer", StartedAt: h.now.Add(time.Hour)}}
	h.db.mu.Unlock()

	// Act
	err := h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch)

	// Assert
	if f := finishOf(t, h); err != nil || f == nil || f.Step != deploystate.RemediationDeploying {
		t.Fatalf("FinishRemediation = %v, finish %+v; want it landed", err, f)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if slices.Contains(h.awaitedTurns, "t-later") {
		t.Fatalf("awaited %v, want the later turn left alone", h.awaitedTurns)
	}
}

func TestAStoppedFixHandedOnIsSettledByTheNextDaemon(t *testing.T) {
	// Arrange: a lead sent back to fix, idle, its workspace handed on.
	h := finishing(t)
	standFinish(t, h, deployCheckKey(h), deploystate.RemediationFixing, true)
	if err := h.o.SuspendForTransfer(context.Background(), "ws-fixer"); err != nil {
		t.Fatalf("SuspendForTransfer: %v", err)
	}

	// Act
	h.o.settleStoppedFix(deployCheckKey(h), "ws-fixer", dlog.Context{dlog.KeyWorkspaceID: "ws-fixer"})

	// Assert
	if f := finishOf(t, h); f == nil || f.Step != deploystate.RemediationFixing {
		t.Fatalf("finish %+v, want it left fixing", f)
	}
}

func TestARunIsFollowedByAnotherOnlyWhenItLeftSomethingToRun(t *testing.T) {
	first, second := deployStarted, deployStarted.Add(time.Minute)
	tests := []struct {
		name string
		run  finishRun
		want bool
	}{
		{name: "a run nothing was asked of meanwhile", run: finishRun{took: first}},
		{name: "a cut run whose workspace came back", run: finishRun{took: first, again: true}, want: true},
		{name: "a run of the very finish accepted, which a pass started first", run: finishRun{took: first, accepted: first}},
		{name: "a run of the finish before the one accepted", run: finishRun{took: first, accepted: second}, want: true},
		{name: "a run that had read no finish when one was accepted", run: finishRun{accepted: first}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.o.mu.Lock()
			_, r := h.o.newFinishRunLocked(context.Background(), "ws-fixer")
			r.took, r.accepted, r.again = tt.run.took, tt.run.accepted, tt.run.again
			h.o.mu.Unlock()

			// Act
			got := r.end()

			// Assert
			h.o.mu.Lock()
			_, registered := h.o.remediationRuns["ws-fixer"]
			h.o.mu.Unlock()
			if got != tt.want || registered {
				t.Fatalf("end = %v, still registered %v; want %v and gone", got, registered, tt.want)
			}
		})
	}
}

func TestAnAcceptedFinishAPassAlreadyRunsIsRunOnce(t *testing.T) {
	// Arrange: a pass took up the finish between its record and its start.
	h := finishing(t)
	entered, release := holdGates(t, h)
	standFinish(t, h, deployCheckKey(h), deploystate.RemediationGating, false)
	accepted := *finishOf(t, h)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.o.startRemediationFinish(accepted, false)
	}()
	receiveWithin(t, entered, "the gate")

	// Act
	h.o.startRemediationFinish(accepted, true)
	release()
	receiveWithin(t, done, "the finish")

	// Assert
	if gatesRun(h) != 1 || rolloutsFired(h) != 1 {
		t.Fatalf("gates %d, rollouts %d; want one of each", gatesRun(h), rolloutsFired(h))
	}
}

func TestARestartNeverTakesBackAWorkspaceItsTransferTook(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		// suspend has the lead's restart and its transfer meet.
		suspend func(t *testing.T, h *harness)
	}{
		{name: "a restart asked for after the transfer", suspend: func(t *testing.T, h *harness) {
			if err := h.o.SuspendForTransfer(ctx, "ws-fixer"); err != nil {
				t.Fatalf("SuspendForTransfer: %v", err)
			}
			if err := h.o.SuspendForRestart(ctx, "ws-fixer"); !errors.Is(err, errAlreadyHandedOn) {
				t.Fatalf("SuspendForRestart = %v, want it told the workspace is handed on", err)
			}
		}},
		{name: "a restart under way when the transfer came", suspend: func(t *testing.T, h *harness) {
			if err := h.o.SuspendForRestart(ctx, "ws-fixer"); err != nil {
				t.Fatalf("SuspendForRestart: %v", err)
			}
			if err := h.o.SuspendForTransfer(ctx, "ws-fixer"); err != nil {
				t.Fatalf("SuspendForTransfer: %v", err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := finishing(t)
			landedFinish(t, h)
			tt.suspend(t, h)

			// Act
			err := h.o.ResumeAfterRestart(ctx, "ws-fixer")

			// Assert: the finish stays handed on, a pass of this daemon included.
			h.o.Check(ctx)
			if err != nil || rolloutsFired(h) != 0 {
				t.Fatalf("ResumeAfterRestart = %v, rollouts %d; want the finish left handed on", err, rolloutsFired(h))
			}
		})
	}
}

func TestAFinishCallDuringTheMoveKeepsAFinishOnItsLastAttempt(t *testing.T) {
	// Arrange: a finish gating with its rounds spent, its run cut.
	h := finishing(t)
	exhaustedGatingFinish(t, h)
	if err := h.o.SuspendForTransfer(context.Background(), "ws-fixer"); err != nil {
		t.Fatalf("SuspendForTransfer: %v", err)
	}

	// Act
	err := h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch)

	// Assert
	if !errors.Is(err, bounce.ErrMovedAway) {
		t.Fatalf("FinishRemediation = %v, want it refused as a workspace that moved", err)
	}
	if f := finishOf(t, h); f == nil || f.Step != deploystate.RemediationGating || f.GateRounds != MaxFixAttempts {
		t.Fatalf("finish %+v, want it standing for the next daemon", f)
	}
}

func TestAFinishComesBackWithItsWorkspaceThoughItsMergesCannotBeRead(t *testing.T) {
	// Arrange
	h := finishing(t)
	landedFinish(t, h)
	if err := h.o.SuspendForTransfer(context.Background(), "ws-fixer"); err != nil {
		t.Fatalf("SuspendForTransfer: %v", err)
	}
	h.db.mu.Lock()
	h.db.allQueuesErr = errors.New("database is locked")
	h.db.mu.Unlock()

	// Act
	err := h.o.AdoptWorkspace(context.Background(), "ws-fixer")

	// Assert
	if err == nil {
		t.Fatal("AdoptWorkspace answered no error, want the unread queues")
	}
	if rolloutsFired(h) != 1 {
		t.Fatalf("rollouts %d, want the finish taken up here", rolloutsFired(h))
	}
}

func TestASendBackThatFailsAsItsWorkspaceMovesIsLeftToTheNextDaemon(t *testing.T) {
	// Arrange: the gate fails, and the lead's brief is refused while the
	// workspace is suspended.
	h := finishing(t)
	h.runner.runs = []scriptedRun{{Output: "FAIL", Code: 1}}
	h.queue.err = errors.New("the prompt queue is closed")
	began, release := make(chan struct{}), make(chan struct{})
	var first sync.Once
	h.queue.onSubmit = func(promptapi.Submission) { first.Do(func() { close(began); <-release }) }
	done := finishAsync(h)
	receiveWithin(t, began, "the brief")

	// Act
	suspended := suspendAsync(h)
	awaitLogged(t, h, dlog.RecordQuery{Level: "info", Operation: opTransferSuspension, Message: finishLetsGoRecord})
	close(release)

	// Assert: the finish moves with its brief on record, and nobody is told of a
	// check that failed.
	if err := receiveWithin(t, suspended, "the suspension"); err != nil {
		t.Fatalf("SuspendForTransfer: %v", err)
	}
	receiveWithin(t, done, "the finish request's end")
	f, m := finishOf(t, h), owedCheck(t, h)
	if f == nil || f.Step != deploystate.RemediationFixing || f.SentBack == nil || m == nil || m.Escalated() || m.FixerTurn.ID != f.SentBack.ID {
		t.Fatalf("finish %+v, check %+v; want the finish fixing and the check waiting on its brief", f, m)
	}
	record, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: opDeployCheck, Message: "the lead's brief could not be submitted"})
	if !ok || record.Context["turn"] != string(f.SentBack.ID) || record.Context["error"] != "the prompt queue is closed" {
		t.Fatalf("record %+v (found %v), want the failed brief at ERROR with its turn and error", record, ok)
	}
	_, left := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "info", Operation: opDeployCheck, Message: leadTransferredAway})
	if !left || logged(h, "error", finishUnbriefedRecord) {
		t.Fatalf("records = %v, want the watch leaving the lead to the next daemon and nothing put before the user", h.logs.Records())
	}

	// The daemon the workspace moved to submits that very brief.
	setQueueErr(h, nil)()
	before := len(h.queue.submissions)
	if err := successorOf(t, h).AdoptWorkspace(context.Background(), "ws-fixer"); err != nil {
		t.Fatalf("AdoptWorkspace: %v", err)
	}
	if subs := h.queue.submissions[before:]; len(subs) != 1 || subs[0].Turn != f.SentBack.ID {
		t.Fatalf("submissions %+v, want the brief under its recorded turn alone", subs)
	}
}

// TestTheTransfersBoundCoversEveryActAFinishCarries holds the number the
// callers of a transfer wait by over every act the transfer may wait out.
func TestTheTransfersBoundCoversEveryActAFinishCarries(t *testing.T) {
	tests := []struct {
		name string
		act  time.Duration
	}{
		{name: "a store write", act: finishStoreBound},
		{name: "a finish put before the user", act: finishBeforeUserBound},
		{name: "a landing", act: finishLandingBound},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			waited := tc.act + TerminalDrainBound

			// Assert
			if waited > landingbound.Transfer {
				t.Fatalf("the transfer waits %v, past landingbound.Transfer, %v", waited, landingbound.Transfer)
			}
		})
	}
}
