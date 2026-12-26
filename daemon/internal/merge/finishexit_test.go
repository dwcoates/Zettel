package merge

import (
	"context"
	"errors"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/deploystate"
)

// Records of a finish the daemon's exit takes.
const (
	opDrain               = "daemon.merge.drain"
	finishExitWaitsRecord = "the exit waits for the act the merge queue lead's finish carries whole"
	finishExitDoneRecord  = "the merge queue lead's finish completed the act it carried before the exit; the next daemon carries the finish on"
	finishExitLateRecord  = "the act the merge queue lead's finish carries whole outlived the exit's bound; it is cut where it stands"
	landingExitLateRecord = "the landing the merge queue lead's finish carries whole outlived the exit's bound; it is left running, and the next daemon waits for it to end"
	finishExitCutsRecord  = "the daemon's exit cuts the merge queue lead's finish, which carries no act; the next daemon carries it on from the step recorded"
)

// drainAsync drains H's merges off the test's goroutine, as the exit does.
func drainAsync(h *harness) <-chan error {
	drained := make(chan error, 1)
	go func() { h.o.Drain(context.Background()); drained <- nil }()
	return drained
}

// parkGatePass parks the store write that records a passed gate, and answers
// what says it began and what lets it go on.
func parkGatePass(h *harness) (entered <-chan struct{}, release func()) {
	began, let := make(chan struct{}), make(chan struct{})
	h.o.deps.DB = &parkedWrites{DB: h.o.deps.DB, passing: func() { close(began); <-let }}
	return began, func() { close(let) }
}

// drainRecord answers the drain's record of MESSAGE at LEVEL.
func drainRecord(h *harness, level, message string) (dlog.Record, bool) {
	return dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: level, Operation: opDrain, Message: message})
}

func TestTheExitWaitsForTheActAFinishCarriesWhole(t *testing.T) {
	tests := []struct {
		name string
		act  carriedAct
		hold func(h *harness) (entered <-chan struct{}, release func())
		want deploystate.RemediationStep
	}{
		{name: "a landing is recorded, and no deploy starts", act: actLanding, want: deploystate.RemediationDeploying,
			hold: func(h *harness) (<-chan struct{}, func()) {
				began, let := h.hooks.hold("feature", "")
				return began, func() { close(let) }
			}},
		{name: "a gate's pass is recorded, and nothing lands", act: actStoreWrite, want: deploystate.RemediationLanding, hold: parkGatePass},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := finishing(t)
			entered, release := tt.hold(h)
			done := finishAsync(h)
			receiveWithin(t, entered, "the act")
			run := runGoing(t, h)

			// Act: the daemon exits inside the act.
			drained := drainAsync(h)
			waits := awaitLogged(t, h, dlog.RecordQuery{Level: "info", Operation: opDrain, Message: finishExitWaitsRecord})

			// Assert: the exit waits for it.
			if waits.Context["act"] != tt.act.name || waits.Context[dlog.KeyWorkspaceID] != "ws-fixer" {
				t.Fatalf("record %+v, want the lead's %s named", waits, tt.act.name)
			}
			select {
			case <-run.ended:
				t.Fatal("the run ended inside its act")
			case <-drained:
				t.Fatal("the drain returned inside the act")
			default:
			}

			// Act
			release()

			// Assert
			receiveWithin(t, drained, "the drain")
			receiveWithin(t, done, "the finish request's end")
			if f := finishOf(t, h); f == nil || f.Step != tt.want {
				t.Fatalf("finish %+v, want it at %s", f, tt.want)
			}
			if rolloutsFired(h) != 0 {
				t.Fatal("the exit let the finish start its deploy")
			}
			if record, ok := drainRecord(h, "info", finishExitDoneRecord); !ok || record.Context["act"] != tt.act.name || record.Context["waited_ms"] == nil {
				t.Fatalf("record %+v (found %v), want the act waited for and how long", record, ok)
			}
			noErrors(t, h)
		})
	}
}

