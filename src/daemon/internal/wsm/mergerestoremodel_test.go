package wsm

import (
	"context"
	"errors"
	"testing"
)

func TestMergeRestoreModel(t *testing.T) {
	tests := []struct {
		name      string
		holds     []string
		wantModel string
		wantHeld  bool
	}{
		{name: "nothing held answers none", wantHeld: false},
		{name: "a held model is answered", holds: []string{"opus"}, wantModel: "opus", wantHeld: true},
		{name: "a second hold keeps the first model", holds: []string{"opus", "sonnet"}, wantModel: "opus", wantHeld: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			ws := testWorkspace(t, s)
			for _, model := range tt.holds {
				if err := s.HoldMergeRestoreModel(context.Background(), ws.ID, model); err != nil {
					t.Fatalf("HoldMergeRestoreModel(%q): %v", model, err)
				}
			}

			// Act
			model, held, err := s.MergeRestoreModel(context.Background(), ws.ID)

			// Assert: the read leaves the model held.
			if again, _, _ := s.MergeRestoreModel(context.Background(), ws.ID); again != model {
				t.Fatalf("a second read = %q, want %q still held", again, model)
			}
			if err != nil {
				t.Fatalf("MergeRestoreModel: %v", err)
			}
			if model != tt.wantModel || held != tt.wantHeld {
				t.Fatalf("MergeRestoreModel = (%q, %v), want (%q, %v)", model, held, tt.wantModel, tt.wantHeld)
			}
		})
	}
}

func TestClearMergeRestoreModelForgetsTheHeldModel(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ws := testWorkspace(t, s)
	if err := s.HoldMergeRestoreModel(context.Background(), ws.ID, "opus"); err != nil {
		t.Fatalf("HoldMergeRestoreModel: %v", err)
	}

	// Act
	errClear := s.ClearMergeRestoreModel(context.Background(), ws.ID)
	errAgain := s.ClearMergeRestoreModel(context.Background(), ws.ID)

	// Assert
	if errClear != nil || errAgain != nil {
		t.Fatalf("ClearMergeRestoreModel = %v, then %v with none held; want neither refused", errClear, errAgain)
	}
	if model, held, err := s.MergeRestoreModel(context.Background(), ws.ID); err != nil || held || model != "" {
		t.Fatalf("MergeRestoreModel = (%q, %v, %v), want nothing held", model, held, err)
	}
}

func TestHoldMergeRestoreModelRefusesAnEmptyModel(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ws := testWorkspace(t, s)

	// Act
	err := s.HoldMergeRestoreModel(context.Background(), ws.ID, "")

	// Assert
	if err == nil {
		t.Fatal("HoldMergeRestoreModel(\"\") succeeded, want a refusal")
	}
	if _, held, _ := s.MergeRestoreModel(context.Background(), ws.ID); held {
		t.Fatal("a refused hold left a model held")
	}
}

func TestMergeRestoreModelRefusesAnUnknownWorkspace(t *testing.T) {
	tests := []struct {
		name string
		op   string
		act  func(s *store) error
	}{
		{name: "hold", op: "daemon.wsm.hold_merge_restore_model", act: func(s *store) error {
			return s.HoldMergeRestoreModel(context.Background(), "ws-unknown", "opus")
		}},
		{name: "read", op: "daemon.wsm.merge_restore_model", act: func(s *store) error {
			_, _, err := s.MergeRestoreModel(context.Background(), "ws-unknown")
			return err
		}},
		{name: "clear", op: "daemon.wsm.clear_merge_restore_model", act: func(s *store) error {
			return s.ClearMergeRestoreModel(context.Background(), "ws-unknown")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := testStore(t)

			// Act
			err := tt.act(s)

			// Assert
			if !errors.Is(err, ErrNotFound) {
				t.Fatalf("%s = %v, want ErrNotFound", tt.name, err)
			}
			if !loggedOperation(log, tt.op, "debug") {
				t.Fatalf("the refused call was not recorded: %v", log.Records())
			}
		})
	}
}

func TestMergeSwitchedModelFollowsTheHeldModel(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ws := testWorkspace(t, s)
	before, errBefore := s.MergeSwitchedModel(context.Background(), ws.ID)

	// Act
	if err := s.HoldMergeRestoreModel(context.Background(), ws.ID, "opus"); err != nil {
		t.Fatal(err)
	}
	after, errAfter := s.MergeSwitchedModel(context.Background(), ws.ID)

	// Assert
	if errBefore != nil || errAfter != nil || before || !after {
		t.Fatalf("switched before the hold = %v (%v), after = %v (%v); want false, then true", before, errBefore, after, errAfter)
	}
}

func TestMergeSwitchedModelRefusesAnUnknownWorkspace(t *testing.T) {
	// Arrange
	s, _ := testStore(t)

	// Act
	_, err := s.MergeSwitchedModel(context.Background(), "no-such")

	// Assert
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("MergeSwitchedModel = %v, want not found", err)
	}
}
