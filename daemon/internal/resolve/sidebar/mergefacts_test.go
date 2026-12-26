package sidebar

import (
	"testing"

	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/mergestepword"
)

func TestMergeDrawnOf(t *testing.T) {
	word := mergestepword.QueueWordOf
	tests := []struct {
		name  string
		facts mergefacts.MergeFacts
		want  mergeDrawn
	}{
		{name: "no merge stands on the first step", facts: mergefacts.MergeFacts{},
			want: mergeDrawn{word: word(mergefacts.StepRebasing), untold: true}},
		{name: "a merge in flight stands on its step", facts: mergefacts.MergeFacts{State: "merging", Step: mergefacts.StepTesting},
			want: mergeDrawn{standing: "merging", word: word(mergefacts.StepTesting)}},
		{name: "a failed merge is in flight no longer", facts: mergefacts.MergeFacts{State: "failed", Step: mergefacts.StepTesting},
			want: mergeDrawn{word: word(mergefacts.StepTesting)}},
		{name: "a waiting merge's place is not drawn", facts: mergefacts.MergeFacts{State: "queued", Step: mergefacts.StepEnqueued, QueuePlace: 3, QueueWaiting: 9},
			want: mergeDrawn{standing: "queued", word: word(mergefacts.StepEnqueued)}},
		{name: "a step no merge in Zettel's queue stands on is named", facts: mergefacts.MergeFacts{State: "merging", Step: mergefacts.StepGithubMergeQueue},
			want: mergeDrawn{standing: "merging", unworded: mergefacts.StepGithubMergeQueue}},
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
		step   mergefacts.MergeStep
		panics bool
	}{
		{name: "a step of Zettel's queue answers its word", step: mergefacts.StepTesting},
		{name: "a step no merge in Zettel's queue stands on fails hard", step: mergefacts.StepGithubMergeQueue, panics: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			drawn := mergeDrawnOf(mergefacts.MergeFacts{State: "merging", Step: tt.step})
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
