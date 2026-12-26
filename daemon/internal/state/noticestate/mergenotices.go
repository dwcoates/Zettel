package noticestate

import (
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
)

// UntoldMergeNotice is a subscriber's latest notice of one queue that may not
// have been told yet.
type UntoldMergeNotice struct {
	// Subscriber is the workspace whose agent the notice is for.
	Subscriber ids.WorkspaceID
	// Repo is the queue the notice is about, by its queue key.
	Repo mergestate.RepoKey
	// Turn is the turn the notice was submitted as; empty when its submission
	// failed and nothing was submitted.
	Turn ids.TurnID
	// Sentences states every change the notice says, oldest first.
	Sentences []string
}
