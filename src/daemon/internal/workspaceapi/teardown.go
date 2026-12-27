package workspaceapi

import (
	"context"
)

// Teardown is the SLOW HALF of a kill: the session's death. It runs after the
// fast half (BeginKill) has refused nothing, so a caller can answer its client
// between the two and run this detached.
type Teardown func(ctx context.Context) error
