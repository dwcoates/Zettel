package merge

import (
	"testing"

	frontendv1 "zettel/proto/frontend/v1"
)

func testRunStep(id string) *frontendv1.MergeStep {
	return &frontendv1.MergeStep{Id: id, Kind: &frontendv1.MergeStep_TestRun{TestRun: &frontendv1.MergeStepTestRun{}}}
}

func fixingStep(id string) *frontendv1.MergeStep {
	return &frontendv1.MergeStep{Id: id, Kind: &frontendv1.MergeStep_Fixing{Fixing: &frontendv1.MergeStepFixing{}}}
}

func recordOfSteps(steps ...*frontendv1.MergeStep) *frontendv1.MergeRecord {
	return &frontendv1.MergeRecord{Tabs: []*frontendv1.MergeTab{{Steps: steps}}}
}

func TestStepOfTab(t *testing.T) {
	run := &frontendv1.FeedMergeTab{Kind: &frontendv1.FeedMergeTab_TestsRun{TestsRun: &frontendv1.FeedMergeTabTestsRun{}}}
	cases := []struct {
		name   string
		record *frontendv1.MergeRecord
		held   string
		want   string
	}{
		{name: "the current step when the tab can be of it", record: recordOfSteps(testRunStep("r/1"), fixingStep("r/2"), testRunStep("r/3")), held: "r/1", want: "r/3"},
		{name: "the held step once the record moved on", record: recordOfSteps(testRunStep("r/1"), fixingStep("r/2")), held: "r/1", want: "r/1"},
		{name: "the latest step of its kind when none is held", record: recordOfSteps(testRunStep("r/1"), testRunStep("r/2"), fixingStep("r/3")), want: "r/2"},
		{name: "none when the record has no such step", record: recordOfSteps(fixingStep("r/1")), want: ""},
		{name: "none for a workspace with no record", record: nil, want: ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Act
			got := stepOfTab(c.record, run, c.held)

			// Assert
			if got != c.want {
				t.Fatalf("stepOfTab = %q, want %q", got, c.want)
			}
		})
	}
}

// Every tab kind the bubble publishes names at least one step it can be of.
func TestTabCanBeOfCoversEveryTabKind(t *testing.T) {
	steps := []*frontendv1.MergeStep{
		{Kind: &frontendv1.MergeStep_Waiting{Waiting: &frontendv1.MergeStepWaiting{}}},
		{Kind: &frontendv1.MergeStep_Rebasing{Rebasing: &frontendv1.MergeStepRebasing{}}},
		{Kind: &frontendv1.MergeStep_ResolvingConflicts{ResolvingConflicts: &frontendv1.MergeStepResolvingConflicts{}}},
		testRunStep("r/1"),
		fixingStep("r/2"),
		{Kind: &frontendv1.MergeStep_Committing{Committing: &frontendv1.MergeStepCommitting{}}},
		{Kind: &frontendv1.MergeStep_PreDeploy{PreDeploy: &frontendv1.MergeStepPreDeploy{}}},
		{Kind: &frontendv1.MergeStep_Deploying{Deploying: &frontendv1.MergeStepDeploying{}}},
	}
	fields := (&frontendv1.FeedMergeTab{}).ProtoReflect().Descriptor().Oneofs().ByName("kind").Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		t.Run(string(field.Name()), func(t *testing.T) {
			// Arrange
			tab := &frontendv1.FeedMergeTab{}
			tab.ProtoReflect().Set(field, tab.ProtoReflect().NewField(field))

			// Act
			found := false
			for _, step := range steps {
				found = found || tabCanBeOf(tab, step)
			}

			// Assert
			if !found {
				t.Fatalf("the %s tab is the detail of no step", field.Name())
			}
		})
	}
}
