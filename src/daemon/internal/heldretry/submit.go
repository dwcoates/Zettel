package heldretry

import (
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/workspacestate"
	conversationv1 "zettel/proto/conversation/v1"
	zettelv1 "zettel/proto/zettel/v1"
)

// Prompt is one held prompt as its submission is tried again.
type Prompt struct {
	// Workspace is the workspace it was sent to.
	Workspace workspacestate.Workspace
	// Key is the idempotency key of its first try.
	Key string
	// Said is what the person said, without what it referred to.
	Said *conversationv1.UserSaid
	// Origin is its send site.
	Origin conversationv1.PromptOrigin
	// Delivery is how it asked to be delivered.
	Delivery promptstate.Delivery
	// Reference is what it referred to when it was sent; nil when the entry
	// names nothing.
	Reference *zettelv1.HostWorkspaceNextPromptReference
}
