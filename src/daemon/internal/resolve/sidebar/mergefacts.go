package sidebar

import (
	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/resolve/ladder"
	frontendv1 "zettel/proto/frontend/v1"
	"zettel/shared/ids"
)

// mergeDrawn is everything the roster draws of a workspace's merge facts
// (mergefacts.MergeFacts), and all of them it keeps: the merge orchestrator
// restates every waiting merge's facts on each change of its queue, and most
// of what they say (the place in line, the commits replayed, the attempt) is
// the footer's to draw. A statement that draws the same (same) moves nothing
// and renders nothing (SetMerge).
type mergeDrawn struct {
	// standing is the state of a merge in flight (mergefacts.MergeFacts.State on
	// the ladder's merging rung), empty while none is.
	standing string
	// record is the merge's record, nil while the workspace has none. EVERY
	// STATUS THE ROSTER DRAWS OF A MERGE IS READ FROM IT: a record's revision
	// moves on every change of it.
	record *frontendv1.MergeRecord
}

// mergeDrawnOf is what the roster draws of FACTS.
func mergeDrawnOf(facts mergefacts.MergeFacts) mergeDrawn {
	out := mergeDrawn{record: facts.Record}
	if ladder.MergeClaim(facts.State) == ladder.Merging {
		out.standing = facts.State
	}
	return out
}

// same reports whether M and O draw the same.
func (m mergeDrawn) same(o mergeDrawn) bool {
	return m.standing == o.standing && m.record.GetMerge().GetId() == o.record.GetMerge().GetId() &&
		m.record.GetRevision() == o.record.GetRevision()
}

// inFlight reports whether the workspace's own merge is in flight.
func (m mergeDrawn) inFlight() bool { return m.standing != "" }

// rowRecord is the record workspace WS's row carries: its own merge's, or, for
// a batch, only its mediator's row's (owner ruling, 2026-12-26: a batch's
// status stands on its mediator alone).
func (m mergeDrawn) rowRecord(ws ids.WorkspaceID) *frontendv1.MergeRecord {
	if mediator := m.record.GetMediator().GetRef().GetId(); mediator != "" && mediator != string(ws) {
		return nil
	}
	return m.record
}
