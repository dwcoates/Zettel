package boot

import (
	"context"

	"zettel/daemon/internal/lastdaemon"
)

// This file is what the package calls of the other components, each as an interface
// of the methods it calls and no others. cmd/zettel hands it the real ones
// (daemon/AGENTS.md, "The daemon's components and their boundaries").

// MergeQueue is the merge queue of every repository (merge.Orchestrator).
type MergeQueue interface {
	// Recover RESUMES every in-flight merge at boot from its progress record
	// (the step it stood on, under the same lease and in the same bubble),
	// runs again from the queue an admitted merge that never took a step,
	// re-arms every request still waiting for its turn to end, and re-enqueues
	// every merge that was queued but not started, in the order it was
	// waiting in. It never silently abandons one. It touches every merge the
	// store holds, so it takes the proof that no other daemon runs one, and
	// refuses the zero proof.
	Recover(ctx context.Context, last lastdaemon.Last) error
	// PublishRosterQueues states every repository's merge queue to the
	// roster, as the store holds it, and the merges off their queues,
	// recovering and admitting nothing. A JOINING daemon calls it before it
	// adopts any workspace, so a row it adopts is never projected without its
	// merge (a queued merge drawn `done` until the takeover settled, then
	// `merge_queued` again, at the 2026-11-23 15:35 handover).
	PublishRosterQueues(ctx context.Context) error
}
