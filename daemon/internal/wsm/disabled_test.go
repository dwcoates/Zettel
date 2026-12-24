package wsm

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSetDisabledIsReadBackWithItsFirstInstant(t *testing.T) {
	first, again := time.Unix(100, 0), time.Unix(200, 0)
	tests := []struct {
		name string
		act  func(s *store, id WorkspaceID) error
		want *time.Time
	}{
		{name: "never disabled", act: func(*store, WorkspaceID) error { return nil }},
		{name: "disabled", want: &first, act: func(s *store, id WorkspaceID) error {
			return s.SetDisabled(context.Background(), id, true, first)
		}},
		{name: "disabled twice keeps the first instant", want: &first, act: func(s *store, id WorkspaceID) error {
			return errors.Join(s.SetDisabled(context.Background(), id, true, first), s.SetDisabled(context.Background(), id, true, again))
		}},
		{name: "enabled again", act: func(s *store, id WorkspaceID) error {
			return errors.Join(s.SetDisabled(context.Background(), id, true, first), s.SetDisabled(context.Background(), id, false, again))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			ws := testWorkspaceNamed(t, s, "one")

			// Act
			err := tt.act(s, ws.ID)

			// Assert
			got, readErr := s.Workspace(context.Background(), ws.ID)
			if err != nil || readErr != nil {
				t.Fatalf("SetDisabled: %v; read: %v", err, readErr)
			}
			if got.Disabled() != (tt.want != nil) || (tt.want != nil && !got.DisabledAt.Equal(*tt.want)) {
				t.Fatalf("DisabledAt = %v, want %v", got.DisabledAt, tt.want)
			}
		})
	}
}

func TestSetDisabledRefusesAnUnknownWorkspace(t *testing.T) {
	// Arrange
	s, _ := testStore(t)

	// Act
	err := s.SetDisabled(context.Background(), "nope", true, time.Unix(100, 0))

	// Assert
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}
