package workspacestate

import (
	"fmt"

	"zettel/daemon/internal/ids"
)

// UnknownAnnouncedLinkError is a link set announcing a url the workspace does
// not hold. It is the store answering what was asked, never a failure.
type UnknownAnnouncedLinkError struct {
	// URL is the announced url as the caller named it.
	URL string
}

func (e *UnknownAnnouncedLinkError) Error() string {
	return fmt.Sprintf("wsm: the workspace holds no link %q to announce", e.URL)
}

// FinishProgress is how far a workspace's finish stage has run.
type FinishProgress struct {
	// HookIndex is the hook the stage stands at: every hook before it
	// succeeded.
	HookIndex int
	// Turn is the turn the prompt hook at HookIndex runs as, empty when that
	// hook is a script or its prompt was not yet submitted.
	Turn ids.TurnID
}
