package runtimemetrics

import (
	"testing"

	"zettel/daemon/internal/sidebarapi"
	"zettel/daemon/internal/state/onscreenstate"
	"zettel/daemon/internal/state/visibilitystate"
)

func TestVisibilityCountsAreServedByVisibilityAndReason(t *testing.T) {
	// Arrange
	s, _ := openSurface(t)
	counts := map[visibilitystate.VisibilityReason]int{}
	for _, r := range visibilitystate.VisibilityReasonsAll {
		counts[r] = 0
	}
	counts[visibilitystate.ReasonSelected] = 1
	counts[visibilitystate.ReasonUncovered] = 42
	counts[visibilitystate.ReasonCoveredWorking] = 3
	counts[visibilitystate.ReasonCovered] = 1500

	// Act
	s.SetVisibilityCounts(counts)
	body := scrape(t, s)

	// Assert
	mustContain(t, body,
		`zettel_workspaces_visible{reason="selected",visibility="selected"} 1`,
		`zettel_workspaces_visible{reason="uncovered",visibility="unselected_visible"} 42`,
		`zettel_workspaces_visible{reason="covered_working",visibility="unselected_visible"} 3`,
		`zettel_workspaces_visible{reason="covered",visibility="not_visible"} 1500`,
		`zettel_workspaces_visible{reason="parent_of_visible",visibility="unselected_visible"} 0`,
	)
}

func TestEveryVisibilityReasonIsServedFromZero(t *testing.T) {
	// Arrange
	s, _ := openSurface(t)

	// Act
	body := scrape(t, s)

	// Assert
	for _, r := range visibilitystate.VisibilityReasonsAll {
		mustContain(t, body, `zettel_workspaces_visible{reason="`+r.String()+`",visibility="`+r.Visibility().String()+`"} 0`)
	}
}

func TestAVisibilityChangeIsCountedByFromToAndReason(t *testing.T) {
	// Arrange
	s, _ := openSurface(t)

	// Act
	s.CountVisibilityChange(onscreenstate.NotVisible, onscreenstate.UnselectedVisible, visibilitystate.ReasonCoveredUnviewed)
	s.CountVisibilityChange(onscreenstate.NotVisible, onscreenstate.UnselectedVisible, visibilitystate.ReasonCoveredUnviewed)
	s.CountVisibilityChange(onscreenstate.UnselectedVisible, onscreenstate.NotVisible, visibilitystate.ReasonCovered)
	body := scrape(t, s)

	// Assert
	mustContain(t, body,
		`zettel_visibility_changes_total{from="not_visible",reason="covered_unviewed",to="unselected_visible"} 2`,
		`zettel_visibility_changes_total{from="unselected_visible",reason="covered",to="not_visible"} 1`,
	)
}

func TestAResultReadIsCountedByWhatReadIt(t *testing.T) {
	// Arrange
	s, _ := openSurface(t)

	// Act
	s.CountResultRead(sidebarapi.ReadByInteraction)
	s.CountResultRead(sidebarapi.ReadByInteraction)
	body := scrape(t, s)

	// Assert
	mustContain(t, body, `zettel_workspace_results_read_total{by="interaction"} 2`)
}

func TestUndeclaredVisibilityLabelsPanic(t *testing.T) {
	tests := []struct {
		name string
		act  func(s *Surface)
	}{
		{name: "a reason outside the vocabulary", act: func(s *Surface) {
			s.SetVisibilityCounts(map[visibilitystate.VisibilityReason]int{visibilitystate.VisibilityReason(99): 1})
		}},
		{name: "a reader outside the vocabulary", act: func(s *Surface) { s.CountResultRead("someone") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := openSurface(t)
			defer func() {
				// Assert
				if recover() == nil {
					t.Fatal("an undeclared label value did not panic")
				}
			}()

			// Act
			tt.act(s)
		})
	}
}

func TestTheOffSurfaceRecordsNoVisibility(t *testing.T) {
	// Arrange
	var s *Surface

	// Act and Assert: none of these panics on the off surface.
	s.SetVisibilityCounts(map[visibilitystate.VisibilityReason]int{visibilitystate.ReasonSelected: 1})
	s.CountVisibilityChange(onscreenstate.NotVisible, onscreenstate.Selected, visibilitystate.ReasonSelected)
	s.CountResultRead(sidebarapi.ReadByInteraction)
}
