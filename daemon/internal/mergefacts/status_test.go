package mergefacts

import (
	"testing"
)

func TestMergeStepWordsAreThePlainWordsOfEachStep(t *testing.T) {
	tests := []struct {
		step MergeStep
		want string
	}{
		{"", ""},
		{StepAwaitingFree, "waiting"},
		{StepFinishing, "finishing"},
		{StepEnqueued, "waiting"},
		{StepPreDeploy, "pre-deploy"},
		{StepRebasing, "rebasing"},
		{StepConflictResolution, "resolving conflicts"},
		{StepTesting, "testing"},
		{StepFixing, "fixing tests"},
		{StepCommitting, "committing"},
		{StepDeploying, "deploying"},
		{StepPostDeploy, "deploying"},
		{StepAwaitingTurn, "deploying"},
		{StepGithubMergeQueue, "waiting"},
		{StepTestingFix, "testing"},
		{StepDeployingFix, "deploying"},
	}
	for _, tt := range tests {
		t.Run(string(tt.step), func(t *testing.T) {
			// Act
			got := tt.step.Words()

			// Assert
			if got != tt.want {
				t.Fatalf("Words() = %q, want %q", got, tt.want)
			}
		})
	}
}