func TestTheExitCutsAFinishCarryingNoActAtOnce(t *testing.T) {
	// Arrange: the finish's gate runs, which is carried by nothing.
	h := finishing(t)
	entered, release := holdGates(t, h)
	done := finishAsync(h)
	receiveWithin(t, entered, "the gate")
	run := runGoing(t, h)
	h.o.mu.Lock()
	h.o.draining = true
	cut, carried := h.o.endFinishesLocked()
	h.o.mu.Unlock()

	// Assert
	if len(cut) != 1 || cut[0] != run || len(carried) != 0 {
		t.Fatalf("cut %v, carried %v; want the gate's run cut and none waited for", cut, carried)
	}

	// Act
	release()

	// Assert
	receiveWithin(t, done, "the finish request's end")
	if f := finishOf(t, h); f == nil || f.Step != deploystate.RemediationGating {
		t.Fatalf("finish %+v, want it at its gate for the next daemon", f)
	}
	noErrors(t, h)
}

func TestTheExitRecordsTheFinishItCuts(t *testing.T) {
	// Arrange: a run registered and carrying nothing, which ends once cut.
	h := newHarness(t)
	h.o.mu.Lock()
	ctx, r := h.o.newFinishRunLocked(context.Background(), "ws-fixer")
	h.o.mu.Unlock()
	go func() { <-ctx.Done(); r.end() }()

	// Act
	h.o.Drain(context.Background())

	// Assert
	if record, ok := drainRecord(h, "info", finishExitCutsRecord); !ok || record.Context[dlog.KeyWorkspaceID] != "ws-fixer" {
		t.Fatalf("record %+v (found %v), want the cut finish named", record, ok)
	}
	if _, waited := drainRecord(h, "info", finishExitWaitsRecord); waited {
		t.Fatal("the exit waited for a finish carrying nothing")
	}
	receiveWithin(t, r.ended, "the cut run's end")
}

func TestAnActThatOutlivesTheExitsBoundIsAnErrorAndIsWaitedForOnce(t *testing.T) {
	// Arrange: a store write that does not end inside the exit's bound.
	h := finishing(t)
	entered, release := parkGatePass(h)
	done := finishAsync(h)
	receiveWithin(t, entered, "the act")
	h.o.gitBound, h.o.drainBound = time.Millisecond, time.Millisecond

	// Act: an immediate shutdown drains, and the teardown drains again.
	h.o.Drain(context.Background())
	h.o.Drain(context.Background())

	// Assert
	record, ok := drainRecord(h, "error", finishExitLateRecord)
	if !ok || record.Context["act"] != actStoreWrite.name || record.Context["bound"] != time.Millisecond.String() || record.Context[dlog.KeyWorkspaceID] != "ws-fixer" {
		t.Fatalf("record %+v (found %v), want the act and its bound at ERROR", record, ok)
	}
	waits := 0
	for _, r := range h.logs.Records() {
		if r.Message == finishExitWaitsRecord {
			waits++
		}
	}
	if waits != 1 {
		t.Fatalf("the act was waited for %d times, want once", waits)
	}
	release()
	receiveWithin(t, done, "the finish request's end")
}

func TestNoFinishStartsOnceTheDaemonExits(t *testing.T) {
	// Arrange: a start that entered the deploy check's lifetime before the exit
	// took every run, and registers after it.
	h := newHarness(t)
	h.o.mu.Lock()
	h.o.draining = true
	h.o.mu.Unlock()

	// Act
	h.o.startRemediationFinish(deploystate.RemediationFinish{Workspace: ids.WorkspaceID("ws-fixer"), Repo: deployCheckKey(h), Step: deploystate.RemediationLanding}, false)

	// Assert
	h.o.mu.Lock()
	running := len(h.o.remediationRuns)
	h.o.mu.Unlock()
	if running != 0 || !logged(h, "info", deployCheckNotRun) {
		t.Fatalf("runs %d, records %v; want none started, recorded at INFO", running, h.logs.Records())
	}
}

