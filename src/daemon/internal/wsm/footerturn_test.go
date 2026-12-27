package wsm

import (
	"context"
	"errors"
	"testing"
)

func TestFooterTurnRecord(t *testing.T) {
	tests := []struct {
		name string
		sets []string
		want string
	}{
		{name: "none was kept by default"},
		{name: "a kept record is answered", sets: []string{`{"turn":"t-1"}`}, want: `{"turn":"t-1"}`},
		{name: "a later record replaces an earlier one", sets: []string{`{"turn":"t-1"}`, `{"turn":"t-2"}`}, want: `{"turn":"t-2"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			ws := testWorkspace(t, s)
			ctx := context.Background()

			// Act
			for _, set := range tt.sets {
				if err := s.SetFooterTurnRecord(ctx, ws.ID, set); err != nil {
					t.Fatalf("SetFooterTurnRecord: %v", err)
				}
			}
			got, err := s.FooterTurnRecord(ctx, ws.ID)

			// Assert
			if err != nil || got != tt.want {
				t.Fatalf("FooterTurnRecord = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestFooterTurnRecordOfAnUnknownWorkspace(t *testing.T) {
	t.Run("a read is not found", func(t *testing.T) {
		// Arrange
		s, _ := testStore(t)

		// Act
		_, err := s.FooterTurnRecord(context.Background(), "nope")

		// Assert
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("read err = %v, want ErrNotFound", err)
		}
	})
	t.Run("a write is not found", func(t *testing.T) {
		// Arrange
		s, _ := testStore(t)

		// Act
		err := s.SetFooterTurnRecord(context.Background(), "nope", `{}`)

		// Assert
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("write err = %v, want ErrNotFound", err)
		}
	})
}
