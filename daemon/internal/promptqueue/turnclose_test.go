package promptqueue

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/ids"
)

// THE DOOR ITSELF: the row closes and the feed is told together, and a failed
// durable write is recorded without hiding the turn's end.

func TestTheDoorTellsTheFeedTheCloseItRecorded(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	h.q.OnTurnEnded(theWorkspace, "turn-1", promptstate.CloseAgentDied)

	// Assert
	if got := h.db.closedTurns["turn-1"]; got != promptstate.CloseAgentDied {
		t.Fatalf("durable close = %s, want agent_died", got.String())
	}
	if got := h.feed.closedTells(); len(got) != 1 || got[0] != (closedTell{turn: "turn-1", how: promptstate.CloseAgentDied}) {
		t.Fatalf("feed tells = %+v, want the one agent_died close", got)
	}
}

// TestTheDoorRecordsTheDurableClose pins the record that says the row IS
// closed: the session watcher's `turn_ended` is written before the stamp, so
// an observer that must not cut a turn's close (a SIGKILL in a test, an
// investigation) waits on this one.
func TestTheDoorRecordsTheDurableClose(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	h.q.OnTurnEnded(theWorkspace, "turn-1", promptstate.CloseCompleted)

	// Assert
	if !logged(h.log.Records(), "debug", opTurnEnded, "stamped the turn's close") {
		t.Fatalf("records = %+v, want the durable close recorded", h.log.Records())
	}
}

func TestTheDoorDrawsTheEndingWhenTheDurableWriteFails(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.db.closeTurnErrs = map[ids.TurnID]error{"turn-1": errors.New("the store is down")}

	// Act
	h.q.OnTurnEnded(theWorkspace, "turn-1", promptstate.CloseFailed)

	// Assert
	if got := h.feed.closedTells(); len(got) != 1 {
		t.Fatalf("feed tells = %+v, want the ending drawn despite the failed write", got)
	}
	logged := false
	for _, record := range h.log.Records() {
		logged = logged || (record.Level == "error" && record.Operation == opTurnEnded)
	}
	if !logged {
		t.Fatalf("records = %+v, want the failed write at ERROR", h.log.Records())
	}
}

func TestATurnOfAnUnresolvableWorkspaceStillCloses(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.db.workspaceErr = errors.New("the workspace read failed")

	// Act
	h.q.OnTurnEnded(theWorkspace, "turn-1", promptstate.CloseCompleted)

	// Assert
	if got := h.db.closedTurns["turn-1"]; got != promptstate.CloseCompleted {
		t.Fatalf("durable close = %s, want completed", got.String())
	}
	if got := h.feed.closedTells(); len(got) != 1 {
		t.Fatalf("feed tells = %+v, want the ending drawn", got)
	}
}

func TestCloseOrphansTellsTheFeedEveryTurnItClosed(t *testing.T) {
	// Arrange
	h := newHarness(t)
	for _, turn := range []ids.TurnID{"turn-1", "turn-2"} {
		h.db.turns[turn] = &promptstate.Turn{ID: turn, Workspace: theWorkspace}
	}

	// Act
	report, err := h.q.CloseOrphans(context.Background(), theWorkspace, time.UnixMilli(1), promptstate.ResumeCut)

	// Assert
	if err != nil || len(report.Turns) != 2 {
		t.Fatalf("CloseOrphans = (%+v, %v), want both turns closed", report, err)
	}
	if got := h.feed.closedTells(); len(got) != 2 || got[0].how != promptstate.CloseKilled || got[1].how != promptstate.CloseKilled {
		t.Fatalf("feed tells = %+v, want both turns told killed, which draws interrupted", got)
	}
}

func TestCloseOrphansThatFailsTellsTheFeedNothing(t *testing.T) {
	// Arrange: the transaction is whole or nothing, so nothing closed.
	h := newHarness(t)
	h.db.turns["turn-1"] = &promptstate.Turn{ID: "turn-1", Workspace: theWorkspace}
	h.db.orphansErr = errors.New("the store is down")

	// Act
	_, err := h.q.CloseOrphans(context.Background(), theWorkspace, time.UnixMilli(1), promptstate.ResumeCut)

	// Assert
	if err == nil {
		t.Fatalf("CloseOrphans succeeded over a failed transaction")
	}
	if got := h.feed.closedTells(); len(got) != 0 {
		t.Fatalf("feed tells = %+v, want none for a close that did not happen", got)
	}
}

