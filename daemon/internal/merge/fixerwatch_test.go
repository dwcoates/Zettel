package merge

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/promptapi"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// fixerTurnEnded records TURN of ws-fixer as ended by the agent.
func fixerTurnEnded(h *harness, turn ids.TurnID) {
	fixerTurnClosed(h, turn, promptstate.CloseCompleted)
}

// fixerTurnClosed records TURN of ws-fixer as ended with CLOSED.
func fixerTurnClosed(h *harness, turn ids.TurnID, closed promptstate.TurnClose) {
	at := deployStarted.Add(2 * time.Minute)
	h.db.mu.Lock()
	defer h.db.mu.Unlock()
	h.db.turns["ws-fixer"] = append(h.db.turns["ws-fixer"], promptstate.Turn{ID: turn, Workspace: "ws-fixer", Close: &closed, ClosedAt: &at})
}

// watch settles the harness's dispatched check as M records it.
func watch(t *testing.T, h *harness, m deploystate.DeployCheck) {
	t.Helper()
	ctx := context.Background()
	q, ok, err := h.o.checkedQueueOf(ctx, deployCheckKey(h))
	if err != nil || !ok {
		t.Fatalf("checkedQueueOf = (%v, %v)", ok, err)
	}
	h.o.watchFixer(ctx, q, m, dlog.Context{})
}

// stillDispatched fails unless the check is still dispatched to ws-fixer and
// not escalated.
func stillDispatched(t *testing.T, h *harness) {
	t.Helper()
	if m := owedCheck(t, h); m == nil || !m.Dispatched || m.Escalated() {
		t.Fatalf("check %+v, want it still dispatched to the fixer", m)
	}
}

func TestADispatchedFixerWhoseTurnEndedWithoutAFixIsEscalated(t *testing.T) {
	// Arrange
	h := finishing(t)
	fixerTurnEnded(h, aFixerTurn.ID)

	// Act
	watch(t, h, *owedCheck(t, h))

	// Assert
	if heldEscalation(t, h) != "ws-fixer" || !strings.Contains(owedCheck(t, h).EscalationBrief, fixerStoppedSummary) {
		t.Fatalf("check %+v, want it escalated to the fixer with why", owedCheck(t, h))
	}
	if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: opRemediationFinish,
		Message: "the merge queue lead cannot land its fix; the chain is escalated to the user and the queue is held for them"}); !ok {
		t.Fatalf("records = %v, want the escalation recorded", h.logs.Records())
	}
}

func TestADispatchedFixerAtWorkHoldsTheQueue(t *testing.T) {
	// Arrange: the fixer's brief reached it and runs.
	h := finishing(t)

	// Act
	watch(t, h, *owedCheck(t, h))

	// Assert
	stillDispatched(t, h)
	if len(h.awaitedTurns) != 0 {
		t.Fatalf("awaited %v, want nothing waited on", h.awaitedTurns)
	}
	if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "info", Operation: opDeployCheck, Message: fixTurnWaitedOn}); !ok {
		t.Fatalf("records = %v, want the turn under way recorded", h.logs.Records())
	}
}

func TestAFixerWhoseTurnEndedWithItsFinishUnderWayIsNotEscalated(t *testing.T) {
	// Arrange
	h := finishing(t)
	fixerTurnEnded(h, aFixerTurn.ID)
	if _, err := h.db.BeginRemediationFinish(context.Background(), deploystate.RemediationFinish{Workspace: "ws-fixer", Repo: deployCheckKey(h), StartedAt: deployStarted}); err != nil {
		t.Fatal(err)
	}

	// Act
	watch(t, h, *owedCheck(t, h))

	// Assert
	stillDispatched(t, h)
}

func TestAFixersBriefThatNeverReachedTheQueueIsSubmittedAsItWas(t *testing.T) {
	// Arrange: the brief was recorded, and the daemon stopped before it was
	// submitted.
	h := finishing(t)
	sentBackWith(t, h, aSendBack)

	// Act
	watch(t, h, *owedCheck(t, h))

	// Assert
	stillDispatched(t, h)
	subs := h.queue.submissions
	if len(subs) != 1 || subs[0].WS != "ws-fixer" || subs[0].Turn != "turn-unsent" || subs[0].Origin != conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_TEST_REPAIR || submittedText(subs[0]) != aSendBack.Brief {
		t.Fatalf("submitted %+v, want the recorded brief submitted under its own turn and origin", subs)
	}
}

