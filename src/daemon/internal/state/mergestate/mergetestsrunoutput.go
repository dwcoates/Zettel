package mergestate

import (
	frontendv1 "zettel/proto/frontend/v1"
)

// PaintedMergeTestsRunOutput answers the output RUN's suites carry inline, nil
// when none carries any. RUN is left as it is.
func PaintedMergeTestsRunOutput(run *frontendv1.FeedMergeTestsRunOutput) *frontendv1.FeedMergeTestsRunPaintedOutput {
	var painted *frontendv1.FeedMergeTestsRunPaintedOutput
	for _, suite := range run.GetSuites() {
		if len(suite.GetOutput()) == 0 {
			continue
		}
		if painted == nil {
			painted = &frontendv1.FeedMergeTestsRunPaintedOutput{}
		}
		painted.Suites = append(painted.Suites, &frontendv1.FeedMergeTestSuitePaintedOutput{SuiteName: suite.GetName(), Spans: suite.GetOutput()})
	}
	return painted
}

// StripMergeTestsRunOutput takes the inline output out of every suite of RUN
// that carries some, marking each as having output stored: with
// PaintedMergeTestsRunOutput it is the ONE split of a run from its output,
// which the merge's publication, a row's write and the move of the older rows
// all make.
func StripMergeTestsRunOutput(run *frontendv1.FeedMergeTestsRunOutput) {
	for _, suite := range run.GetSuites() {
		if len(suite.GetOutput()) == 0 {
			continue
		}
		suite.Output = nil
		suite.OutputStored = &frontendv1.FeedMergeTestSuiteOutputStored{}
	}
}
