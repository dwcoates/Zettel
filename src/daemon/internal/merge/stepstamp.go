package merge

import (
	frontendv1 "zettel/proto/frontend/v1"
	"zettel/shared/ids"
)

// A TAB ROW IS THE DETAIL OF ONE STEP OF ITS MERGE'S RECORD, named on the row
// (frontend.v1.FeedMergeTab.step_id), which the bubble draws it under.

// stampStep names on TAB, published under KEY in LEASE's bubble of WS, the step
// of WS's record it is the detail of: the current step when it is one TAB can be
// of, else the step the tab was last published under, else the record's latest
// step TAB can be of (a row published again after a restart). A workspace with
// no record names none.
func (o *orchestrator) stampStep(ws ids.WorkspaceID, lease ids.LeaseID, key tabKey, tab *frontendv1.FeedMergeTab) {
	before, _, seen := o.bubbleTabs.standing(lease, key)
	held := ""
	if seen {
		held = before.tab.GetStepId()
	}
	tab.StepId = stepOfTab(o.recordOf(ws), tab, held)
}

// stepOfTab is the id of RECORD's step TAB is the detail of, HELD when the
// current step is none TAB can be of and HELD names one.
func stepOfTab(record *frontendv1.MergeRecord, tab *frontendv1.FeedMergeTab, held string) string {
	var latest, current string
	for _, top := range record.GetTabs() {
		for _, step := range top.GetSteps() {
			current = ""
			if tabCanBeOf(tab, step) {
				latest, current = step.GetId(), step.GetId()
			}
		}
	}
	switch {
	case current != "":
		return current
	case held != "":
		return held
	}
	return latest
}

// tabCanBeOf reports whether TAB's content can be the detail of STEP.
func tabCanBeOf(tab *frontendv1.FeedMergeTab, step *frontendv1.MergeStep) bool {
	switch tab.GetKind().(type) {
	case *frontendv1.FeedMergeTab_Queue:
		return step.GetWaiting() != nil || step.GetGithubQueue() != nil || step.GetFinishing() != nil
	case *frontendv1.FeedMergeTab_Rebasing, *frontendv1.FeedMergeTab_RebaseCommit, *frontendv1.FeedMergeTab_UpdatingMain:
		return step.GetRebasing() != nil
	case *frontendv1.FeedMergeTab_ResolvingConflicts, *frontendv1.FeedMergeTab_ConflictResolution:
		return step.GetResolvingConflicts() != nil
	case *frontendv1.FeedMergeTab_Tests, *frontendv1.FeedMergeTab_TestsRun:
		return step.GetTestRun() != nil
	case *frontendv1.FeedMergeTab_FixingTests, *frontendv1.FeedMergeTab_TestsRunFixing:
		return step.GetFixing() != nil
	case *frontendv1.FeedMergeTab_Committing:
		return step.GetCommitting() != nil
	case *frontendv1.FeedMergeTab_HotReload:
		return step.GetDeploying() != nil
	case *frontendv1.FeedMergeTab_HookPrompt, *frontendv1.FeedMergeTab_HookScript:
		return step.GetPreDeploy() != nil || step.GetDeploying() != nil || step.GetPostDeploy() != nil || step.GetFinishing() != nil
	}
	panic("merge: a merge tab names no kind")
}