func TestADispatchWithNoFixTurnIsABrokenStore(t *testing.T) {
	// Arrange: a dispatch is only ever recorded with its turn, so a check
	// read without one is an invariant violation.
	h := finishing(t)
	m := *owedCheck(t, h)
	m.FixerTurn = deploystate.FixerTurn{}

	// Act
	defer func() {
		// Assert
		if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "dispatched with no fix turn recorded") {
			t.Fatalf("recovered %v, want the missing fix turn to panic", r)
		}
	}()
	watch(t, h, m)
}

func TestAFixerThatStoppedButCannotBeEscalatedHoldsTheQueueLoudly(t *testing.T) {
	// Arrange
	h := finishing(t)
	fixerTurnEnded(h, aFixerTurn.ID)
	m := *owedCheck(t, h)
	h.db.mu.Lock()
	h.db.deployCheckErr = errors.New("database is locked")
	h.db.mu.Unlock()

	// Act
	watch(t, h, m)

	// Assert
	rec, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: opDeployCheck,
		Message: "the merge queue lead stopped without a fix, and its check could not be read to escalate it; the check is escalated to the user"})
	if !ok || rec.Context["error"] != "database is locked" || rec.Context["lead"] != "ws-fixer" {
		t.Fatalf("records = %v, want the failed escalation recorded with its cause", h.logs.Records())
	}
}

func TestFixerTurnEndedSettlesOnlyADispatchedFixersCheck(t *testing.T) {
	tests := []struct {
		name          string
		ws            ids.WorkspaceID
		wantEscalated bool
	}{
		{name: "the dispatched fixer's turn end settles its check", ws: "ws-fixer", wantEscalated: true},
		{name: "another workspace's turn end is no check's", ws: "ws-one"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := finishing(t)
			fixerTurnEnded(h, aFixerTurn.ID)

			// Act
			h.o.FixerTurnEnded(context.Background(), tt.ws)

			// Assert
			if got := owedCheck(t, h).Escalated(); got != tt.wantEscalated {
				t.Fatalf("escalated %v, want %v", got, tt.wantEscalated)
			}
		})
	}
}

// aSendBack is the brief a finish is sent back with that the lead has not had.
var aSendBack = deploystate.FixerTurn{ID: "turn-unsent", Brief: "the gate failed; fix it", Origin: int32(conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_TEST_REPAIR)}

// sentBackWith stands ws-fixer's finish at fixing, sent back with TURN, whose
// submission the daemon that sent it never made.
func sentBackWith(t *testing.T, h *harness, turn deploystate.FixerTurn) {
	t.Helper()
	ctx := context.Background()
	if _, err := h.db.BeginRemediationFinish(ctx, deploystate.RemediationFinish{Workspace: "ws-fixer", Repo: deployCheckKey(h), StartedAt: deployStarted}); err != nil {
		t.Fatal(err)
	}
	if moved, _, err := h.db.SendRemediationBack(ctx, "ws-fixer", deploystate.RemediationGating, turn, deployStarted); err != nil || !moved {
		t.Fatalf("SendRemediationBack = (%v, %v)", moved, err)
	}
}

// fixTurnWaitedOn is the record of a pass that found the lead's fix turn under
// way.
const fixTurnWaitedOn = "the lead's fix turn is under way; its end runs the check's next round"

