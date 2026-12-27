package prompthandler

import (
	"context"
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/promptstage"
)

// fakeStages records every prompt stage observed, by name.
type fakeStages struct{ got []promptstage.Stage }

func (f *fakeStages) ObservePromptStage(stage promptstage.Stage, _ time.Duration) {
	f.got = append(f.got, stage)
}

func TestAContextsStagesAreTakenOnce(t *testing.T) {
	// Arrange
	timer := promptstage.Start(&fakeStages{}, time.Now)
	ctx := WithStages(context.Background(), timer)

	// Act
	first, rest := TakeStages(ctx)
	second, _ := TakeStages(rest)

	// Assert
	if first != timer || second != nil {
		t.Fatalf("took (%p, %p), want the timer once and nothing after", first, second)
	}
}

func TestAContextWithoutStagesTakesNone(t *testing.T) {
	tests := []struct {
		name string
		ctx  context.Context
	}{
		{"no timer handed", context.Background()},
		{"a nil timer handed", WithStages(context.Background(), nil)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			stages, ctx := TakeStages(tt.ctx)

			// Assert
			if stages != nil || ctx != tt.ctx {
				t.Fatalf("took %v, want nothing and the context unchanged", stages)
			}
		})
	}
}

func TestASubmissionCarriesItsStagesToTheQueue(t *testing.T) {
	// Arrange
	h := newHarness(t)
	recorded := &fakeStages{}
	timer := promptstage.Start(recorded, time.Now)

	// Act
	_, err := h.h.Submit(WithStages(context.Background(), timer), theWorkspace, userSaid("hello"), "key-1",
		conversationv1.PromptOrigin_PROMPT_ORIGIN_USER_SENT, nil, promptstate.DeliveryOrdinary, nil)
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	// The queue's own last lap, which makes the submission a held one.
	h.queue.submissions[0].Stages.Lap(promptstage.DrawTray)
	timer.Answered()

	// Assert
	want := []promptstage.Stage{promptstage.Prepare, promptstage.DrawTray, promptstage.AnswerHeld}
	if h.queue.submissions[0].Stages != timer || !slices.Equal(recorded.got, want) {
		t.Fatalf("stages = %v, want %v on the timer the call handed over", recorded.got, want)
	}
}
