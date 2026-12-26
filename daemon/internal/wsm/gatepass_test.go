package wsm

import (
	"context"
	"testing"
	"time"
)

// gatePassRows are the two rows a prompt that passes a cold gate stands in:
// an agent's prompt's arrival wait and a create prompt's hold, both on WS.
func gatePassRows(t *testing.T, s DB, ws WorkspaceID) (ArrivalWait, HeldPrompt) {
	t.Helper()
	wait := arrivalWait(ws, 100)
	held := HeldPrompt{Workspace: ws, Turn: NewTurnID(), Said: said("the first prompt"), Origin: "PROMPT_ORIGIN_WORKSPACE_CREATED", QueuedAt: instant}
	if err := s.PutArrivalWait(context.Background(), wait); err != nil {
		t.Fatalf("PutArrivalWait: %v", err)
	}
	if err := s.PutHeldPrompt(context.Background(), held); err != nil {
		t.Fatalf("PutHeldPrompt: %v", err)
	}
	return wait, held
}

// gatePassesSpent answers whether WS's one arrival wait and one hold each
// carry a spent pass.
func gatePassesSpent(t *testing.T, s DB, ws WorkspaceID) (wait, held bool) {
	t.Helper()
	waits, err := s.ArrivalWaits(context.Background(), ws)
	if err != nil || len(waits) != 1 {
		t.Fatalf("ArrivalWaits = %+v, %v; want one", waits, err)
	}
	holds, err := s.HeldPrompts(context.Background(), ws)
	if err != nil || len(holds) != 1 {
		t.Fatalf("HeldPrompts = %+v, %v; want one", holds, err)
	}
	return waits[0].GatePassSpent, holds[0].GatePassSpent
}

func TestSpendGatePassesMarksOnlyTheTurnsItNames(t *testing.T) {
	tests := []struct {
		name               string
		turns              func(ArrivalWait, HeldPrompt) []TurnID
		wantWait, wantHeld bool
	}{
		{name: "none", turns: func(ArrivalWait, HeldPrompt) []TurnID { return nil }},
		{name: "a waiting prompt", turns: func(w ArrivalWait, _ HeldPrompt) []TurnID { return []TurnID{w.Turn} }, wantWait: true},
		{name: "a held create prompt", turns: func(_ ArrivalWait, h HeldPrompt) []TurnID { return []TurnID{h.Turn} }, wantHeld: true},
		{name: "both, and a turn already gone", turns: func(w ArrivalWait, h HeldPrompt) []TurnID {
			return []TurnID{w.Turn, NewTurnID(), h.Turn}
		}, wantWait: true, wantHeld: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			ws := testWorkspace(t, s).ID
			wait, held := gatePassRows(t, s, ws)

			// Act
			err := s.SpendGatePasses(context.Background(), tt.turns(wait, held))

			// Assert
			gotWait, gotHeld := gatePassesSpent(t, s, ws)
			if err != nil || gotWait != tt.wantWait || gotHeld != tt.wantHeld {
				t.Fatalf("after SpendGatePasses = %v: wait spent %v, hold spent %v; want %v, %v", err, gotWait, gotHeld, tt.wantWait, tt.wantHeld)
			}
		})
	}
}

func TestAPromptRecordedAgainKeepsItsSpentGatePass(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ws := testWorkspace(t, s).ID
	wait, held := gatePassRows(t, s, ws)
	if err := s.SpendGatePasses(context.Background(), []TurnID{wait.Turn, held.Turn}); err != nil {
		t.Fatalf("SpendGatePasses: %v", err)
	}
	wait.Reason, wait.Why, wait.QueuedAt = WaitColdGate, "the session is parked at its cold gate", time.Unix(300, 0).UTC()

	// Act
	waitErr, heldErr := s.PutArrivalWait(context.Background(), wait), s.PutHeldPrompt(context.Background(), held)

	// Assert
	gotWait, gotHeld := gatePassesSpent(t, s, ws)
	if waitErr != nil || heldErr != nil || !gotWait || !gotHeld {
		t.Fatalf("recorded again (%v, %v): wait spent %v, hold spent %v; want both still spent", waitErr, heldErr, gotWait, gotHeld)
	}
}

func TestSpendGatePassesAnswersAStoreFailure(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	wait, _ := gatePassRows(t, s, testWorkspace(t, s).ID)
	ended, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	err := s.SpendGatePasses(ended, []TurnID{wait.Turn})

	// Assert
	if err == nil {
		t.Fatal("SpendGatePasses under an ended context = nil, want its failure")
	}
}
