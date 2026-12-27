package runtimemetrics

import (
	"github.com/prometheus/client_golang/prometheus"

	"zettel/daemon/internal/readyworktrees"
)

// ReadyWorktreesName counts what happened to the ready worktrees, by event
// (readyworktrees.Events): the workspaces that took one, found none or could
// not have one, and the ones made, refreshed and removed.
const ReadyWorktreesName = "zettel_ready_worktrees_total"

// readyWorktreeTelemetry holds the ready worktrees' counter, every event's child
// resolved once so a count is one atomic add.
type readyWorktreeTelemetry struct {
	events  *prometheus.CounterVec
	byEvent closedVocab[readyworktrees.Event, prometheus.Counter]
}

func newReadyWorktreeTelemetry() readyWorktreeTelemetry {
	t := readyWorktreeTelemetry{events: prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: ReadyWorktreesName, Help: "Events of the worktrees kept ready for new workspaces, by event.",
	}, []string{"event"})}
	t.byEvent = newClosedVocab(ReadyWorktreesName, readyworktrees.Events, func(e readyworktrees.Event) prometheus.Counter {
		return t.events.WithLabelValues(string(e))
	})
	return t
}

// CountReadyWorktree implements readyworktrees.Metrics. The off surface records
// nothing.
func (s *Surface) CountReadyWorktree(event readyworktrees.Event) {
	if s == nil {
		return
	}
	s.readyWorktrees.byEvent.of(event).Inc()
}
