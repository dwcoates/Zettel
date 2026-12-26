package mergestepword

import (
	"strings"
	"testing"

	"zettel/daemon/internal/mergefacts"
	frontendv1 "zettel/proto/frontend/v1"
)

func TestOfIsTheOwnersWordForEachStep(t *testing.T) {
	tests := []struct {
		step mergefacts.MergeStep
		want string
	}{
		{mergefacts.StepAwaitingFree, "waiting"},
		{mergefacts.StepFinishing, "finishing"},
		{mergefacts.StepEnqueued, "waiting"},
		{mergefacts.StepPreDeploy, "pre-deploy"},
		{mergefacts.StepRebasing, "rebasing"},
		{mergefacts.StepConflictResolution, "resolving conflicts"},
		{mergefacts.StepTesting, "testing"},
		{mergefacts.StepFixing, "fixing tests"},
		{mergefacts.StepCommitting, "committing"},
		{mergefacts.StepDeploying, "deploying"},
		{mergefacts.StepPostDeploy, "post-deploy"},
		{mergefacts.StepAwaitingTurn, "waiting"},
		{mergefacts.StepGithubMergeQueue, "waiting"},
		{mergefacts.StepTestingFix, "testing"},
		{mergefacts.StepDeployingFix, "deploying"},
	}
	for _, tt := range tests {
		t.Run(string(tt.step), func(t *testing.T) {
			// Act
			got := Of(tt.step)

			// Assert
			if got != tt.want {
				t.Fatalf("Of(%s) = %q, want %q", tt.step, got, tt.want)
			}
		})
	}
}

// TestEveryFooterMergeStepHasAWord walks frontend.v1.FooterStatusMerging's
// substatus arms, which mergefacts.MergeStep spells, so a step added to the
// footer without a word fails here rather than panicking in a drawing.
func TestEveryFooterMergeStepHasAWord(t *testing.T) {
	oneof := (&frontendv1.FooterStatusMerging{}).ProtoReflect().Descriptor().Oneofs().ByName("substatus")
	for i := 0; i < oneof.Fields().Len(); i++ {
		name := string(oneof.Fields().Get(i).Name())
		if name == "waiting_on_user" {
			// No step: the merge's own turn waiting on an ask, drawn over
			// whatever step it stands on.
			continue
		}
		t.Run(name, func(t *testing.T) {
			// Act
			_, ok := words[mergefacts.MergeStep(name)]

			// Assert
			if !ok {
				t.Fatalf("merge step %q has no word", name)
			}
		})
	}
}

func TestOfPanicsOnAStepOutsideTheTable(t *testing.T) {
	// Arrange
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("Of did not panic on an unknown step")
		}
	}()

	// Act
	Of("no_such_step")
}

// TestEveryQueueStepHasOneWord walks the footer's merge steps, as
// TestEveryFooterMergeStepHasAWord does: every step a merge in Zettel's
// queue stands on has a queue word, one word but for the two repairs, and only the GitHub merge
// queue's step has none.
func TestEveryQueueStepHasOneWord(t *testing.T) {
	oneof := (&frontendv1.FooterStatusMerging{}).ProtoReflect().Descriptor().Oneofs().ByName("substatus")
	for i := 0; i < oneof.Fields().Len(); i++ {
		name := string(oneof.Fields().Get(i).Name())
		if name == "waiting_on_user" || mergefacts.MergeStep(name) == mergefacts.StepGithubMergeQueue {
			continue
		}
		t.Run(name, func(t *testing.T) {
			// Act
			word, ok := queueWords[mergefacts.MergeStep(name)]

			// Assert
			repair := mergefacts.MergeStep(name) == mergefacts.StepFixing || mergefacts.MergeStep(name) == mergefacts.StepConflictResolution
			if !ok || word.Text == "" || strings.ContainsAny(word.Text, " -") != repair || word.Progress < 1 {
				t.Fatalf("merge step %q has queue word %+v, want one word (two for a repair) and a progress", name, word)
			}
		})
	}
}

func TestQueueWordOfCollapsesEachStepToItsWord(t *testing.T) {
	tests := []struct {
		step mergefacts.MergeStep
		want QueueWord
	}{
		{mergefacts.StepConflictResolution, QueueWord{Text: "resolving conflicts", Progress: 2}},
		{mergefacts.StepFixing, QueueWord{Text: "fixing tests", Progress: 4}},
		{mergefacts.StepPreDeploy, QueueWord{Text: "building", Progress: 3}},
		{mergefacts.StepPostDeploy, QueueWord{Text: "deploying", Progress: 6}},
		{mergefacts.StepCommitting, QueueWord{Text: "committing", Progress: 5}},
	}
	for _, tt := range tests {
		t.Run(string(tt.step), func(t *testing.T) {
			// Act
			got := QueueWordOf(tt.step)

			// Assert
			if got != tt.want {
				t.Fatalf("QueueWordOf(%s) = %+v, want %+v", tt.step, got, tt.want)
			}
		})
	}
}

func TestQueueWordOfPanicsOnTheGithubQueuesStep(t *testing.T) {
	// Arrange
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("QueueWordOf did not panic on the GitHub merge queue's step")
		}
	}()

	// Act
	QueueWordOf(mergefacts.StepGithubMergeQueue)
}

func TestQueueWordForSaysWhetherAStepHasAWord(t *testing.T) {
	tests := []struct {
		name string
		step mergefacts.MergeStep
		want bool
	}{
		{name: "a step a merge in Zettel's queue stands on", step: mergefacts.StepTesting, want: true},
		{name: "the GitHub merge queue's step", step: mergefacts.StepGithubMergeQueue, want: false},
		{name: "no step at all", step: "", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, ok := QueueWordFor(tt.step)

			// Assert
			if ok != tt.want || got != queueWords[tt.step] {
				t.Fatalf("QueueWordFor(%q) = (%v, %v), want (%v, %v)", tt.step, got, ok, queueWords[tt.step], tt.want)
			}
		})
	}
}
