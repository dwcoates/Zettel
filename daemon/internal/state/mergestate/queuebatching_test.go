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
