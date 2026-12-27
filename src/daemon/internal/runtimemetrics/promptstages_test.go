package runtimemetrics

import (
	"testing"
	"time"

	"zettel/daemon/internal/promptstage"
)

func TestPromptStagesAreServedByStage(t *testing.T) {
	// Arrange
	s, _ := openSurface(t)

	// Act
	s.ObservePromptStage(promptstage.DrawRow, 4*time.Millisecond)
	s.ObservePromptStage(promptstage.DrawRow, 40*time.Millisecond)
	s.ObservePromptStage(promptstage.Classify, 1500*time.Millisecond)
	s.ObservePromptStage(promptstage.SessionWait, 4*time.Minute)
	body := scrape(t, s)

	// Assert
	mustContain(t, body,
		`zettel_prompt_stage_seconds_bucket{stage="draw_row",le="0.005"} 1`,
		`zettel_prompt_stage_seconds_bucket{stage="draw_row",le="0.05"} 2`,
		`zettel_prompt_stage_seconds_count{stage="draw_row"} 2`,
		`zettel_prompt_stage_seconds_bucket{stage="classify",le="1"} 0`,
		`zettel_prompt_stage_seconds_bucket{stage="classify",le="2"} 1`,
		`zettel_prompt_stage_seconds_bucket{stage="session_wait",le="120"} 0`,
		`zettel_prompt_stage_seconds_bucket{stage="session_wait",le="300"} 1`,
	)
}

// TestEveryPromptStageIsServedFromZero pins that each stage's series stands at
// 0 before its first prompt, so increase_pure reads the first one.
func TestEveryPromptStageIsServedFromZero(t *testing.T) {
	// Arrange
	s, _ := openSurface(t)

	// Act
	body := scrape(t, s)

	// Assert
	for _, stage := range promptstage.All {
		mustContain(t, body, `zettel_prompt_stage_seconds_count{stage="`+string(stage)+`"} 0`)
	}
}

func TestAStageOutsideTheVocabularyPanics(t *testing.T) {
	// Arrange
	s, _ := openSurface(t)
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("observing an undeclared stage must panic")
		}
	}()

	// Act
	s.ObservePromptStage("elsewhere", time.Millisecond)
}

func TestTheOffSurfaceObservesNoPromptStage(t *testing.T) {
	// Arrange
	var s *Surface

	// Act and assert: the off surface takes the stage and records nothing.
	s.ObservePromptStage(promptstage.DrawRow, time.Millisecond)
}
