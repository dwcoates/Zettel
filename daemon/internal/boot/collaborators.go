package boot

import (
	"context"
	"time"

	"zettel/daemon/internal/deployapi"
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

// Rollout is what the boot calls of the rollout (rollout.Controller).
type Rollout interface {
	// Join is the JOINING daemon's half: read the intent manifest, reconcile it
	// against the kernel locks, arm the rendezvous, and adopt every headless
	// workspace at once. A daemon that is not joining finds no manifest and
	// says so at DEBUG.
	Join(ctx context.Context) error
	// Reconcile reads the intent manifest against the kernel locks actually
	// held and answers one disposition PER SESSION. PRESERVED, ROLLED, DIED
	// and UNKNOWN are never collapsed and never counted.
	//
	// survivors.Adopted is the SESSIONS whose surviving shim this boot adopted
	// — never an inert survivor. A shim takes the workspace lock at StartSession and not
	// at process start (agent-shim/claude/shim/src/engine/session.ts, "it lands
	// HERE rather than at process start because an inert shim owns no
	// conversation"), so a live shim whose lock reads FREE carries NO SESSION:
	// there is no process whose survival could be judged, exactly as for a
	// manifest entry that reads IntentNoSession. The boot passes only the
	// lock-held survivors, and passing an inert one would raise a fault over a
	// workspace that never had a session to lose.
	//
	// AN ADOPTED SESSION NEVER RECORDS bounce_unknown: its adoption accounts
	// for it (PRESERVED), with a manifest or without one.
	//
	// With NO MANIFEST — a crash or a force-kill, where the outgoing daemon
	// never stood down — each session in survivors.Unadopted (the lock says it
	// may survive, and this boot did not adopt it) is one whose bounce nobody
	// accounted for, and BOUNCE ACCOUNTABILITY says which sessions were left
	// unaccounted is surfaced per workspace rather than passed over, so each
	// gets an OPEN bounce_unknown fault.
	Reconcile(ctx context.Context, survivors deployapi.Survivors) ([]deployapi.Disposition, error)
	// TakeUpCarries is a FRESH boot's half of a carried move: every carry the
	// outgoing daemon named in the reconciled manifest wrote is read and
	// retired, and each adopted workspace's is taken up -- the queue memory
	// installed and a carried cold gate raised again -- BEFORE the boot
	// releases the outgoing daemon's holds, whose drain runs the carried
	// memory ahead of the held prompts. A carry that cannot be listed or read
	// fails the boot: the daemon would not know what the queue held. A part
	// that cannot be installed is ERROR and the boot goes on, as a successor's
	// adoption drains the held prompts without it.
	TakeUpCarries(ctx context.Context, adopted []ids.WorkspaceID) error
	// FinishCarries runs, once the boot has released the outgoing daemon's
	// holds, what each taken-up carry leaves for after the drain: the held
	// prompts' verdicts re-judged and the carried shim replacements asked for.
	FinishCarries(ctx context.Context)
}

// ShimClient is an adopted shim's connection. The sequence reads which process
// it is and hands it on.
type ShimClient interface {
	// PID is the supervised process's pid.
	PID() int
}

// Supervisor adopts the shims that outlived the last daemon.
type Supervisor interface {
	// Adopt dials a shim that is already running — a crash boot's surviving
	// process, or a handover's transferred one — and supervises it without
	// spawning. In-flight work survives; a surviving shim is never
	// killed-and-restarted. The workspace dir is required because every
	// record an adopted client writes is workspace-bound (a global write would
	// be the invariant violation) and because the adopted-death witness is
	// keyed on the workspace's kernel lock.
	Adopt(ctx context.Context, ws ids.WorkspaceID, workspaceDir string, udsPath string) (ShimClient, error)
}