func TestALandingPastTheExitsBoundIsLeftRunningAndTheNextDaemonCompletesIt(t *testing.T) {
	// Arrange
	h := finishing(t)
	entered, release := h.hooks.hold("feature", "")
	done := finishAsync(h)
	receiveWithin(t, entered, "the landing")
	h.o.gitBound, h.o.drainBound = time.Millisecond, time.Millisecond

	// Act
	h.o.Drain(context.Background())

	// Assert: the run ended with the script still running.
	receiveWithin(t, done, "the finish request's end")
	if f := finishOf(t, h); f == nil || f.Step != deploystate.RemediationLanding || f.GateRounds != 0 || !checkoutHeld(t, h, deployCheckKey(h)) {
		t.Fatalf("finish %+v, checkout held %v; want it at its landing with the script running on", f, checkoutHeld(t, h, deployCheckKey(h)))
	}
	record, ok := drainRecord(h, "error", landingExitLateRecord)
	if !ok || record.Context["act"] != actLanding.name || record.Context["bound"] != time.Millisecond.String() || record.Context[dlog.KeyWorkspaceID] != "ws-fixer" {
		t.Fatalf("record %+v (found %v), want the landing and the bound at ERROR", record, ok)
	}
	if len(h.briefNames) != 0 || logged(h, "error", stepFailedRecord) || logged(h, "error", finishFailedExiting) {
		t.Fatalf("briefs %v, records %v; want nothing sent back and no failure of its own", h.briefNames, h.logs.Records())
	}

	// Act: the next daemon takes the finish up while the script runs.
	adopted := make(chan error, 1)
	go func() { adopted <- successorOf(t, h).AdoptWorkspace(context.Background(), "ws-fixer") }()
	awaitLogged(t, h, dlog.RecordQuery{Level: "info", Operation: opMainCheckout, Message: checkoutWaitsRecord})

	// Assert: it lands nothing beside it.
	if len(h.hooks.ran()) != 1 {
		t.Fatalf("landings %d, want none beside the one left running", len(h.hooks.ran()))
	}

	// Act
	close(release)

	// Assert
	if err := receiveWithin(t, adopted, "the next daemon's adoption"); err != nil {
		t.Fatalf("AdoptWorkspace: %v", err)
	}
	if f := finishOf(t, h); f == nil || f.Step != deploystate.RemediationDeploying || len(h.hooks.ran()) != 2 || rolloutsFired(h) != 1 {
		t.Fatalf("finish %+v after %d landings and %d rollouts, want the next daemon to have completed it", f, len(h.hooks.ran()), rolloutsFired(h))
	}
	if landings := landingsOf(t, h, deployCheckKey(h)); len(landings) != 1 {
		t.Fatalf("landings %+v, want it recorded once", landings)
	}
}

func TestALandingThatCouldNotReportToAnExitingDaemon(t *testing.T) {
	const (
		toExiting = "the remediation's direct landing could not report to a daemon that is exiting; the finish recorded it"
		byNobody  = "the remediation's direct landing landed, but neither its report nor the finish recorded it"
	)
	tests := []struct {
		name      string
		recordErr error
		wantLevel string
		want      string
		wantLands int
	}{
		{name: "one the finish recorded is INFO", wantLevel: "info", want: toExiting, wantLands: 1},
		{name: "one nothing recorded is an ERROR", recordErr: errors.New("disk full"), wantLevel: "error", want: byNobody},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := finishing(t)
			h.hooks.exits["feature"] = landDirectUnrecorded
			setDB(h, func(db *fakeDB) { db.landingErr = tt.recordErr })()
			entered, release := h.hooks.hold("feature", "")
			done := finishAsync(h)
			receiveWithin(t, entered, "the landing")

			// Act: the daemon exits under the landing.
			drained := drainAsync(h)
			awaitLogged(t, h, dlog.RecordQuery{Level: "info", Operation: opDrain, Message: finishExitWaitsRecord})
			close(release)
			receiveWithin(t, drained, "the drain")
			receiveWithin(t, done, "the finish request's end")

			// Assert
			if !logged(h, tt.wantLevel, tt.want) {
				t.Fatalf("records = %v, want %q at %s", h.logs.Records(), tt.want, tt.wantLevel)
			}
			if tt.recordErr == nil {
				noErrors(t, h)
			}

			// Act: the next daemon carries the finish on.
			if err := successorOf(t, h).AdoptWorkspace(context.Background(), "ws-fixer"); err != nil {
				t.Fatalf("AdoptWorkspace: %v", err)
			}

			// Assert: it lands nothing again.
			if landings := landingsOf(t, h, deployCheckKey(h)); len(landings) != tt.wantLands || len(h.hooks.ran()) != 1 || rolloutsFired(h) != 1 {
				t.Fatalf("landings %+v after %d scripts and %d rollouts; want %d recorded, one script and one deploy", landings, len(h.hooks.ran()), rolloutsFired(h), tt.wantLands)
			}
		})
	}
}

