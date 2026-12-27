package wsm

import (
	"context"
	"errors"
	"testing"
)

func TestFooterPanel(t *testing.T) {
	tests := []struct {
		name string
		sets []FooterPanel
		want FooterPanel
	}{
		{name: "never told by default", want: FooterPanelNeverTold},
		{name: "closed is a choice told", sets: []FooterPanel{FooterPanelClosed}, want: FooterPanelClosed},
		{name: "an open panel is recorded", sets: []FooterPanel{FooterPanelShells}, want: FooterPanelShells},
		{name: "a later choice replaces an earlier one", sets: []FooterPanel{FooterPanelShells, FooterPanelClosed}, want: FooterPanelClosed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			ws := testWorkspace(t, s)
			ctx := context.Background()

			// Act
			for _, set := range tt.sets {
				if err := s.SetFooterPanel(ctx, ws.ID, set); err != nil {
					t.Fatalf("SetFooterPanel: %v", err)
				}
			}
			got, err := s.FooterPanel(ctx, ws.ID)

			// Assert
			if err != nil || got != tt.want {
				t.Fatalf("FooterPanel = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestFooterPanelRefusals(t *testing.T) {
	t.Run("a choice no page can tell is refused, logged and leaves the choice", func(t *testing.T) {
		// Arrange
		s, log := testStore(t)
		ws := testWorkspace(t, s)
		ctx := context.Background()
		if err := s.SetFooterPanel(ctx, ws.ID, FooterPanelAgents); err != nil {
			t.Fatal(err)
		}

		// Act
		err := s.SetFooterPanel(ctx, ws.ID, FooterPanelNeverTold)

		// Assert
		if err == nil {
			t.Fatal("a choice no page can tell was recorded")
		}
		if got, _ := s.FooterPanel(ctx, ws.ID); got != FooterPanelAgents {
			t.Fatalf("choice = %q, want it left at agents", got)
		}
		var logged bool
		for _, r := range log.Records() {
			logged = logged || (r.Level == "error" && r.Operation == "daemon.wsm.set_footer_panel")
		}
		if !logged {
			t.Fatalf("no ERROR record; got %+v", log.Records())
		}
	})
	t.Run("an unknown workspace is not found", func(t *testing.T) {
		s, _ := testStore(t)
		if _, err := s.FooterPanel(context.Background(), "nope"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("read err = %v, want ErrNotFound", err)
		}
		if err := s.SetFooterPanel(context.Background(), "nope", FooterPanelClosed); err == nil {
			t.Fatal("set on an unknown workspace succeeded")
		}
	})
}
