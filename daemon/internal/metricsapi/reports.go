package metricsapi

import (
	"fmt"
	"time"

	"zettel/daemon/internal/restarttiming"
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
