package topbar

import (
	"zettel/logging/logsite"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/viewbind"
)

// logOf answers the workspace's logger: its own sink's, or the global sink
// naming the workspace for one that is not bound. Every change settles the
// workspace's binding before it is applied (boundLocked), so this reads the
// accumulation alone.
//
// IT DOES NOT CRASH THE DAEMON (owner's ruling, 2026-11-21) for a workspace the
// registry could not answer. A panic here ran on whatever goroutine sent the
// frame and took every workspace down: the boot's revival of a queued prompt
// for a workspace whose directory was gone raised its recorded cold gate here,
// and the daemon crash-looped 32 times. The ERROR record is the violation's
// loud surface (viewbind.Binder.Settle); the frame is logged on the global
// sink, tagged with the workspace.
func (r *resolver) logOf(ws ids.WorkspaceID, s *wsState) dlog.Logger {
	return s.bound.Logger(r.log, ws)
}

// newBinder is how the topbar settles a workspace it was never bound to.
func (r *resolver) newBinder() viewbind.Binder {
	return viewbind.Binder{
		Lock: &r.mu, Surfaces: r.log, Registry: r.opts.workspaceDir,
		Operation: "daemon.topbar.bind",
		Bound:     logsite.Msg("the topbar resolved an unbound workspace through the registry"),
		Violation: viewbind.Violation{
			Operation: "daemon.topbar.unbound_workspace",
			Message:   logsite.Msg("a topbar record arrived for a workspace whose directory was never bound"),
			Invariant: "topbar resolver frame for a workspace with no bound directory",
		},
	}
}

// boundLocked is stateLocked for a workspace that is about to be changed or
// logged for: one met for the first time is bound through the registry first.
//
// IT RELEASES r.mu WHILE THE REGISTRY IS READ and holds it again when it
// returns (viewbind.Binder.Settle), so a caller reads nothing under the lock
// before it that it relies on after.
func (r *resolver) boundLocked(ws ids.WorkspaceID) *wsState {
	if s := r.stateLocked(ws); s.bound.Log != nil {
		return s
	}
	var s *wsState
	r.binder.Settle(ws, func() *viewbind.Binding {
		s = r.stateLocked(ws)
		return &s.bound
	})
	return s
}

// takenLocked answers the accumulation a change to WS from ORIGIN is applied to,
// bound (boundLocked, which releases r.mu to bind one), or false when ORIGIN may
// no longer change a released workspace.
func (r *resolver) takenLocked(ws ids.WorkspaceID, origin viewbind.Origin) (*wsState, bool) {
	if r.released.Refuses(ws, origin) {
		return nil, false
	}
	s := r.boundLocked(ws)
	// Asked again: the workspace may have been released while it was bound.
	return s, !r.released.Refuses(ws, origin)
}

// workspaceLog answers the workspace's logger without mutating anything, for the
// records written outside a mutation, with the lock free: each is written as it
// is made.
func (r *resolver) workspaceLog(ws ids.WorkspaceID) dlog.Logger {
	r.mu.Lock()
	defer r.mu.Unlock()
	return dlog.Direct(r.logOf(ws, r.boundLocked(ws)))
}
