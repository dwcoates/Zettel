package sidebar

import (
	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/mergestepword"
	"zettel/daemon/internal/resolve/ladder"
)

// mergeDrawn is everything the roster draws of a workspace's merge facts
// (mergefacts.MergeFacts), and all of them it keeps: the merge orchestrator
// restates every waiting merge's facts on each change of its queue, and most
// of what they say (the place in line, the commits replayed, the attempt) is
// the footer's to draw. A statement whose mergeDrawn equals the one kept moves
// nothing and renders nothing (SetMerge).
//
// NO HAND-KEPT LIST SAYS WHICH FACTS COUNT: the roster holds no other copy of
// them, so a row that draws a new one cannot be written without adding it
// here, where Go's own equality compares it.
type mergeDrawn struct {
	// standing is the state of a merge in flight (mergefacts.MergeFacts.State on
	// the ladder's merging rung), empty while none is.
	standing string
	// word is the word of the merge's step in its queue's space, zero for a
	// step no merge in Zettel's queue stands on, which unworded then names.
	word     mergestepword.QueueWord
	unworded mergefacts.MergeStep
	// untold is whether the facts named no step, which keeps a label already
	// given (noteQueueLabels).
	untold bool
}

// mergeDrawnOf is what the roster draws of FACTS. A merge admitted before its
// first step's facts reached the roster stands on no step yet, and is drawn as
// the step every admitted merge takes first.
func mergeDrawnOf(facts mergefacts.MergeFacts) mergeDrawn {
	var out mergeDrawn
	if ladder.MergeClaim(facts.State) == ladder.Merging {
		out.standing = facts.State
	}
	step := facts.Step
	out.untold = step == ""
	if step == "" {
		step = mergefacts.StepRebasing
	}
	if word, ok := mergestepword.QueueWordFor(step); ok {
		out.word = word
	} else {
		out.unworded = step
	}
	return out
}

// inFlight reports whether the workspace's own merge is in flight.
func (m mergeDrawn) inFlight() bool { return m.standing != "" }

// queueWord is the merge's word at active work on its queue. A step a merge on
// Zettel's queue never stands on is a bug, and panics (mergestepword).
func (m mergeDrawn) queueWord() mergestepword.QueueWord {
	if m.unworded != "" {
		return mergestepword.QueueWordOf(m.unworded)
	}
	return m.word
}