func TestBriefFixer(t *testing.T) {
	const cutRecord = "the submission of the lead's brief was cut; the daemon that takes its finish up submits it"
	refused := errors.New("queue closed")
	tests := []struct {
		name    string
		watched bool
		// cut ends the caller's work inside the submission.
		cut       bool
		submitErr error
		wantPass  bool
		wantLevel string
		wantLog   string
	}{
		{name: "a brief a dispatched check waits on is submitted, and a pass waits on it", watched: true, wantPass: true},
		{name: "a brief no check waits on is submitted, and no pass runs"},
		{name: "a submission cut is left to the next daemon, and no pass runs", watched: true, cut: true, submitErr: context.Canceled, wantLevel: "info", wantLog: cutRecord},
		{name: "a submission that failed is recorded, and the pass submits it again", watched: true, submitErr: refused, wantPass: true, wantLevel: "error", wantLog: "the lead's brief could not be submitted"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := finishing(t)
			sentBackWith(t, h, aSendBack)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			fail := setQueueErr(h, tt.submitErr)
			onBriefThenNext(h, aSendBack.Brief, func() {
				fail()
				if tt.cut {
					cancel()
				}
			}, setQueueErr(h, nil))

			// Act
			err := h.o.briefFixer(ctx, "ws-fixer", aSendBack, tt.watched, func() {}, dlog.Context{dlog.KeyWorkspaceID: "ws-fixer"})

			// Assert
			if !errors.Is(err, tt.submitErr) {
				t.Fatalf("briefFixer = %v, want %v", err, tt.submitErr)
			}
			for _, sub := range h.queue.submissions {
				if sub.WS != "ws-fixer" || sub.Turn != aSendBack.ID || submittedText(sub) != aSendBack.Brief || int32(sub.Origin) != aSendBack.Origin {
					t.Fatalf("submitted %+v, want the recorded brief under its own turn and origin", sub)
				}
			}
			want := 1
			if tt.wantPass && tt.submitErr != nil {
				want = 2
			}
			if len(h.queue.submissions) != want {
				t.Fatalf("submitted %d times, want %d", len(h.queue.submissions), want)
			}
			if _, passed := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "info", Operation: opDeployCheck, Message: fixTurnWaitedOn}); passed != tt.wantPass {
				t.Fatalf("records = %v, want a pass waiting on the turn %v", h.logs.Records(), tt.wantPass)
			}
			if tt.wantLog == "" {
				noErrors(t, h)
				return
			}
			record, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: tt.wantLevel, Operation: opDeployCheck, Message: tt.wantLog})
			if !ok || record.Context[dlog.KeyWorkspaceID] != "ws-fixer" || record.Context["turn"] != string(aSendBack.ID) {
				t.Fatalf("record %+v (found %v), want %q at %s naming the lead and its turn", record, ok, tt.wantLog, tt.wantLevel)
			}
		})
	}
}

func TestAFixTurnTheUserInterruptedIsNotEscalated(t *testing.T) {
	// Arrange: the user interrupted the lead's fix turn.
	h := finishing(t)
	fixerTurnClosed(h, aFixerTurn.ID, promptstate.CloseKilled)

	// Act
	watch(t, h, *owedCheck(t, h))

	// Assert
	stillDispatched(t, h)
	if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "info", Operation: opDeployCheck,
		Message: "the user interrupted the lead's fix turn; the fix is left to the user's turns with the lead, and nothing is escalated"}); !ok {
		t.Fatalf("records = %v, want the interrupt recorded", h.logs.Records())
	}
}

// TestAFixerWatchThatFailsEscalatesTheCheck pins that the fixer watch's
// failures escalate the dispatched check rather than only logging a hold: a
// fix turn never brought on ends with no edge, so nothing would run the
// watch again.
func TestAFixerWatchThatFailsEscalatesTheCheck(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, h *harness)
		what    string
		cause   string
	}{
		{name: "a finish that cannot be read", what: "could not read whether the merge queue lead's finish is under way", cause: "database is locked",
			arrange: func(t *testing.T, h *harness) {
				setDB(h, func(db *fakeDB) { db.remediationFinishesErr = errors.New("database is locked") })()
			}},
		{name: "a fix brief that cannot be brought on", what: "could not tell where the merge queue lead's fix turn stands", cause: "queue closed",
			arrange: func(t *testing.T, h *harness) {
				sentBackWith(t, h, aSendBack)
				onBriefThenNext(h, aSendBack.Brief, setQueueErr(h, errors.New("queue closed")), setQueueErr(h, nil))
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := finishing(t)
			tt.arrange(t, h)

			// Act
			h.o.watchFixer(context.Background(), queueOf(t, h), *owedCheck(t, h), dlog.Context{"repo": string(deployCheckKey(h))})

			// Assert
			setDB(h, func(db *fakeDB) { db.remediationFinishesErr = nil })()
			assertRoundFailureEscalated(t, h, tt.what, tt.cause)
			if owedCheck(t, h).Dispatched {
				t.Fatalf("check %+v, want the dispatch over with the escalation", owedCheck(t, h))
			}
		})
	}
}

