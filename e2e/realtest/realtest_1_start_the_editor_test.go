//go:build realtest

package realtest

import (
	"context"
	"testing"
)

// REALTEST 1: START THE EDITOR.
//
// What only the real app on the real machine can show: a cold launch draws a
// usable editor (every tab, and the landed page's paint) within its budgets,
// takes no focus it was not given, and logs nothing at WARN or above. It
// presses no key.

func TestRealtestStartTheEditor(t *testing.T) {
	ctx := context.Background()
	r := beginRun(ctx, t, "realtest-1", "Realtest 1 — start the editor")

	// An empty roster has no tab to draw and no page to paint.
	if len(r.open) == 0 {
		t.Fatalf("the state database holds no open workspace, so a startup proves nothing about the editor's tabs or pages")
	}

	launch := r.coldStart(ctx, t)
	measurements := r.awaitStartup(ctx, t)
	if err := launch.ObserveFocus(ctx); err != nil {
		t.Fatalf("read which application is frontmost after the startup: %v", err)
	}
	if launch.DisturbedOwner {
		t.Errorf("the launch took focus it was not given: %q was frontmost before it and %q after the startup",
			launch.FrontBefore, launch.FrontAfter)
	}
	r.refuseUnguarded(ctx, t)

	r.manifest.Runs = []ManifestRun{{
		Index: 1, Method: launch.Method, SpawnedAt: launch.SpawnedAt,
		FrontBefore: launch.FrontBefore, FrontAfter: launch.FrontAfter, Disturbed: launch.DisturbedOwner,
		Measurements: measurements,
	}}
	r.manifest.BudgetBreaches = CheckBudgets(measurements)
	r.finish(ctx, t)
}
