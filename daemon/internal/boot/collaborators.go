package boot

import (
	"context"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/state/promptstate"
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

// Queue is what the boot calls of the prompt queue (promptqueue.Queue).
type Queue interface {
	// ReleaseReconnectHolds is told that a session has come up on the
	// workspace, however it came up (a start, a retried vendor start, a
	// relaunch's resume, a cold-gate re-open): it un-stamps every reconnect
	// hold and delivers the next entry down the ordinary path.
	//
	// It is also told that the workspace's cold gate was raised or is gone,
	// which is how the tray follows the gate: nothing is delivered into a
	// session that does not serve.
	ReleaseReconnectHolds(ws ids.WorkspaceID)
	// CloseOrphans closes, in one transaction, every turn of the workspace
	// that has no terminal, as orphaned, and draws each one's ending in the
	// feed. It is THE DOOR for a boot's and a teardown's close (turnclose.go):
	// no other production code closes a turn row.
	CloseOrphans(ctx context.Context, ws ids.WorkspaceID, at time.Time, cut promptstate.OrphanCut) (promptstate.OrphanReport, error)
	// OnLeaseChanged re-evaluates every hold against the new lease policy.
	OnLeaseChanged(ws ids.WorkspaceID)
	// RestoreHolds reloads every standing hold at boot, ALL-OR-NOTHING: a
	// corrupt row fails the restore and nothing is loaded.
	RestoreHolds(ctx context.Context) error
	// DriveArrivalWaits drives every stored arrival wait at boot, once the
	// holds are restored and the adopted sessions released: each prompt
	// delivered on arrival that waited across the restart is delivered, or
	// waits again under what keeps it, and a workspace with no shim is
	// revived for it (arrival.go). An unreadable wait drives none.
	DriveArrivalWaits(ctx context.Context) error
}
