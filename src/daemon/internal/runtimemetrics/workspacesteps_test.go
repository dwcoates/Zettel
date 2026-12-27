package runtimemetrics

import (
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/workspacesteps"
)

func TestAWorkspacesStepsAreServedWithTheirTotal(t *testing.T) {
	// Arrange.
	s, _ := openSurface(t)

	// Act.
	s.ObserveWorkspaceSteps(workspacesteps.Timing{
		Operation: workspacesteps.Create, Outcome: workspacesteps.OK, Naming: workspacesteps.NamedByModel,
		Worktree: workspacesteps.WorktreeMade, Hold: workspacesteps.NotHeld,
		Steps: []workspacesteps.Taken{{Step: workspacesteps.Other, Took: 0}, {Step: workspacesteps.Naming, Took: 1250 * time.Millisecond}},
		Total: 1250 * time.Millisecond,
	})
	body := scrape(t, s)

	// Assert.
	mustContain(t, body,
		`zettel_workspace_step_seconds_sum{held="none",naming="model",operation="create",outcome="ok",step="naming",worktree="made"} 1.25`,
		`zettel_workspace_step_seconds_count{held="none",naming="model",operation="create",outcome="ok",step="other",worktree="made"} 1`,
		`zettel_workspace_step_seconds_sum{held="none",naming="model",operation="create",outcome="ok",step="total",worktree="made"} 1.25`,
	)
}

// TestTheWorkspaceStepBucketsResolveTheGoals pins that each goal is an edge
// with an edge close on both sides, so a quantile near a goal is read there and
// not interpolated across it.
func TestTheWorkspaceStepBucketsResolveTheGoals(t *testing.T) {
	for _, goal := range []float64{0.5, 1} {
		at := slices.Index(workspaceStepBuckets, goal)
		if at < 1 || at == len(workspaceStepBuckets)-1 {
			t.Fatalf("no bucket edge at %vs with a neighbor on each side: %v", goal, workspaceStepBuckets)
		}
		if below, above := workspaceStepBuckets[at-1], workspaceStepBuckets[at+1]; goal-below > goal/4 || above-goal > goal/4 {
			t.Errorf("the edges beside %vs are %v and %v, want each within a quarter of it", goal, below, above)
		}
	}
}

func TestTheOffSurfaceRecordsNoWorkspaceSteps(t *testing.T) {
	// Arrange.
	var s *Surface

	// Act and assert: the off surface takes the timing and records nothing.
	s.ObserveWorkspaceSteps(workspacesteps.Timing{Operation: workspacesteps.Open, Steps: []workspacesteps.Taken{{Step: workspacesteps.Other}}})
}