func TestALandingNeitherReportedNorRecordedOutsideAnExitIsAnError(t *testing.T) {
	// Arrange
	h := finishing(t)
	h.hooks.exits["feature"] = landDirectUnrecorded
	setDB(h, func(db *fakeDB) { db.landingErr = errors.New("disk full") })()

	// Act
	err := h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch)

	// Assert
	if err != nil || !logged(h, "error", "the remediation's direct landing landed, but neither its report nor the finish recorded it") {
		t.Fatalf("FinishRemediation = %v, records %v; want the unrecorded landing at ERROR", err, h.logs.Records())
	}
}

// TestASendBackCutAfterItsWriteIsBriefedOnceByTheNextDaemon covers the window
// between the write that sends a finish back and its brief's submission.
func TestASendBackCutAfterItsWriteIsBriefedOnceByTheNextDaemon(t *testing.T) {
	// Arrange: the gate fails, and the daemon exits inside the send-back's write.
	h := finishing(t)
	h.runner.runs = []scriptedRun{{Output: "FAIL", Code: 1}}
	began, let := make(chan struct{}), make(chan struct{})
	h.o.deps.DB = &parkedWrites{DB: h.o.deps.DB, sendingBack: func() { close(began); <-let }}
	done := finishAsync(h)
	receiveWithin(t, began, "the send-back's write")
	drained := drainAsync(h)
	awaitLogged(t, h, dlog.RecordQuery{Level: "info", Operation: opDrain, Message: finishExitWaitsRecord})

	// Act
	close(let)

	// Assert: the finish stands with its brief, which nothing submitted.
	receiveWithin(t, drained, "the drain")
	receiveWithin(t, done, "the finish request's end")
	f := finishOf(t, h)
	if f == nil || f.Step != deploystate.RemediationFixing || f.GateRounds != 1 || f.SentBack == nil || len(h.queue.submissions) != 0 {
		t.Fatalf("finish %+v, submissions %+v; want it sent back with its brief on record and not submitted", f, h.queue.submissions)
	}
	noErrors(t, h)

	// Act: the next daemon takes it up, and a later pass finds it again.
	next := successorOf(t, h)
	next.resumeRemediationFinishes(context.Background())
	next.resumeRemediationFinishes(context.Background())

	// Assert
	if len(h.queue.submissions) != 1 || h.queue.submissions[0].Turn != f.SentBack.ID || submittedText(h.queue.submissions[0]) != f.SentBack.Brief {
		t.Fatalf("submissions %+v, want the brief once, under turn %s", h.queue.submissions, f.SentBack.ID)
	}
	if again := finishOf(t, h); again == nil || again.Step != deploystate.RemediationFixing || again.GateRounds != 1 {
		t.Fatalf("finish %+v, want it still fixing after one round", again)
	}
}

func TestALandingThatCouldNotReportOnceTheExitBeganIsNoError(t *testing.T) {
	// Arrange: the shutdown began, and the drain has not.
	h := finishing(t)
	h.hooks.exits["feature"] = landDirectUnrecorded
	h.o.BeginExit()

	// Act
	err := h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch)

	// Assert
	if err != nil || !logged(h, "info", "the remediation's direct landing could not report to a daemon that is exiting; the finish recorded it") {
		t.Fatalf("FinishRemediation = %v, records %v; want the missed report at INFO", err, h.logs.Records())
	}
	noErrors(t, h)
}

