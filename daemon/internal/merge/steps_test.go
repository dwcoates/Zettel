package merge

import (
	"context"
	"errors"
	"slices"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/mergefacts"
)

// steppedRun is a run of the harness workspace that publishes facts.
func steppedRun(h *harness) *run {
	return &run{o: h.o, ws: theWorkspace, repo: h.repoKey(), git: newGatedGit(h.o.deps.Git, h.o.deps.Now)}
}

func TestANewStepClearsTheLastStepsLine(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	r := steppedRun(h)
	r.setStep(context.Background(), mergefacts.StepCommitting, func(f *mergefacts.MergeFacts) { f.Line = committingLine("merge(x): y") })

	// Act.
	r.setStep(context.Background(), mergefacts.StepPostDeploy, nil)

	// Assert.
	if got := h.footer.last(); got.Line != nil || got.Step != mergefacts.StepPostDeploy {
		t.Fatalf("facts = %+v, want postprocessing with no line", got)
	}
}

func TestEveryStepCarriesWhenTheMergeWasQueued(t *testing.T) {
	queued := int64(1_700_000_000_000)
	tests := []struct {
		name string
		act  func(r *run)
	}{
		{name: "a new step", act: func(r *run) { r.setStep(context.Background(), mergefacts.StepPostDeploy, nil) }},
		{name: "progress on the standing step", act: func(r *run) { r.updateFacts(func(f *mergefacts.MergeFacts) { f.Replayed = 1 }) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			r := steppedRun(h)
			r.queuedMS = queued
			r.setStep(context.Background(), mergefacts.StepRebasing, nil)

			// Act.
			tc.act(r)

			// Assert.
			if got := h.footer.last().QueuedAt.UnixMilli(); got != queued {
				t.Fatalf("facts are queued at %d, want the run's %d", got, queued)
			}
		})
	}
}

func TestTheEnqueuedLineNamesTheRequesterAndItsStepInPlainWords(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	r := steppedRun(h)
	r.setStep(context.Background(), mergefacts.StepConflictResolution, nil)

	// Act.
	line, _ := r.enqueuedLine("fix-reconnect")

	// Assert.
	if got := line.GetEnqueued(); got.GetWorkspaceName() != "fix-reconnect" || got.GetStep() != "conflict resolution" {
		t.Fatalf("enqueued line = %+v, want fix-reconnect: conflict resolution", got)
	}
}

func TestTheEnqueuedLineIsDatedWhenTheStepBegan(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	r := steppedRun(h)
	r.setStep(context.Background(), mergefacts.StepRebasing, nil)
	_, began := r.enqueuedLine("x")

	// Act: progress on the same step.
	r.updateFacts(func(f *mergefacts.MergeFacts) { f.Replayed = 1 })
	_, after := r.enqueuedLine("x")

	// Assert.
	if !after.Equal(began) {
		t.Fatalf("the line's date moved from %v to %v within one step", began, after)
	}
}

func TestPromptLinesCarryTheFirstLineOfThePrompt(t *testing.T) {
	// Act.
	pre := promptLine(TabPreDeploy, "run the review\nthen more")
	deploy := promptLine(TabDeploy, "open the pull request")
	post := promptLine(TabPostDeploy, "tidy up")

	// Assert.
	if pre.GetPreDeploy().GetPrompt().GetText() != "run the review" || deploy.GetDeploying().GetPrompt().GetText() != "open the pull request" ||
		post.GetPostDeploy().GetPrompt().GetText() != "tidy up" {
		t.Fatalf("prompt lines = %+v, %+v and %+v", pre, deploy, post)
	}
}

