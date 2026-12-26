package noticestate

import (
	"zettel/daemon/internal/ids"
)

// UntoldWorkspaceNotice is a subscriber's latest notice about one followed
// workspace that may not have been told yet.
type UntoldWorkspaceNotice struct {
	// Subscriber is the workspace whose agent the notice is for.
	Subscriber ids.WorkspaceID
	// Followed is the workspace the notice is about.
	Followed ids.WorkspaceID
	// Turn is the turn the notice was submitted as; empty when its submission
	// failed and nothing was submitted.
	Turn ids.TurnID
	// Sentences states every change the notice says, oldest first.
	Sentences []string
}