func TestRecordCarriedSaysHowTheActEnded(t *testing.T) {
	const (
		runsOn = "the landing the merge queue lead's finish carried outlived its own bound under the exit and runs on; the next daemon waits for it to end"
		failed = "the act the merge queue lead's finish carried under the exit failed; the next daemon runs it again"
	)
	failure := errors.New("disk full")
	tests := []struct {
		name string
		act  error
		want string
	}{
		{name: "one that did what it does", want: finishExitDoneRecord},
		{name: "a landing left running", act: errLandingLeft, want: runsOn},
		{name: "one that failed", act: failure, want: failed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the exit takes the run inside its act.
			h := newHarness(t)
			h.o.mu.Lock()
			ctx, r := h.o.newFinishRunLocked(context.Background(), "ws-fixer")
			h.o.mu.Unlock()
			err := r.carry(ctx, actLanding, func() error {
				h.o.mu.Lock()
				defer h.o.mu.Unlock()
				h.o.endFinishesLocked()
				return tt.act
			})
			if !errors.Is(err, errFinishCutByExit) {
				t.Fatalf("carry = %v, want the exit's cut", err)
			}

			// Act
			h.o.recordCarried(opDrain, r, dlog.Context{"act": actLanding.name})

			// Assert
			record, ok := drainRecord(h, "info", tt.want)
			if !ok || record.Context["act"] != actLanding.name || (tt.act == failure) != (record.Context["error"] == failure.Error()) {
				t.Fatalf("record %+v (found %v), want %q", record, ok, tt.want)
			}
		})
	}
}

// TestAnActIsGivenUpAtADeadlineTheGitWaitSpent covers the wait handed to both of
// the exit's waits (Drain makes one): what a git command waited out leaves nothing
// for an act carried whole.
func TestAnActIsGivenUpAtADeadlineTheGitWaitSpent(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.o.gitBound = time.Millisecond
	h.o.mu.Lock()
	ctx, r := h.o.newFinishRunLocked(context.Background(), "ws-fixer")
	h.o.mu.Unlock()
	stop, release := h.o.newStopWait()
	defer release()
	h.o.awaitStoppingPoints(opDrain, nil, stop)
	receiveWithin(t, stop.expired, "the shared deadline")

	// Act
	h.o.awaitCarried(opDrain, map[*finishRun]carriedAct{r: actStoreWrite}, stop)

	// Assert
	if record, ok := drainRecord(h, "error", finishExitLateRecord); !ok || record.Context["bound"] != time.Millisecond.String() {
		t.Fatalf("record %+v (found %v), want the act given up at the same deadline", record, ok)
	}
	if !errors.Is(context.Cause(ctx), errFinishCutByExit) {
		t.Fatalf("the run's context ended %v, want it cut by the exit", context.Cause(ctx))
	}
	r.end()
}

func TestAFinishPutBeforeTheUserUnderTheExitSubmitsItsBrief(t *testing.T) {
	// Arrange: the last gate fails, and the escalation's brief is on its way.
	h := finishing(t)
	exhaustedGatingFinish(t, h)
	h.runner.runs = []scriptedRun{{Output: "FAIL", Code: 1}}
	began, release := make(chan struct{}), make(chan struct{})
	onBriefThenNext(h, "", func() { close(began); <-release }, func() {})
	ended := make(chan struct{})
	go func() { h.o.runRemediationFinish(context.Background(), *finishOf(t, h)); close(ended) }()
	receiveWithin(t, began, "the escalation's brief")

	// Act
	drained := drainAsync(h)
	waits := awaitLogged(t, h, dlog.RecordQuery{Level: "info", Operation: opDrain, Message: finishExitWaitsRecord})
	close(release)

	// Assert
	receiveWithin(t, drained, "the drain")
	receiveWithin(t, ended, "the finish's run")
	if waits.Context["act"] != actPutBeforeUser.name {
		t.Fatalf("record %+v, want the exit to wait for the finish put before the user", waits)
	}
	if f, m := finishOf(t, h), owedCheck(t, h); f != nil || m == nil || !m.Escalated() || len(h.queue.submissions) != 1 {
		t.Fatalf("finish %+v, check %+v after %d briefs; want it ended, escalated and told once", f, m, len(h.queue.submissions))
	}
}
