package mergefacts

import (
	"testing"
)

func TestMergeStepWordsAreThePlainWordsOfEachStep(t *testing.T) {
	tests := []struct {
		step MergeStep
		want string
	}{
		{StepAwaitingFree, "waiting for the workspace to be free"},
		{StepFinishing, "finishing"},
		{StepEnqueued, "enqueued"},
		{StepPreDeploy, "pre-deploy"},
		{StepRebasing, "rebasing"},
		{StepConflictResolution, "conflict resolution"},
		{StepTesting, "testing"},
		{StepFixing, "fixing"},
		{StepCommitting, "committing"},
		{StepDeploying, "deploying"},
		{StepPostDeploy, "post-deploy"},
		{StepAwaitingTurn, "waiting for the deploys ahead"},
		{StepGithubMergeQueue, "in the GitHub merge queue"},
		{StepTestingFix, "testing fix"},
		{StepDeployingFix, "deploying fix"},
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
