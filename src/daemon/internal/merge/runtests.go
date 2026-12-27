package merge

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"

	"google.golang.org/protobuf/encoding/protodelim"

	"zettel/daemon/internal/mergeapi"
	frontendv1 "zettel/proto/frontend/v1"
	testrunv1 "zettel/proto/testrun/v1"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/shared/dlog"
	"zettel/shared/ids"
	"zettel/shared/transportcut"
)

const opRunTests = "daemon.merge.run_tests"

// RunTests answers the tests of the run whose log TOKEN names, for workspace
// WS's feed, read off the events the run has written so far. A token the feed
// cannot resolve is refused as TestLogPath refuses it; a run that wrote no
// events is refused no_results.
func (o *orchestrator) RunTests(ctx context.Context, ws ids.WorkspaceID, token string) (*zettelv1.ReadMergeTestsRunTestsSuccess, error) {
	path, err := o.TestLogPath(ctx, ws, token)
	if err != nil {
		return nil, err
	}
	log := o.log(ctx, ws)
	events, err := readRunEventStream(eventsOf(path))
	if errors.Is(err, fs.ErrNotExist) {
		why := fmt.Sprintf("the run at %s wrote no test results", path)
		log.Info(opRunTests, "refused a read of a run that wrote no test results",
			dlog.Context{dlog.KeyWorkspaceID: string(ws), "token": token, "path": path})
		return nil, &RefusalError{Arm: mergeapi.ArmNoRunResults, Workspace: ws, Reason: why}
	}
	if err != nil {
		log.Error(opRunTests, "could not read a run's test results",
			dlog.Context{dlog.KeyWorkspaceID: string(ws), "token": token, "path": path, "error": err.Error()})
		return nil, err
	}
	out := runTestsOf(events)
	log.Debug(opRunTests, "read a run's tests",
		dlog.Context{dlog.KeyWorkspaceID: string(ws), "token": token, "suites": len(out.GetSuites()), "events": len(events)})
	return out, nil
}

// readRunEventStream reads every whole event of the stream at PATH. A RUN IS
// READ WHILE IT WRITES: a record cut off at the end of the file is the one
// being written, and ends the read.
func readRunEventStream(path string) ([]*testrunv1.TestRunEvent, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("merge: open the run's events: %w", err)
	}
	defer file.Close()
	in := bufio.NewReader(file)
	var out []*testrunv1.TestRunEvent
	for {
		ev := &testrunv1.TestRunEvent{}
		err := protodelim.UnmarshalFrom(in, ev)
		if errors.Is(err, io.EOF) || transportcut.EndedEarly(err) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("merge: read the run's events at %s: %w", path, err)
		}
		out = append(out, ev)
	}
}

// runUnit is one unit of a run as its events say it so far.
type runUnit struct {
	id, suite string
	// ended is the unit's verdict, nil while it runs.
	ended *testrunv1.TestRunUnitEnded
	// early are the tests stated as they ended, which the unit's own list
	// replaces once it ends.
	early []*testrunv1.TestRunTestResult
}

