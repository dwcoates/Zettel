package sidebar

import (
	"testing"

	"zettel/daemon/internal/mergestepword"
	"zettel/daemon/internal/resolve/footer"
)

func TestMergeDrawnOf(t *testing.T) {
	word := mergestepword.QueueWordOf
	tests := []struct {
		name  string
		facts footer.MergeFacts
		want  mergeDrawn
	}{
		{name: "no merge stands on the first step", facts: footer.MergeFacts{},
			want: mergeDrawn{word: word(footer.StepRebasing), untold: true}},
		{name: "a merge in flight stands on its step", facts: footer.MergeFacts{State: "merging", Step: footer.StepTesting},
			want: mergeDrawn{standing: "merging", word: word(footer.StepTesting)}},
		{name: "a failed merge is in flight no longer", facts: footer.MergeFacts{State: "failed", Step: footer.StepTesting},
			want: mergeDrawn{word: word(footer.StepTesting)}},
		{name: "a waiting merge's place is not drawn", facts: footer.MergeFacts{State: "queued", Step: footer.StepEnqueued, QueuePlace: 3, QueueWaiting: 9},
			want: mergeDrawn{standing: "queued", word: word(footer.StepEnqueued)}},
		{name: "a step no merge in Zettel's queue stands on is named", facts: footer.MergeFacts{State: "merging", Step: footer.StepGithubMergeQueue},
			want: mergeDrawn{standing: "merging", unworded: footer.StepGithubMergeQueue}},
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
		step   footer.MergeStep
		panics bool
	}{
		{name: "a step of Zettel's queue answers its word", step: footer.StepTesting},
		{name: "a step no merge in Zettel's queue stands on fails hard", step: footer.StepGithubMergeQueue, panics: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			drawn := mergeDrawnOf(footer.MergeFacts{State: "merging", Step: tt.step})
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
