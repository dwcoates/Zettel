package runtimemetrics

import (
	"context"
	"fmt"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/restarttiming"
	"zettel/daemon/internal/state/workspacestate"

	zettelv1 "zettel/proto/zettel/v1"
)

// ValidateReportedLatency checks one latency a client reported, answering
// the kind it names. Every error wraps ErrInvalidLatency.
func ValidateReportedLatency(l *zettelv1.ReportedLatency) (LatencyKind, error) {
	return validateReported(l)
}

// ValidateEditorLatency checks one editor-wide latency Emacs reported,
// answering the kind it names. Every error wraps ErrInvalidLatency.
func ValidateEditorLatency(l *zettelv1.ReportedEditorLatency) (LatencyKind, error) {
	return validateEditor(l)
}

// editorMilestones maps each reported editor startup milestone to its phase.
var editorMilestones = map[zettelv1.EditorStartupMilestone]restarttiming.EditorMilestone{
	zettelv1.EditorStartupMilestone_EDITOR_STARTUP_MILESTONE_INIT:          restarttiming.EditorInit,
	zettelv1.EditorStartupMilestone_EDITOR_STARTUP_MILESTONE_DAEMON_LINKED: restarttiming.EditorDaemonLinked,
	zettelv1.EditorStartupMilestone_EDITOR_STARTUP_MILESTONE_FIRST_TAB:     restarttiming.EditorFirstTab,
	zettelv1.EditorStartupMilestone_EDITOR_STARTUP_MILESTONE_ALL_TABS:      restarttiming.EditorAllTabs,
	zettelv1.EditorStartupMilestone_EDITOR_STARTUP_MILESTONE_EMACS_STARTED: restarttiming.EditorEmacsStarted,
	zettelv1.EditorStartupMilestone_EDITOR_STARTUP_MILESTONE_CONFIGURED:    restarttiming.EditorConfigured,
	zettelv1.EditorStartupMilestone_EDITOR_STARTUP_MILESTONE_ZETTEL_LOADED: restarttiming.EditorZettelLoaded,
	zettelv1.EditorStartupMilestone_EDITOR_STARTUP_MILESTONE_FIRST_PAGE:    restarttiming.EditorFirstPage,
}

// ValidateEditorStartup checks one reported editor startup milestone and
// answers the restart observation it records: a known milestone, a daemon arm
// set, and a finite, non-negative time since the editor's process start.
func ValidateEditorStartup(m *zettelv1.ReportedEditorStartup) (restarttiming.Observation, error) {
	milestone, ok := editorMilestones[m.GetMilestone()]
	if !ok {
		return restarttiming.Observation{}, fmt.Errorf("%w: milestone %v is not an editor startup milestone", ErrInvalidLatency, m.GetMilestone())
	}
	var daemon restarttiming.EditorDaemon
	switch m.GetDaemon().(type) {
	case *zettelv1.ReportedEditorStartup_Spawned:
		daemon = restarttiming.EditorSpawned
	case *zettelv1.ReportedEditorStartup_Running:
		daemon = restarttiming.EditorRunning
	default:
		return restarttiming.Observation{}, fmt.Errorf("%w: milestone %s names no way the editor came to a daemon", ErrInvalidLatency, milestone)
	}
	s := m.GetSecondsSinceProcessStart()
	if !validSeconds(s) {
		return restarttiming.Observation{}, fmt.Errorf("%w: milestone %s came %v seconds after the process start", ErrInvalidLatency, milestone, s)
	}
	return restarttiming.OfEditorStart(milestone, daemon, time.Duration(s*float64(time.Second))), nil
}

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