func TestClaimingAnOpenDisplacedTurnDrawsItsEnding(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.db.turns["turn-1"] = &promptstate.Turn{ID: "turn-1", Workspace: theWorkspace, Displaced: true}

	// Act
	claimed, err := h.q.ClaimDisplacedTurn(context.Background(), theWorkspace, "turn-1", "resubmitted-1")

	// Assert
	if err != nil || !claimed {
		t.Fatalf("ClaimDisplacedTurn = (%v, %v), want (true, nil)", claimed, err)
	}
	if got := h.feed.closedTells(); len(got) != 1 || got[0].how != promptstate.CloseOrphaned {
		t.Fatalf("feed tells = %+v, want the orphaned ending", got)
	}
}

func TestClaimingAnAlreadyClosedDisplacedTurnDrawsNothing(t *testing.T) {
	// Arrange: the capture's kill ended the turn through the door already.
	h := newHarness(t)
	how := promptstate.CloseKilled
	h.db.turns["turn-1"] = &promptstate.Turn{ID: "turn-1", Workspace: theWorkspace, Displaced: true, Close: &how}

	// Act
	claimed, err := h.q.ClaimDisplacedTurn(context.Background(), theWorkspace, "turn-1", "resubmitted-1")

	// Assert
	if err != nil || !claimed {
		t.Fatalf("ClaimDisplacedTurn = (%v, %v), want (true, nil)", claimed, err)
	}
	if got := h.feed.closedTells(); len(got) != 0 {
		t.Fatalf("feed tells = %+v, want none: the claim closed nothing", got)
	}
}

func TestAFailedDisplacedClaimIsHandedBack(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.db.claimErr = errors.New("the store is down")

	// Act
	_, err := h.q.ClaimDisplacedTurn(context.Background(), theWorkspace, "turn-1", "resubmitted-1")

	// Assert
	if err == nil {
		t.Fatalf("ClaimDisplacedTurn succeeded over a failed claim")
	}
}

// A context cut's record lives exactly as long as its turn: a cut closed
// through the door by any path — not only OnTurnEnded — no longer holds the
// queue's prompts behind it.
func TestTheDoorRetiresARunningCutWhoseTurnItCloses(t *testing.T) {
	tests := []struct {
		name  string
		close func(h *harness) error
	}{
		{name: "an orphan close", close: func(h *harness) error {
			_, err := h.q.CloseOrphans(context.Background(), theWorkspace, time.UnixMilli(1), promptstate.ResumeCut)
			return err
		}},
		{name: "a displaced claim", close: func(h *harness) error {
			_, err := h.q.ClaimDisplacedTurn(context.Background(), theWorkspace, "cut-1", "resubmitted-1")
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.db.turns["cut-1"] = &promptstate.Turn{ID: "cut-1", Workspace: theWorkspace, Displaced: true}
			h.beginCut("cut-1", conversationv1.SessionCommand_SESSION_COMMAND_COMPACT)
			// Act
			if err := tt.close(h); err != nil {
				t.Fatalf("close: %v", err)
			}
			// Assert
			if cut, ok := h.q.runningCut(theWorkspace); ok {
				t.Fatalf("running cut = %+v, want it retired with its turn", cut)
			}
		})
	}
}

func TestTheDoorLeavesARunningCutWhenAnotherTurnCloses(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.db.turns["turn-1"] = &promptstate.Turn{ID: "turn-1", Workspace: theWorkspace, Displaced: true}
	h.beginCut("cut-1", conversationv1.SessionCommand_SESSION_COMMAND_COMPACT)
	// Act
	if _, err := h.q.ClaimDisplacedTurn(context.Background(), theWorkspace, "turn-1", "resubmitted-1"); err != nil {
		t.Fatalf("ClaimDisplacedTurn: %v", err)
	}
	// Assert
	if _, ok := h.q.runningCut(theWorkspace); !ok {
		t.Fatal("a close of another turn retired the running cut")
	}
}

// refusedStart leaves T1 held after a start no session took, its row open since
// it could not be taken back.
func refusedStart(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.db.takeBackErr = errors.New("disk gone")
	h.sender.startErr = errShimQueryDead
	submitT1(t, h)
	return h
}

