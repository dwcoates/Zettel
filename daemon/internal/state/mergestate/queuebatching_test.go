package mergestate

import (
	"fmt"
	"slices"
	"testing"

	"zettel/daemon/internal/ids"
)

func TestNoteRebasedForgetsTheOldestNothingWasLeftOutFor(t *testing.T) {
	// Arrange: the two oldest brought commits other branches left out, one of them in
	// a rebase still under way.
	m := QueueBatching{Bases: map[ids.WorkspaceID]BatchBase{
		"x": {LeftOut: []LeftOut{{Of: "head-0"}}},
		"y": {Plan: &RebasePlan{LeftOut: []LeftOut{{Of: "head-1"}}}},
	}}
	for i := range rebasedKept {
		m.NoteRebased(ids.WorkspaceID(fmt.Sprint("ws-", i)), fmt.Sprint("head-", i), "now")
	}

	// Act
	m.NoteRebased("ws-new", "head-new", "now")

	// Assert
	var kept []ids.WorkspaceID
	for _, b := range m.Rebased {
		kept = append(kept, b.Workspace)
	}
	if len(kept) != rebasedKept || !slices.Equal(kept[:3], []ids.WorkspaceID{"ws-0", "ws-1", "ws-3"}) || kept[len(kept)-1] != "ws-new" {
		t.Fatalf("kept %v, want all but ws-2, the oldest nothing was left out for", kept)
	}
}

func TestHoldMediatorOwesTheCloseOfTheOneMade(t *testing.T) {
	making := &MediatorMaking{Name: "fixes"}
	tests := []struct {
		name       string
		mediator   ids.WorkspaceID
		want       []ids.WorkspaceID
		wantMaking *MediatorMaking
	}{
		{name: "one made", mediator: "ws-new", want: []ids.WorkspaceID{"ws-old", "ws-new"}},
		{name: "none made, as for a batch of one", want: []ids.WorkspaceID{"ws-old"}, wantMaking: making},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			mode := QueueBatching{Mediators: []ids.WorkspaceID{"ws-old"}, Making: making}

			// Act
			mode.HoldMediator(tt.mediator)

			// Assert
			if !slices.Equal(mode.Mediators, tt.want) || mode.Making != tt.wantMaking {
				t.Fatalf("mediators %v, making %+v; want %v and %+v", mode.Mediators, mode.Making, tt.want, tt.wantMaking)
			}
		})
	}
}
