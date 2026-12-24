package runtimemetrics

import (
	"github.com/prometheus/client_golang/prometheus"

	"zettel/daemon/internal/workspacesteps"
)

// WorkspaceStepName is how long each step of a workspace's create or open took,
// one observation per step the operation entered and one for its total, which
// is the sum of them (internal/workspacesteps).
const WorkspaceStepName = "zettel_workspace_step_seconds"

// workspaceStepBuckets are fine up to a second and a half, so the goals are
// edges with neighbors on both sides (a create in 0.5s, an open in 1s at p95,
// 2026-12-23), then coarse up to a held create's wait.
var workspaceStepBuckets = []float64{0.01, 0.025, 0.05, 0.1, 0.15, 0.2, 0.3, 0.4, 0.5, 0.6, 0.75, 0.9, 1, 1.25, 1.5, 2, 3, 4, 5, 8, 13, 30, 60, 300}

func newWorkspaceSteps() *prometheus.HistogramVec {
	return prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: WorkspaceStepName, Help: "How long each step of a workspace's create or open took, and the total they add up to.", Buckets: workspaceStepBuckets,
	}, []string{"operation", "step", "outcome", "naming", "worktree", "held"})
}

// ObserveWorkspaceSteps implements workspacesteps.Recorder. The off surface
// records nothing.
func (s *Surface) ObserveWorkspaceSteps(t workspacesteps.Timing) {
	if s == nil {
		return
	}
	observe := func(step workspacesteps.Step, seconds float64) {
		s.workspaceSteps.WithLabelValues(string(t.Operation), string(step), string(t.Outcome), string(t.Naming), string(t.Worktree), string(t.Hold)).Observe(seconds)
	}
	for _, taken := range t.Steps {
		observe(taken.Step, taken.Took.Seconds())
	}
	observe(workspacesteps.Total, t.Total.Seconds())
}
