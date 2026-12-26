package sidebar

import (
	"testing"

	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/mergestepword"
)

func TestMergeDrawnOf(t *testing.T) {
	word := mergestepword.QueueWordOf
	tests := []struct {
		name  string
		facts mergeapi.MergeFacts
		want  mergeDrawn
	}{
		{name: "no merge stands on the first step", facts: mergeapi.MergeFacts{},
			want: mergeDrawn{word: word(mergeapi.StepRebasing), untold: true}},
		{name: "a merge in flight stands on its step", facts: mergeapi.MergeFacts{State: "merging", Step: mergeapi.StepTesting},
			want: mergeDrawn{standing: "merging", word: word(mergeapi.StepTesting)}},
		{name: "a failed merge is in flight no longer", facts: mergeapi.MergeFacts{State: "failed", Step: mergeapi.StepTesting},
			want: mergeDrawn{word: word(mergeapi.StepTesting)}},
		{name: "a waiting merge's place is not drawn", facts: mergeapi.MergeFacts{State: "queued", Step: mergeapi.StepEnqueued, QueuePlace: 3, QueueWaiting: 9},
			want: mergeDrawn{standing: "queued", word: word(mergeapi.StepEnqueued)}},
		{name: "a step no merge in Zettel's queue stands on is named", facts: mergeapi.MergeFacts{State: "merging", Step: mergeapi.StepGithubMergeQueue},
			want: mergeDrawn{standing: "merging", unworded: mergeapi.StepGithubMergeQueue}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := mergeDrawnOf(tt.facts)

			// Assert
			if got != tt.want {
				t.Fatalf("mergeDrawnOf(%+v) = %+v, want %+v", tt.facts, got, tt.want)
			}
			if inFlight := tt.want.standing != ""; got.inFlight() != inFlight {
				t.Fatalf("inFlight() = %v, want %v", got.inFlight(), inFlight)
			}
		})
	}
}

func TestQueueWordOfAMergeDrawn(t *testing.T) {
	tests := []struct {
		name   string
		step   mergeapi.MergeStep
		panics bool
	}{
		{name: "a step of Zettel's queue answers its word", step: mergeapi.StepTesting},
		{name: "a step no merge in Zettel's queue stands on fails hard", step: mergeapi.StepGithubMergeQueue, panics: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			drawn := mergeDrawnOf(mergeapi.MergeFacts{State: "merging", Step: tt.step})
			defer func() {
				// Assert
				if got := recover() != nil; got != tt.panics {
					t.Fatalf("queueWord panicked = %v, want %v", got, tt.panics)
				}
			}()

			// Act
			got := drawn.queueWord()

			// Assert
			if want := mergestepword.QueueWordOf(tt.step); got != want {
				t.Fatalf("queueWord() = %v, want %v", got, want)
			}
		})
	}
}