func TestAStepsRedrawLevelsTheQueueReadByItsCause(t *testing.T) {
	tests := []struct {
		name      string
		readErr   error
		wantLevel string
	}{
		{name: "a read cut by its context", readErr: context.Canceled, wantLevel: dlog.LevelInfo},
		{name: "a read that failed", readErr: errors.New("database is locked"), wantLevel: dlog.LevelError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			r := steppedRun(h)
			h.db.mu.Lock()
			h.db.queueReadErr = tt.readErr
			h.db.mu.Unlock()

			// Act.
			r.setStep(context.Background(), mergefacts.StepTesting, nil)

			// Assert.
			rec, ok := h.recordFor(tt.wantLevel, opRedraw)
			if !ok || rec.Context["repo"] != string(h.repoKey()) || rec.Context["error"] != tt.readErr.Error() {
				t.Fatalf("record %+v (found %v), want the step's redraw at %s with the queue and the cause", rec, ok, tt.wantLevel)
			}
		})
	}
}

// mergeStatusesTold answers, in order, the status each merge fact told WS's
// footer draws, collapsed to its changes: `merge_queued` for a merge in line
// or one whose step says it has not started, `merging` for a running step,
// and the state itself otherwise -- the projection the roster draws its row
// from (sidebar projectArm).
func mergeStatusesTold(f *fakeFooter, ws ids.WorkspaceID) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for i, facts := range f.facts {
		if f.told[i] != ws {
			continue
		}
		status := facts.State
		switch {
		case facts.State == StateQueued:
			status = "merge_queued"
		case facts.State == StateMerging && (facts.Step == mergefacts.StepEnqueued || facts.Step == mergefacts.StepAwaitingFree):
			status = "merge_queued"
		}
		if len(out) == 0 || out[len(out)-1] != status {
			out = append(out, status)
		}
	}
	return out
}

func TestAHandoverChangesNoStatusOfTheRunningMerge(t *testing.T) {
	// Arrange: the head holds in its gate.
	c, done, release := headHeldInGate(t)

	// Act: a handover holds the queue and gives it back, and the merge is
	// taken on at its step.
	c.h.standing.set(false)
	serves, _ := c.h.o.followStandingOnce(context.Background(), true)
	<-done
	close(release)
	c.h.standing.set(true)
	c.h.o.followStandingOnce(context.Background(), serves)
	c.promote(t)

	// Assert
	if got := mergeStatusesTold(c.h.footer, theWorkspace); !slices.Equal(got, []string{"merge_queued", "merging", StateMerged}) {
		t.Fatalf("the head's footer drew %v, want it queued, then merging until it landed, with no change across the handover", got)
	}
}

func TestARunningMergeThatGoesBackInLineStillSaysSo(t *testing.T) {
	// Arrange: the head holds in its gate when a handover pauses it.
	c, done, release := headHeldInGate(t)
	c.h.standing.set(false)
	c.h.o.followStandingOnce(context.Background(), true)
	<-done
	defer close(release)

	// Act: its workspace stays here, so the paused merge goes back in line.
	if err := c.h.o.ReturnPausedMerges(context.Background(), theWorkspace); err != nil {
		t.Fatalf("ReturnPausedMerges = %v", err)
	}

	// Assert
	if got := mergeStatusesTold(c.h.footer, theWorkspace); !slices.Equal(got, []string{"merge_queued", "merging", "merge_queued"}) {
		t.Fatalf("the head's footer drew %v, want its return to the line published", got)
	}
}

func TestPublishFacts(t *testing.T) {
	line := rebaseCommandLine("pick abc123 a commit")
	tests := []struct {
		name       string
		background bool
	}{
		{name: "a head's step is published as its own"},
		{name: "a resolving rebase stands out of line and publishes its step", background: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			r := steppedRun(h)
			r.queuedMS, r.background = 1_700_000_000_000, tt.background
			before := len(h.footer.facts)

			// Act
			r.setStep(context.Background(), mergefacts.StepRebasing, func(f *mergefacts.MergeFacts) { f.Line = line })

			// Assert
			h.footer.mu.Lock()
			told := h.footer.facts[before:]
			h.footer.mu.Unlock()
			if len(told) != 1 || told[0].State != StateMerging || told[0].Step != mergefacts.StepRebasing || told[0].Line != line {
				t.Fatalf("published %+v, want one merging fact at the rebasing step with the rebase's line", told)
			}
		})
	}
}
