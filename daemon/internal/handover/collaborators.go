package handover

import (
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/publish"
	frontendv1 "zettel/proto/frontend/v1"
)

// This file is what the package calls of the other components, each as an interface
// of the methods it calls and no others. cmd/zettel hands it the real ones
// (daemon/AGENTS.md, "The daemon's components and their boundaries").

// Queue is the prompt queue (promptqueue.Queue).
type Queue interface {
	// OnLeaseChanged re-evaluates every hold against the new lease policy.
	OnLeaseChanged(ws ids.WorkspaceID)
}

// TopbarView is the topbar, as its resolver publishes it (topbar.Resolver).
type TopbarView interface {
	// Topic is the workspace's topbar publication.
	Topic(ws ids.WorkspaceID) *publish.Topic[*frontendv1.TopbarView]
}

// FooterView is the footer, as its resolver publishes it (footer.Resolver).
type FooterView interface {
	// Topic is the workspace's footer publication.
	Topic(ws ids.WorkspaceID) *publish.Topic[*frontendv1.FooterView]
}

// RosterView is the roster, as its resolver publishes it (sidebar.Resolver).
type RosterView interface {
	// Topic is the one editor-global roster publication: each value a
	// whole RosterPush, EVERY STREAM SET, and a stream unchanged since the
	// value before carrying that value's own message, so a subscriber tells
	// what changed by pointer.
	Topic() *publish.Topic[*frontendv1.RosterPush]
}