func TestABriefsPassOutlivesTheWorkThatGaveIt(t *testing.T) {
	// Arrange: the caller's work ends as its brief is submitted, as a finish's
	// run does.
	h := finishing(t)
	sentBackWith(t, h, aSendBack)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.queue.onSubmit = func(promptapi.Submission) { cancel() }

	// Act
	err := h.o.briefFixer(ctx, "ws-fixer", aSendBack, true, func() {}, dlog.Context{})

	// Assert
	if err != nil {
		t.Fatalf("briefFixer: %v", err)
	}
	if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "info", Operation: opDeployCheck, Message: fixTurnWaitedOn}); !ok {
		t.Fatalf("records = %v, want the pass to have found the brief's turn under way", h.logs.Records())
	}
}

func TestAFixBriefThatLeftTheQueueUnsentIsJudgedByTheLead(t *testing.T) {
	const busyRecord = "the lead's fix brief left the prompt queue unsent and the lead has more to do; its next turn's end runs the check's next round"
	tests := []struct {
		name          string
		arrange       func(h *harness)
		wantEscalated bool
		wantLog       string
	}{
		{name: "an idle lead's check is escalated", arrange: func(*harness) {}, wantEscalated: true},
		{name: "a lead with more to do keeps it", wantLog: busyRecord, arrange: func(h *harness) {
			setDB(h, func(db *fakeDB) {
				db.heldPrompts = map[ids.WorkspaceID][]promptstate.HeldPrompt{"ws-fixer": {{Turn: "t-other", Workspace: "ws-fixer"}}}
			})()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := finishing(t)
			retireHeld(h, aFixerTurn.ID, "dropped")
			tt.arrange(h)

			// Act
			watch(t, h, *owedCheck(t, h))

			// Assert: the dropped brief itself is never submitted again.
			if m := owedCheck(t, h); m == nil || m.Escalated() != tt.wantEscalated {
				t.Fatalf("check %+v, want it escalated %v", m, tt.wantEscalated)
			}
			for _, sub := range h.queue.submissions {
				if sub.Turn == aFixerTurn.ID {
					t.Fatalf("submitted %+v, want the dropped brief left dropped", sub)
				}
			}
			if tt.wantLog != "" {
				if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "info", Operation: opDeployCheck, Message: tt.wantLog}); !ok {
					t.Fatalf("records = %v, want %q", h.logs.Records(), tt.wantLog)
				}
			}
		})
	}
}

func TestAFixBriefRefusedAsItsLeadMovesIsNoFailure(t *testing.T) {
	// Arrange: the lead's workspace is handed on inside the submission.
	h := finishing(t)
	sentBackWith(t, h, aSendBack)
	setQueueErr(h, errors.New("the workspace moved"))()
	h.queue.onSubmit = func(promptapi.Submission) {
		h.o.mu.Lock()
		defer h.o.mu.Unlock()
		h.o.finishMoves["ws-fixer"] = finishAway
	}

	// Act
	watch(t, h, *owedCheck(t, h))

	// Assert
	stillDispatched(t, h)
	record, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "info", Operation: opDeployCheck,
		Message: leadTransferredAway})
	if !ok || record.Context["turn"] != string(aSendBack.ID) || !strings.Contains(fmt.Sprint(record.Context["cause"]), "the workspace moved") {
		t.Fatalf("record %+v (found %v), want the move recorded with its turn and cause", record, ok)
	}
}

func TestACheckLeftToAMovedLeadRunsAgainShouldTheHandoverEndHere(t *testing.T) {
	tests := []struct {
		name string
		// movesInside is whether the lead moves inside its brief's submission,
		// not before the watch.
		movesInside bool
	}{
		{name: "a lead that moved before the watch"},
		{name: "a lead that moved as its brief was brought on", movesInside: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := finishing(t)
			sentBackWith(t, h, aSendBack)
			moves := func() {
				h.o.mu.Lock()
				defer h.o.mu.Unlock()
				h.o.finishMoves["ws-fixer"] = finishAway
			}
			if tt.movesInside {
				setQueueErr(h, errors.New("the workspace moved"))()
				h.queue.onSubmit = func(promptapi.Submission) { moves() }
			} else {
				moves()
			}

			// Act
			watch(t, h, *owedCheck(t, h))

			// Assert
			stillDispatched(t, h)
			l := &h.o.deployCheckLife
			l.mu.Lock()
			defer l.mu.Unlock()
			if !l.handedOver {
				t.Fatal("the round is not owed, want it run again should this daemon serve the lead again")
			}
		})
	}
}
