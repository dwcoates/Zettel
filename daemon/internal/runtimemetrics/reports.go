package runtimemetrics

import (
	"context"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/workspacestate"
)

// Enabled reports whether the surface records anything.
func (s *Surface) Enabled() bool { return s != nil }

// ObserveLatency records one latency a client reported for ws, already
// validated. The off surface records nothing.
func (s *Surface) ObserveLatency(ws ids.WorkspaceID, kind LatencyKind, seconds float64) {
	if s == nil {
		return
	}
	s.latencies.observe(ws, kind, seconds)
}

// ObserveEditorLatency records one editor-wide latency, already validated,
// under the empty workspace: it belongs to the editor, not to any workspace,
// so no workspace's close forgets it. The off surface records nothing.
func (s *Surface) ObserveEditorLatency(kind LatencyKind, seconds float64) {
	if s == nil {
		return
	}
	s.latencies.observe("", kind, seconds)
}

// ForgetWorkspace deletes every series of ws: it left the registry.
func (s *Surface) ForgetWorkspace(ws ids.WorkspaceID) {
	if s == nil {
		return
	}
	s.latencies.forget(ws)
	s.spend.forget(ws)
	s.restarts.forget(ws)
	if err := s.counted.forget(ws); err != nil {
		s.log.Error(Operation, "a forgotten workspace's count marks were not removed", dlog.Context{"workspace_id": string(ws), "error": err.Error()})
	}
}

// ForgetStore is the state client's writes that take workspaces out of the
// registry.
type ForgetStore interface {
	Forget(ctx context.Context, id ids.WorkspaceID) (workspacestate.ForgetReport, error)
	RetireRepository(ctx context.Context, id ids.RepoID) (workspacestate.RetireReport, error)
	ForgetRepository(ctx context.Context, id ids.RepoID) (workspacestate.RetireReport, error)
}

// ObserveForgets answers the writes that take workspaces out of the registry,
// each made through db and then deleting the series of every workspace that
// went. No other write takes one out, and the composition puts these in front
// of the one client the daemon hands its components (wsm.Beneath), so a
// forgotten workspace's series cannot outlive it. The off surface keeps no
// series, and deletes none.
func (s *Surface) ObserveForgets(db ForgetStore) *ForgetObserver {
	return &ForgetObserver{db: db, surface: s}
}

// ForgetObserver is a ForgetStore that deletes series (ObserveForgets).
type ForgetObserver struct {
	db      ForgetStore
	surface *Surface
}

// Forget implements ForgetStore.
func (d *ForgetObserver) Forget(ctx context.Context, id ids.WorkspaceID) (workspacestate.ForgetReport, error) {
	report, err := d.db.Forget(ctx, id)
	if err == nil {
		d.surface.ForgetWorkspace(id)
	}
	return report, err
}

// RetireRepository implements ForgetStore: every workspace that went with the
// repository loses its series.
func (d *ForgetObserver) RetireRepository(ctx context.Context, id ids.RepoID) (workspacestate.RetireReport, error) {
	return d.forgetRepository(d.db.RetireRepository(ctx, id))
}

// ForgetRepository implements ForgetStore, as RetireRepository does.
func (d *ForgetObserver) ForgetRepository(ctx context.Context, id ids.RepoID) (workspacestate.RetireReport, error) {
	return d.forgetRepository(d.db.ForgetRepository(ctx, id))
}

// forgetRepository deletes the series of every workspace a repository
// deletion removed; a deletion that failed removed nothing.
func (d *ForgetObserver) forgetRepository(report workspacestate.RetireReport, err error) (workspacestate.RetireReport, error) {
	if err == nil {
		for _, ws := range report.Workspaces {
			d.surface.ForgetWorkspace(ws)
		}
	}
	return report, err
}
