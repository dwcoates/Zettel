package merge

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/protobuf/encoding/protodelim"

	"zettel/daemon/internal/mergeapi"
	testrunv1 "zettel/proto/testrun/v1"
)

func plannedEvent(suite string, units ...string) *testrunv1.TestRunEvent {
	planned := &testrunv1.TestRunPlanned{}
	for _, u := range units {
		planned.Units = append(planned.Units, &testrunv1.TestRunPlannedUnit{UnitId: u, Suite: suite})
	}
	return &testrunv1.TestRunEvent{Event: &testrunv1.TestRunEvent_Planned{Planned: planned}}
}

func passedTest(name string) *testrunv1.TestRunTestResult {
	return &testrunv1.TestRunTestResult{Name: name, WallMs: 2, Outcome: &testrunv1.TestRunTestResult_Passed{Passed: &testrunv1.TestRunTestPassed{}}}
}

func failedTestResult(name, text string) *testrunv1.TestRunTestResult {
	failed := &testrunv1.TestRunTestFailed{}
	if text != "" {
		failed.Failure = &testrunv1.TestRunTestFailed_Text{Text: &testrunv1.TestRunTestFailureText{Text: text}}
	}
	return &testrunv1.TestRunTestResult{Name: name, Outcome: &testrunv1.TestRunTestResult_Failed{Failed: failed}}
}

func unitEndedEvent(unit, suite, tail string, failed bool, tests ...*testrunv1.TestRunTestResult) *testrunv1.TestRunEvent {
	u := &testrunv1.TestRunUnitEnded{UnitId: unit, Suite: suite, WallMs: 10, Tests: tests}
	if failed {
		u.Verdict = &testrunv1.TestRunUnitEnded_Failed{Failed: &testrunv1.TestRunUnitFailed{ExitCode: 1, OutputTail: tail}}
	} else {
		u.Verdict = &testrunv1.TestRunUnitEnded_Passed{Passed: &testrunv1.TestRunUnitPassed{}}
	}
	return &testrunv1.TestRunEvent{Event: &testrunv1.TestRunEvent_UnitEnded{UnitEnded: u}}
}

func TestRunTestsOfStandsEachSuiteByItsUnits(t *testing.T) {
	cases := []struct {
		name     string
		events   []*testrunv1.TestRunEvent
		standing string
	}{
		{name: "running while a planned unit has not ended", events: []*testrunv1.TestRunEvent{plannedEvent("s", "a")}, standing: "running"},
		{name: "passed once every unit passed", events: []*testrunv1.TestRunEvent{plannedEvent("s", "a"), unitEndedEvent("a", "s", "", false, passedTest("t"))}, standing: "passed"},
		{name: "failed by a unit naming no test", events: []*testrunv1.TestRunEvent{unitEndedEvent("a", "s", "boom", true)}, standing: "failed"},
		{name: "not running once the run ended", events: []*testrunv1.TestRunEvent{plannedEvent("s", "a"), {Event: &testrunv1.TestRunEvent_Ended{Ended: &testrunv1.TestRunEnded{}}}}, standing: "passed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := runTestsOf(tc.events).GetSuites()[0]

			// Assert
			standing := map[bool]string{got.GetRunning() != nil: "running", got.GetPassed() != nil: "passed", got.GetFailed() != nil: "failed"}[true]
			if standing != tc.standing {
				t.Fatalf("standing = %q, want %q", standing, tc.standing)
			}
		})
	}
}

func TestRunTestsOfCountsTheTestsItListsFailuresFirst(t *testing.T) {
	// Arrange
	events := []*testrunv1.TestRunEvent{
		unitEndedEvent("a", "clean", "", false, passedTest("ok")),
		unitEndedEvent("b", "broken", "tail", true, passedTest("fine"), failedTestResult("bad", "why")),
	}

	// Act
	got := runTestsOf(events)

	// Assert
	first := got.GetSuites()[0]
	counts := first.GetCounts()
	if first.GetName() != "broken" || first.GetTests()[0].GetName() != "bad" || counts.GetPassed() != 1 || counts.GetFailed() != 1 || counts.GetTotal() != 2 || first.GetWallMs() != 10 {
		t.Fatalf("first suite = %v", first)
	}
}

func TestRunTestsOfReadsATestAsItEndsBeforeItsUnitDoes(t *testing.T) {
	// Arrange
	events := []*testrunv1.TestRunEvent{{Event: &testrunv1.TestRunEvent_TestEnded{TestEnded: &testrunv1.TestRunTestEnded{UnitId: "a", Suite: "s", Test: passedTest("early")}}}}

	// Act
	got := runTestsOf(events).GetSuites()[0]

	// Assert
	if len(got.GetTests()) != 1 || got.GetTests()[0].GetId() != "a early" || got.GetRunning() == nil {
		t.Fatalf("suite = %v", got)
	}
}

func TestRunTestShowsAFailureAsFarAsItWasRecorded(t *testing.T) {
	cases := []struct {
		name, text, tail, want string
	}{
		{name: "the test's own output", text: "own words", tail: "unit words", want: "own:own words"},
		{name: "else its unit's", tail: "unit words", want: "unit:unit words"},
		{name: "else nothing", want: "none:"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			failed := runTest("a", failedTestResult("t", tc.text), tc.tail).GetFailed()

			// Assert
			got := "none:"
			if own := failed.GetOwn(); own != nil {
				got = "own:" + own.GetText()
			} else if unit := failed.GetUnit(); unit != nil {
				got = "unit:" + unit.GetText()
			}
			if got != tc.want {
				t.Fatalf("shown = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReadRunEventStreamEndsAtTheRecordBeingWritten(t *testing.T) {
	// Arrange
	var body bytes.Buffer
	for range 2 {
		if _, err := protodelim.MarshalTo(&body, plannedEvent("s", "a")); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "events.log")
	if err := os.WriteFile(path, body.Bytes()[:body.Len()-1], 0o600); err != nil {
		t.Fatal(err)
	}

	// Act
	got, err := readRunEventStream(path)

	// Assert
	if err != nil || len(got) != 1 {
		t.Fatalf("events = %d, err = %v, want the one whole record", len(got), err)
	}
}

func TestRunTestsRefusesARunThatWroteNoResults(t *testing.T) {
	// Arrange: a merge's own log, with no events file beside it.
	h := newHarness(t)
	token, _ := servedLog(t, h, "lease-1", 1)

	// Act
	_, err := h.o.RunTests(context.Background(), theWorkspace, token)

	// Assert
	var refusal *RefusalError
	if !errors.As(err, &refusal) || refusal.Arm != mergeapi.ArmNoRunResults {
		t.Fatalf("err = %v, want a no_results refusal", err)
	}
}
