package promptstate

import (
	learnv1 "zettel/proto/learn/v1"
)

// ThreadAsk is where a thread prompt's question was asked from, decided when it
// is sent. It rides the submission and the held prompt (threadsDDL), so it
// survives every hold, re-hold and restart before delivery.
type ThreadAsk struct {
	// Parent is where the question came from.
	Parent *learnv1.NodeParent
}

// GetParentNodeID answers the node the question was asked of, "" for a thread
// start or a nil ask.
func (a *ThreadAsk) GetParentNodeID() string {
	if a == nil {
		return ""
	}
	return a.Parent.GetNode().GetNode().GetId()
}

// ThreadQuestion is a thread turn's question as learn will record it: the
// words the user typed, and where they asked them from. It rides the turn row
// (threadsDDL) from delivery until the answer is known.
type ThreadQuestion struct {
	// Text is the question as the user typed it, without the quoted material
	// the daemon adds for the model.
	Text string
	// Parent is where the question came from.
	Parent *learnv1.NodeParent
}
