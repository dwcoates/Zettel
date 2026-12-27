package revision

import (
	"context"

	shimv1 "zettel/proto/shim/v1"
)

// This file is what the package calls of the other components, each as an interface
// of the methods it calls and no others. cmd/zettel hands it the real ones
// (src/daemon/AGENTS.md, "The daemon's components and their boundaries").

// Shim is a live shim, as a revision asks it.
type Shim interface {
	// ReviseResponse rewrites one settled response on an ephemeral fork of the
	// conversation; the revised prose arrives as the response_revision page
	// line on the main agent's stream. It returns once the revision is written
	// or refused, and cancelling ctx abandons it with nothing written.
	ReviseResponse(ctx context.Context, req *shimv1.ReviseResponseRequest) (*shimv1.ReviseResponseResponse, error)
}