// runTestsOf computes each suite's tests, counts and standing from EVENTS.
func runTestsOf(events []*testrunv1.TestRunEvent) *zettelv1.ReadMergeTestsRunTestsSuccess {
	var units []*runUnit
	byID := map[string]*runUnit{}
	unit := func(id, suite string) *runUnit {
		u := byID[id]
		if u == nil {
			u = &runUnit{id: id, suite: suite}
			byID[id] = u
			units = append(units, u)
		}
		return u
	}
	over := false
	for _, ev := range events {
		switch e := ev.GetEvent().(type) {
		case *testrunv1.TestRunEvent_Planned:
			for _, p := range e.Planned.GetUnits() {
				unit(p.GetUnitId(), p.GetSuite())
			}
		case *testrunv1.TestRunEvent_TestEnded:
			u := unit(e.TestEnded.GetUnitId(), e.TestEnded.GetSuite())
			u.early = append(u.early, e.TestEnded.GetTest())
		case *testrunv1.TestRunEvent_UnitEnded:
			unit(e.UnitEnded.GetUnitId(), e.UnitEnded.GetSuite()).ended = e.UnitEnded
		case *testrunv1.TestRunEvent_Ended, *testrunv1.TestRunEvent_Aborted:
			over = true
		}
	}
	var names []string
	suites := map[string]*zettelv1.MergeRunSuiteTests{}
	running, failed := map[string]bool{}, map[string]bool{}
	for _, u := range units {
		s := suites[u.suite]
		if s == nil {
			s = &zettelv1.MergeRunSuiteTests{Name: u.suite, Counts: &frontendv1.FeedMergeTestCounts{}}
			suites[u.suite] = s
			names = append(names, u.suite)
		}
		tests := u.early
		if u.ended != nil {
			tests = u.ended.GetTests()
			s.WallMs += uint64(u.ended.GetWallMs())
		} else if !over {
			running[u.suite] = true
		}
		tail := u.ended.GetFailed().GetOutputTail()
		failedHere := 0
		for _, result := range tests {
			test := runTest(u.id, result, tail)
			s.Tests = append(s.Tests, test)
			s.Counts.Total++
			switch test.GetOutcome().(type) {
			case *zettelv1.MergeRunTest_Passed:
				s.Counts.Passed++
			case *zettelv1.MergeRunTest_Failed:
				s.Counts.Failed++
				failedHere++
			}
		}
		if failedHere > 0 {
			failed[u.suite] = true
		}
		// A UNIT THAT DID NOT PASS IS A SUITE THAT DID NOT: one that failed
		// naming no test is listed with what it printed.
		if u.ended != nil && u.ended.GetPassed() == nil {
			failed[u.suite] = true
			if failedHere == 0 && u.ended.GetFailed() != nil {
				s.FailedUnits = append(s.FailedUnits, &zettelv1.MergeRunUnitOutput{UnitId: u.id, Text: tail})
			}
		}
	}
	out := &zettelv1.ReadMergeTestsRunTestsSuccess{Revision: uint64(len(events))}
	for _, name := range names {
		s := suites[name]
		switch {
		case failed[name]:
			s.Standing = &zettelv1.MergeRunSuiteTests_Failed{Failed: &zettelv1.MergeRunSuiteFailed{}}
		case running[name]:
			s.Standing = &zettelv1.MergeRunSuiteTests_Running{Running: &zettelv1.MergeRunSuiteRunning{}}
		default:
			s.Standing = &zettelv1.MergeRunSuiteTests_Passed{Passed: &zettelv1.MergeRunSuitePassed{}}
		}
		slices.SortStableFunc(s.Tests, func(a, b *zettelv1.MergeRunTest) int {
			return rankOf(a.GetFailed() != nil) - rankOf(b.GetFailed() != nil)
		})
		out.Suites = append(out.Suites, s)
	}
	slices.SortStableFunc(out.Suites, func(a, b *zettelv1.MergeRunSuiteTests) int {
		return rankOf(a.GetFailed() != nil) - rankOf(b.GetFailed() != nil)
	})
	return out
}

// rankOf orders what failed first.
func rankOf(failed bool) int {
	if failed {
		return 0
	}
	return 1
}

// runTest is RESULT of unit UNIT, a failure with what there is to show of it:
// what the test said, else the unit's output UNITTAIL, else nothing.
func runTest(unit string, result *testrunv1.TestRunTestResult, unitTail string) *zettelv1.MergeRunTest {
	out := &zettelv1.MergeRunTest{Id: unit + " " + result.GetName(), Name: result.GetName(), WallMs: uint64(result.GetWallMs())}
	switch result.GetOutcome().(type) {
	case *testrunv1.TestRunTestResult_Passed:
		out.Outcome = &zettelv1.MergeRunTest_Passed{Passed: &zettelv1.MergeRunTestPassed{}}
	case *testrunv1.TestRunTestResult_Skipped:
		out.Outcome = &zettelv1.MergeRunTest_Skipped{Skipped: &zettelv1.MergeRunTestSkipped{}}
	default:
		// A RESULT THAT IS NEITHER A PASS NOR A SKIP FAILED, an older
		// runner's unset failure included.
		failure := &zettelv1.MergeRunTestFailed{}
		switch text := result.GetFailed().GetText(); {
		case text != nil:
			failure.Shown = &zettelv1.MergeRunTestFailed_Own{Own: &zettelv1.MergeRunTestOwnOutput{
				Text: text.GetText(), OmittedBytes: text.GetCut().GetOmittedBytes(),
			}}
		case unitTail != "":
			failure.Shown = &zettelv1.MergeRunTestFailed_Unit{Unit: &zettelv1.MergeRunUnitOutput{UnitId: unit, Text: unitTail}}
		default:
			failure.Shown = &zettelv1.MergeRunTestFailed_None{None: &zettelv1.MergeRunTestNoOutput{}}
		}
		out.Outcome = &zettelv1.MergeRunTest_Failed{Failed: failure}
	}
	return out
}