// closeT1 closes T1 as a retired prompt's turn.
func closeT1(t *testing.T, h *harness) error {
	t.Helper()
	log, err := h.q.logger(context.Background(), theWorkspace)
	if err != nil {
		t.Fatalf("logger: %v", err)
	}
	return h.q.closeUndelivered(context.Background(), theWorkspace, "t1", log)
}

func TestDroppingAPromptNoSessionTookClosesItsTurn(t *testing.T) {
	// Arrange
	h := refusedStart(t)

	// Act
	err := h.q.Drop(context.Background(), theWorkspace, "t1")

	// Assert
	if how, closed := h.db.closedTurns["t1"]; err != nil || !closed || how != promptstate.CloseWithdrawn {
		t.Fatalf("Drop = %v, close = (%s, %v); want the row closed withdrawn", err, how.String(), closed)
	}
}

func TestDroppingAPromptNeverStartedClosesNoTurn(t *testing.T) {
	// Arrange
	h := newHarness(t)
	queuedBehind(t, h, "t1")

	// Act
	err := h.q.Drop(context.Background(), theWorkspace, "t1")

	// Assert
	if _, closed := h.db.closedTurns["t1"]; err != nil || closed {
		t.Fatalf("Drop = %v, closed = %v; want no turn closed", err, closed)
	}
}

func TestSupersedingANoticeNoSessionTookClosesItsTurn(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.db.takeBackErr = errors.New("disk gone")
	h.sender.startErr = errShimQueryDead
	if _, err := h.q.Submit(context.Background(), notice("t1")); err != nil {
		t.Fatalf("Submit: %v", err)
	}

	// Act
	superseded, err := h.q.Supersede(context.Background(), theWorkspace, "t1")

	// Assert
	if how, closed := h.db.closedTurns["t1"]; err != nil || !superseded || !closed || how != promptstate.CloseWithdrawn {
		t.Fatalf("Supersede = (%v, %v), close = (%s, %v); want the row closed withdrawn", superseded, err, how.String(), closed)
	}
}

func TestARetiredPromptsClosedTurnStaysAsItClosed(t *testing.T) {
	// Arrange
	h := refusedStart(t)
	if err := h.db.CloseTurn(context.Background(), "t1", instant, promptstate.CloseKilled); err != nil {
		t.Fatalf("CloseTurn: %v", err)
	}

	// Act
	err := closeT1(t, h)

	// Assert
	if how := h.db.closedTurns["t1"]; err != nil || how != promptstate.CloseKilled {
		t.Fatalf("closeUndelivered = %v, close = %s; want the first close kept", err, how.String())
	}
}

func TestARetiredPromptsTurnInACallIsLeftToTheCall(t *testing.T) {
	// Arrange
	h := newHarness(t)
	var err error
	var closed bool
	h.sender.startHook = func() {
		h.sender.startHook = nil
		err = closeT1(t, h)
		_, closed = h.db.closedTurns["t1"]
	}

	// Act
	submitT1(t, h)

	// Assert
	if err != nil || closed {
		t.Fatalf("closeUndelivered = %v, closed = %v; want the starting turn's row left open", err, closed)
	}
}

func TestDroppingAPromptWhoseTurnCannotBeSettledFailsLoudly(t *testing.T) {
	tests := []struct {
		name       string
		fail       func(h *harness)
		wantRecord string
	}{
		{"the row cannot be read", func(h *harness) { h.db.turnErr = errors.New("disk gone") },
			"could not read whether a retired prompt's turn stands open; a start no session took would leave it so"},
		{"the row cannot be closed", func(h *harness) { h.db.closeTurnErrs = map[ids.TurnID]error{"t1": errors.New("disk gone")} },
			"could not stamp the turn's close; its ending is drawn regardless"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := refusedStart(t)
			tc.fail(h)

			// Act
			err := h.q.Drop(context.Background(), theWorkspace, "t1")

			// Assert
			if err == nil || !strings.Contains(err.Error(), "disk gone") {
				t.Fatalf("Drop = %v, want the store's failure", err)
			}
			if !logged(h.log.Records(), "error", opTurnEnded, tc.wantRecord) {
				t.Fatalf("records = %+v, want %q at error", h.log.Records(), tc.wantRecord)
			}
		})
	}
}
