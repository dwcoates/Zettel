package merge

import (
	"context"
	"errors"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/mergestate"
)

// lastFooterFacts answers the last merge facts the footer was told for WS,
// and whether it was told any.
func lastFooterFacts(h *harness, ws ids.WorkspaceID) (mergefacts.MergeFacts, bool) {
	h.footer.mu.Lock()
	defer h.footer.mu.Unlock()
	for i := len(h.footer.told) - 1; i >= 0; i-- {
		if h.footer.told[i] == ws {
			return h.footer.facts[i], true
		}
	}
	return mergefacts.MergeFacts{}, false
}

func TestALeadsFinishIsDrawnAtItsStep(t *testing.T) {
	tests := []struct {
		name      string
		path      []deploystate.RemediationStep
		wantState string
		wantStep  mergefacts.MergeStep
	}{
		{name: "a gating finish is testing fix", wantState: StateMerging, wantStep: mergefacts.StepTestingFix},
		{name: "a landing finish is testing fix", path: []deploystate.RemediationStep{deploystate.RemediationLanding}, wantState: StateMerging, wantStep: mergefacts.StepTestingFix},
		{name: "a deploying finish is deploying fix", path: []deploystate.RemediationStep{deploystate.RemediationLanding, deploystate.RemediationDeploying}, wantState: StateMerging, wantStep: mergefacts.StepDeployingFix},
		{name: "a finish sent back to fixing is drawn as its session stands", path: []deploystate.RemediationStep{deploystate.RemediationFixing}, wantState: "none"},
		{name: "a deployed finish is drawn as its session stands", path: []deploystate.RemediationStep{deploystate.RemediationLanding, deploystate.RemediationDeploying, deploystate.RemediationDeployed}, wantState: "none"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the finish is drawn at its gate first.
			h := finishing(t)
			ctx := context.Background()
			if _, err := h.db.BeginRemediationFinish(ctx, deploystate.RemediationFinish{Workspace: "ws-fixer", Repo: deployCheckKey(h), StartedAt: deployStarted}); err != nil {
				t.Fatal(err)
			}
			h.o.surfaceFinish(ctx, deployCheckKey(h))
			walkFinish(t, h, deployStarted, tt.path...)

			// Act
			h.o.surfaceFinish(ctx, deployCheckKey(h))

			// Assert
			got, told := lastFooterFacts(h, "ws-fixer")
			if !told || got.State != tt.wantState || got.Step != tt.wantStep {
				t.Fatalf("footer told (%+v, %v), want state %q step %q", got, told, tt.wantState, tt.wantStep)
			}
		})
	}
}

func TestAFinishOfAnotherQueueLeavesTheDrawnFinish(t *testing.T) {
	// Arrange: the harness queue's finish is drawn testing its fix.
	h := finishing(t)
	ctx := context.Background()
	if _, err := h.db.BeginRemediationFinish(ctx, deploystate.RemediationFinish{Workspace: "ws-fixer", Repo: deployCheckKey(h), StartedAt: deployStarted}); err != nil {
		t.Fatal(err)
	}
	h.o.surfaceFinish(ctx, deployCheckKey(h))

	// Act: another queue is restated.
	h.o.surfaceFinish(ctx, mergestate.RepoKey(t.TempDir()))

	// Assert
	if got := h.o.surfaceFacts("ws-fixer"); got.State != StateMerging || got.Step != mergefacts.StepTestingFix {
		t.Fatalf("surfaceFacts = %+v, want the finish still drawn testing its fix", got)
	}
}

func TestFinishesThatCannotBeReadKeepWhatTheSurfacesDrew(t *testing.T) {
	// Arrange: the finish is drawn testing its fix, then the store fails.
	h := finishing(t)
	ctx := context.Background()
	if _, err := h.db.BeginRemediationFinish(ctx, deploystate.RemediationFinish{Workspace: "ws-fixer", Repo: deployCheckKey(h), StartedAt: deployStarted}); err != nil {
		t.Fatal(err)
	}
	h.o.surfaceFinish(ctx, deployCheckKey(h))
	h.db.mu.Lock()
	h.db.remediationFinishesErr = errors.New("database is locked")
	h.db.mu.Unlock()

	// Act
	h.o.surfaceFinish(ctx, deployCheckKey(h))

	// Assert
	if got := h.o.surfaceFacts("ws-fixer"); got.Step != mergefacts.StepTestingFix {
		t.Fatalf("surfaceFacts = %+v, want the drawn step kept", got)
	}
	if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: opDeployCheck,
		Message: "could not read the remediation finishes to draw them; the surfaces keep what they drew"}); !ok {
		t.Fatalf("records = %v, want the failed read at ERROR", h.logs.Records())
	}
}
