package workspace

import (
	"context"
	"testing"
	"time"

	"zettel/daemon/internal/startsteps"
)

// tickingRecorder is a start's recorder whose clock moves one millisecond at
// every read, so every step it was in took some time.
func tickingRecorder() *startsteps.Recorder {
	at := time.Unix(1_000, 0)
	return startsteps.New(at, func() time.Time {
		at = at.Add(time.Millisecond)
		return at
	})
}

// entered is how often each of the start's named steps was entered.
func entered(steps map[string]startsteps.Step) map[string]int {
	out := map[string]int{}
	for name, step := range steps {
		if name != startsteps.Other {
			out[name] = step.Entered
		}
	}
	return out
}

func TestBindViewsIsTimedByKindOfRead(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", worktreeDir(t))
	steps := tickingRecorder()

	// Act.
	err := f.verbs.BindViews(startsteps.With(context.Background(), steps))
	_, taken := steps.End()

	// Assert.
	if err != nil {
		t.Fatalf("BindViews: %v", err)
	}
	got := entered(taken)
	for _, step := range []string{
		"bind_views", "bind_views.workspaces", "bind_views.stat", "bind_views.workspace_dirs",
		"bind_views.pull_target", "bind_views.pull_target.repositories", "bind_views.pull_target.origin",
	} {
		if got[step] != 1 || taken[step].Took <= 0 {
			t.Errorf("step %s = %+v, want it entered once and timed", step, taken[step])
		}
	}
}
