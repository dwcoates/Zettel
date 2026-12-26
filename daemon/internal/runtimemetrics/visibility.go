package runtimemetrics

import (
	"github.com/prometheus/client_golang/prometheus"

	"zettel/daemon/internal/sidebarapi"
	"zettel/daemon/internal/state/onscreenstate"
	"zettel/daemon/internal/state/visibilitystate"
)

// The visibility series: how many workspaces stand in each visibility and
// why, every visibility change, and every last turn result made read
// (sidebar.VisibilityTelemetry). The roster derives each workspace's
// visibility and its reason in one derivation (visibilitystate.VisibilityReasons), so
// the workspaces counted by reason add up to those counted by visibility.
const (
	// WorkspacesVisibleName is how many registry workspaces stand under each
	// visibility and reason now.
	WorkspacesVisibleName = "zettel_workspaces_visible"
	// VisibilityChangesName counts every visibility change the roster
	// derived, by the visibility it left, the one it took, and its reason.
	VisibilityChangesName = "zettel_visibility_changes_total"
	// ResultsReadName counts every last turn result made read, by what read
	// it.
	ResultsReadName = "zettel_workspace_results_read_total"
)

// visibilityTelemetry holds the visibility series. Every reason's gauge and
// every reader's counter is resolved once here, so a render's update is an
// atomic set on a map nothing writes after construction.
type visibilityTelemetry struct {
	visible  *prometheus.GaugeVec
	changes  *prometheus.CounterVec
	read     *prometheus.CounterVec
	byReason closedVocab[visibilitystate.VisibilityReason, prometheus.Gauge]
	byReader closedVocab[sidebarapi.ResultReadBy, prometheus.Counter]
}

func newVisibilityTelemetry() visibilityTelemetry {
	t := visibilityTelemetry{
		visible: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: WorkspacesVisibleName, Help: "Registry workspaces by visibility and the reason the roster derived it.",
		}, []string{"visibility", "reason"}),
		changes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: VisibilityChangesName, Help: "Visibility changes the roster derived, by the visibility left, the one taken, and its reason.",
		}, []string{"from", "to", "reason"}),
		read: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: ResultsReadName, Help: "Last turn results made read, by what read them.",
		}, []string{"by"}),
	}
	t.byReason = newClosedVocab(WorkspacesVisibleName, visibilitystate.VisibilityReasonsAll, func(r visibilitystate.VisibilityReason) prometheus.Gauge {
		return t.visible.WithLabelValues(r.Visibility().String(), r.String())
	})
	t.byReader = newClosedVocab(ResultsReadName, sidebarapi.ResultReadersAll, func(by sidebarapi.ResultReadBy) prometheus.Counter {
		return t.read.WithLabelValues(string(by))
	})
	return t
}

// SetVisibilityCounts implements sidebar.VisibilityTelemetry. The off
// surface records nothing. A reason the vocabulary does not hold is a broken
// invariant and panics.
func (s *Surface) SetVisibilityCounts(counts map[visibilitystate.VisibilityReason]int) {
	if s == nil {
		return
	}
	for r, n := range counts {
		s.visibility.byReason.of(r).Set(float64(n))
	}
}

// CountVisibilityChange implements sidebar.VisibilityTelemetry. The off
// surface records nothing.
func (s *Surface) CountVisibilityChange(from, to onscreenstate.Visibility, reason visibilitystate.VisibilityReason) {
	if s == nil {
		return
	}
	s.visibility.changes.WithLabelValues(from.String(), to.String(), reason.String()).Inc()
}

// CountResultRead implements sidebar.VisibilityTelemetry. The off surface
// records nothing. A reader the vocabulary does not hold is a broken
// invariant and panics.
func (s *Surface) CountResultRead(by sidebarapi.ResultReadBy) {
	if s == nil {
		return
	}
	s.visibility.byReader.of(by).Inc()
}
