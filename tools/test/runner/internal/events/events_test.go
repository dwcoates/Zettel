package events

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	testrunv1 "zettel/proto/testrun/v1"

	"zettel/testrun/internal/ramdisk"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/sched"
	"zettel/testrun/internal/seats"
	"zettel/testrun/internal/unitout"
	"zettel/testrun/seatwait"
)

func readAll(t *testing.T, buf *bytes.Buffer) []*testrunv1.TestRunEvent {
	t.Helper()
	var out []*testrunv1.TestRunEvent
	for {
		ev, err := Read(buf)
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, ev)
	}
}

func result(id string, outcome run.Outcome, tests ...unitout.Test) run.Result {
	start := time.Unix(100, 0)
	return run.Result{Spec: run.Spec{Unit: sched.Unit{ID: id, Suite: "s"}}, Outcome: outcome, Exit: 3, Start: start, End: start.Add(1500 * time.Millisecond), Tests: tests, CancelledBy: "dep"}
}

func TestTheEventsOfARunReadBackInOrder(t *testing.T) {
	// Arrange
	var buf bytes.Buffer
	e := New(&buf, &run.Log{Out: io.Discard, Err: io.Discard, Now: time.Now})

	// Act
	e.Planned([]run.Spec{{Unit: sched.Unit{ID: "u1", Suite: "s"}}}, "/tmp/run.log")
	e.UnitEnded(result("u1", run.Passed, unitout.Test{Name: "TestA", Outcome: unitout.Pass, Seconds: 0.25}), nil)
	e.Ended([]run.Result{result("u1", run.Passed)}, nil, nil, "")

	// Assert
	evs := readAll(t, &buf)
	if len(evs) != 3 {
		t.Fatalf("events = %v, want planned, unit_ended, ended", evs)
	}
	if p := evs[0].GetPlanned(); p.GetLog().GetPath() != "/tmp/run.log" || p.GetUnits()[0].GetUnitId() != "u1" {
		t.Fatalf("planned = %v", p)
	}
	if u := evs[1].GetUnitEnded(); u.GetPassed() == nil || u.GetWallMs() != 1500 || u.GetTests()[0].GetName() != "TestA" || u.GetTests()[0].GetWallMs() != 250 || u.GetTests()[0].GetPassed() == nil {
		t.Fatalf("unit_ended = %v", u)
	}
	if evs[2].GetEnded().GetPassed().GetPassedUnits() != 1 {
		t.Fatalf("ended = %v, want passed with one unit", evs[2].GetEnded())
	}
}

func TestUnitEndedOf(t *testing.T) {
	cases := []struct {
		name  string
		res   run.Result
		check func(*testrunv1.TestRunUnitEnded) bool
	}{
		{name: "a failure carries its exit and output", res: result("u", run.Failed), check: func(u *testrunv1.TestRunUnitEnded) bool {
			return u.GetFailed().GetExitCode() == 3 && u.GetFailed().GetOutputTail() == "boom\n"
		}},
		{name: "a cancellation names its cause and took no time", res: result("u", run.Cancelled), check: func(u *testrunv1.TestRunUnitEnded) bool {
			return u.GetCancelled().GetCancelledByUnitId() == "dep" && u.GetWallMs() == 0
		}},
		{name: "a failed and a skipped test", res: result("u", run.Failed, unitout.Test{Name: "A", Outcome: unitout.Fail, Failure: &unitout.Failure{Text: "a broke"}}, unitout.Test{Name: "B", Outcome: unitout.Skip}), check: func(u *testrunv1.TestRunUnitEnded) bool {
			return u.GetTests()[0].GetFailed() != nil && u.GetTests()[1].GetSkipped() != nil
		}},
		{name: "a confined unit carries its inputs digest", res: digested(result("u", run.Passed), "abc"), check: func(u *testrunv1.TestRunUnitEnded) bool {
			return u.InputsDigest != nil && u.GetInputsDigest() == "abc"
		}},
		{name: "an unconfined unit carries no digest", res: result("u", run.Passed), check: func(u *testrunv1.TestRunUnitEnded) bool {
			return u.InputsDigest == nil
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := UnitEndedOf(tc.res, []byte("boom\n"))

			// Assert
			if !tc.check(got) {
				t.Fatalf("UnitEndedOf = %v", got)
			}
		})
	}
}

func TestAFailedUnitCarriesOnlyTheTailOfItsOutput(t *testing.T) {
	// Arrange
	output := strings.Repeat("early line\n", 1000) + "the failure\n"

	// Act
	got := UnitEndedOf(result("u", run.Failed), []byte(output)).GetFailed().GetOutputTail()

	// Assert
	if len(got) > TailBytes || !strings.HasSuffix(got, "the failure\n") || !strings.HasPrefix(got, "early line") {
		t.Fatalf("tail = %d bytes starting %q, want at most %d bytes from a line start to the end", len(got), got[:20], TailBytes)
	}
}

func TestEnded(t *testing.T) {
	cases := []struct {
		name        string
		results     []run.Result
		unplanned   []string
		runFailures []string
		profileDir  string
		check       func(*testrunv1.TestRunEnded) bool
	}{
		{name: "passed units pass", results: []run.Result{result("a", run.Passed), result("b", run.Passed)}, check: func(e *testrunv1.TestRunEnded) bool {
			return e.GetPassed().GetPassedUnits() == 2 && e.GetProfileDir() == ""
		}},
		{name: "a profiling run names its profiles directory", results: []run.Result{result("a", run.Passed)}, profileDir: "/logs/run.profiles", check: func(e *testrunv1.TestRunEnded) bool {
			return e.GetPassed().GetPassedUnits() == 1 && e.GetProfileDir() == "/logs/run.profiles"
		}},
		{name: "a failed profiling run names its profiles directory too", results: []run.Result{result("a", run.Failed)}, profileDir: "/logs/run.profiles", check: func(e *testrunv1.TestRunEnded) bool {
			return e.GetFailed().GetFailedUnits() == 1 && e.GetProfileDir() == "/logs/run.profiles"
		}},
		{name: "a failure and a cancellation fail", results: []run.Result{result("a", run.Failed), result("b", run.Cancelled), result("c", run.Passed)}, check: func(e *testrunv1.TestRunEnded) bool {
			f := e.GetFailed()
			return f.GetFailedUnits() == 1 && f.GetCancelledUnits() == 1 && f.GetPassedUnits() == 1
		}},
		{name: "a suite that could not be planned fails and says why", results: []run.Result{result("a", run.Passed)}, unplanned: []string{"webapp could not be planned: gone"}, runFailures: []string{"timings"}, check: func(e *testrunv1.TestRunEnded) bool {
			f := e.GetFailed()
			return f.GetFailedUnits() == 1 && slices.Equal(f.GetRunFailures(), []string{"webapp could not be planned: gone", "timings"})
		}},
		{name: "a run failure fails a run whose every unit passed", results: []run.Result{result("a", run.Passed)}, runFailures: []string{"placement: 1 file(s) are read by no suite and listed nowhere"}, check: func(e *testrunv1.TestRunEnded) bool {
			f := e.GetFailed()
			return f.GetFailedUnits() == 0 && f.GetPassedUnits() == 1 && len(f.GetRunFailures()) == 1 &&
				f.GetRunFailures()[0] == "placement: 1 file(s) are read by no suite and listed nowhere"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			var buf bytes.Buffer
			e := New(&buf, &run.Log{Out: io.Discard, Err: io.Discard, Now: time.Now})

			// Act
			e.Ended(tc.results, tc.unplanned, tc.runFailures, tc.profileDir)

			// Assert
			if got := readAll(t, &buf)[0].GetEnded(); !tc.check(got) {
				t.Fatalf("ended = %v", got)
			}
		})
	}
}

func TestRefused(t *testing.T) {
	// Arrange
	var buf bytes.Buffer
	e := New(&buf, &run.Log{Out: io.Discard, Err: io.Discard, Now: time.Now})

	// Act
	e.Refused("no suite runs it")

	// Assert
	if got := readAll(t, &buf); len(got) != 1 || got[0].GetRefused().GetDetail() != "no suite runs it" {
		t.Fatalf("events = %v", got)
	}
}

func TestAborted(t *testing.T) {
	for name, treeFault := range map[string]bool{"the runner's own failure": false, "the tree's fault": true} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			var buf bytes.Buffer
			e := New(&buf, &run.Log{Out: io.Discard, Err: io.Discard, Now: time.Now})

			// Act
			e.Aborted("ERT file test-x.el=a-test", "reuse: read src/emacs/lisp/test-x.el: no such file", treeFault)

			// Assert
			got := readAll(t, &buf)
			if len(got) != 1 || got[0].GetAborted().GetSelection() != "ERT file test-x.el=a-test" || got[0].GetAborted().GetDetail() != "reuse: read src/emacs/lisp/test-x.el: no such file" {
				t.Fatalf("events = %v, want one aborted naming the selection and its cause", got)
			}
			if stated := got[0].GetAborted().GetTreeFault() != nil; stated != treeFault {
				t.Fatalf("tree fault stated = %v, want %v", stated, treeFault)
			}
		})
	}
}

type brokenWriter struct{ writes int }

func (w *brokenWriter) Write([]byte) (int, error) { w.writes++; return 0, errors.New("broken pipe") }

func TestABrokenStreamIsSaidOnceAndTheRunGoesOn(t *testing.T) {
	// Arrange
	w := &brokenWriter{}
	var errs bytes.Buffer
	e := New(w, &run.Log{Out: io.Discard, Err: &errs, Now: time.Now})

	// Act
	e.Refused("a")
	e.Refused("b")

	// Assert
	if w.writes != 1 || strings.Count(errs.String(), "could not be written") != 1 {
		t.Fatalf("writes = %d, errors = %q; want one attempt and one error", w.writes, errs.String())
	}
}

func TestACPUWaitReadsBackAsItsTwoEvents(t *testing.T) {
	// Arrange
	var buf bytes.Buffer
	e := New(&buf, &run.Log{Out: io.Discard, Err: io.Discard, Now: time.Now})

	// Act
	e.WaitingForCPU("u1", 71.5, 65)
	e.CPUWaitEnded("u1", 2500*time.Millisecond)

	// Assert
	evs := readAll(t, &buf)
	if len(evs) != 2 {
		t.Fatalf("events = %v, want waiting_for_cpu then cpu_wait_ended", evs)
	}
	if w := evs[0].GetWaitingForCpu(); w.GetUnitId() != "u1" || w.GetBusyPercent() != 71.5 || w.GetCapPercent() != 65 {
		t.Fatalf("waiting_for_cpu = %v", w)
	}
	if e := evs[1].GetCpuWaitEnded(); e.GetUnitId() != "u1" || e.GetWaitedMs() != 2500 {
		t.Fatalf("cpu_wait_ended = %v", e)
	}
}

func TestEventsWrittenFromTwoGoroutinesReadBackWhole(t *testing.T) {
	// Arrange: a unit's CPU wait is stated beside the run's own loop.
	var buf bytes.Buffer
	e := New(&buf, &run.Log{Out: io.Discard, Err: io.Discard, Now: time.Now})
	const each = 200
	done := make(chan struct{})

	// Act
	go func() {
		for range each {
			e.WaitingForCPU("u1", 70, 65)
		}
		close(done)
	}()
	for range each {
		e.Refused("x")
	}
	<-done

	// Assert
	if got := len(readAll(t, &buf)); got != 2*each {
		t.Fatalf("read back %d events, want %d", got, 2*each)
	}
}

func TestEachTestCarriesTheDigestOfTheInputsItReads(t *testing.T) {
	batch := func(res run.Result) run.Result {
		res.Spec.InputsDigest = "batch"
		res.Spec.MemberDigests = map[string]string{"a.test.ts": "da", "b.test.ts": "db"}
		return res
	}
	cases := []struct {
		name string
		res  run.Result
		want []string
	}{
		{name: "a confined unit's tests carry its digest", res: digested(result("u", run.Passed, unitout.Test{Name: "A", Outcome: unitout.Pass}), "abc"), want: []string{"abc"}},
		{name: "a batch's tests carry their files' digests, never the batch's", res: batch(result("u", run.Failed,
			unitout.Test{Name: "a.test.ts > x", File: "a.test.ts", Outcome: unitout.Fail, Failure: &unitout.Failure{Why: unitout.NothingSaid}},
			unitout.Test{Name: "b.test.ts > y", File: "b.test.ts", Outcome: unitout.Pass})), want: []string{"da", "db"}},
		{name: "a batch's test that names no file carries no digest", res: batch(result("u", run.Failed, unitout.Test{Name: "crashed", Outcome: unitout.Fail, Failure: &unitout.Failure{Why: unitout.NothingSaid}})), want: []string{""}},
		{name: "an unconfined unit's tests carry no digest", res: result("u", run.Passed, unitout.Test{Name: "A", File: "a.test.ts", Outcome: unitout.Pass}), want: []string{""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := UnitEndedOf(tc.res, nil)

			// Assert
			var digests []string
			for _, r := range got.GetTests() {
				if r.InputsDigest != nil && r.GetInputsDigest() == "" {
					t.Fatalf("test %s carries an empty digest; an unknown one is unset", r.GetName())
				}
				digests = append(digests, r.GetInputsDigest())
			}
			if !slices.Equal(digests, tc.want) {
				t.Fatalf("digests = %q, want %q", digests, tc.want)
			}
		})
	}
}

func TestABatchsTestNamingAFileOutsideTheBatchPanics(t *testing.T) {
	// Arrange
	res := result("u", run.Passed, unitout.Test{Name: "c.test.ts > z", File: "c.test.ts", Outcome: unitout.Pass})
	res.Spec.MemberDigests = map[string]string{"a.test.ts": "da"}
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("UnitEndedOf took a test of a file outside its batch")
		}
	}()

	// Act
	UnitEndedOf(res, nil)
}

// digested is RES run under a spec confined to the inputs DIGEST.
func digested(res run.Result, digest string) run.Result {
	res.Spec.InputsDigest = digest
	return res
}

func TestAWaitForARAMDiskSaysWhatItWaitsFor(t *testing.T) {
	reading := seatwait.Reading{Holders: []seatwait.Holder{{Workspace: "fix-footer", Pid: 7}, {Pid: 8}}, AvailableMiB: 11000, CeilingMiB: 20480, FloorMiB: 10240}
	holders := []*testrunv1.TestRunRamDiskHolder{
		{Run: &testrunv1.TestRunRamDiskHolder_Workspace{Workspace: &testrunv1.TestRunRamDiskHolderWorkspace{Name: "fix-footer"}}},
		{Run: &testrunv1.TestRunRamDiskHolder_ByHand{ByHand: &testrunv1.TestRunRamDiskHolderByHand{Pid: 8}}},
	}
	cases := []struct {
		name string
		wait ramdisk.SeatWait
		want *testrunv1.TestRunWaitingForRamDisk
	}{
		{name: "a better rank", wait: ramdisk.SeatWait{Why: seats.Outranked, Reading: reading},
			want: &testrunv1.TestRunWaitingForRamDisk{Reason: &testrunv1.TestRunWaitingForRamDisk_Outranked{Outranked: &testrunv1.TestRunWaitingForRamDiskOutranked{}}, Holders: holders}},
		{name: "runs that came earlier", wait: ramdisk.SeatWait{Why: seats.InLine, Ahead: 3, Reading: reading},
			want: &testrunv1.TestRunWaitingForRamDisk{Reason: &testrunv1.TestRunWaitingForRamDisk_InLine{InLine: &testrunv1.TestRunWaitingForRamDiskInLine{RunsAhead: 3}}, Holders: holders}},
		{name: "room under the ceiling", wait: ramdisk.SeatWait{Why: seats.Full, NeededMiB: 9728, Reading: reading},
			want: &testrunv1.TestRunWaitingForRamDisk{Reason: &testrunv1.TestRunWaitingForRamDisk_NoRoom{NoRoom: &testrunv1.TestRunWaitingForRamDiskNoRoom{NeededMib: 9728, CeilingMib: 20480}}, Holders: holders}},
		{name: "memory, with no disk in use", wait: ramdisk.SeatWait{Why: seats.Refused, Reading: seatwait.Reading{AvailableMiB: 11000, FloorMiB: 10240}},
			want: &testrunv1.TestRunWaitingForRamDisk{Reason: &testrunv1.TestRunWaitingForRamDisk_LowMemory{LowMemory: &testrunv1.TestRunWaitingForRamDiskLowMemory{AvailableMib: 11000, FloorMib: 10240}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			var buf bytes.Buffer
			e := New(&buf, &run.Log{Out: io.Discard, Err: io.Discard, Now: time.Now})

			// Act
			e.WaitingForRAMDisk(tc.wait)

			// Assert
			if evs := readAll(t, &buf); len(evs) != 1 || !proto.Equal(evs[0].GetWaitingForRamDisk(), tc.want) {
				t.Fatalf("events = %v, want %v", evs, tc.want)
			}
		})
	}
}

func TestAWaitForNoKnownReasonPanics(t *testing.T) {
	// Arrange
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("a wait that is no wait was stated")
		}
	}()

	// Act
	New(io.Discard, &run.Log{Out: io.Discard, Err: io.Discard, Now: time.Now}).WaitingForRAMDisk(ramdisk.SeatWait{Why: seats.Granted})
}

func TestTheEndOfAWaitForARAMDiskSaysWhetherTheRunHasOne(t *testing.T) {
	cases := []struct {
		name   string
		failed error
		want   *testrunv1.TestRunRamDiskWaitEnded
	}{
		{name: "it has", want: &testrunv1.TestRunRamDiskWaitEnded{WaitedMs: 1500, Outcome: &testrunv1.TestRunRamDiskWaitEnded_Granted{Granted: &testrunv1.TestRunRamDiskWaitEndedGranted{}}}},
		{name: "it has not", failed: errors.New("hdiutil hung"), want: &testrunv1.TestRunRamDiskWaitEnded{WaitedMs: 1500, Outcome: &testrunv1.TestRunRamDiskWaitEnded_Failed{Failed: &testrunv1.TestRunRamDiskWaitEndedFailed{Detail: "hdiutil hung"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			var buf bytes.Buffer
			e := New(&buf, &run.Log{Out: io.Discard, Err: io.Discard, Now: time.Now})

			// Act
			e.RAMDiskWaitEnded(1500*time.Millisecond, tc.failed)

			// Assert
			if evs := readAll(t, &buf); len(evs) != 1 || !proto.Equal(evs[0].GetRamDiskWaitEnded(), tc.want) {
				t.Fatalf("events = %v, want %v", evs, tc.want)
			}
		})
	}
}

func TestTestFailedOf(t *testing.T) {
	cases := []struct {
		name    string
		failure unitout.Failure
		check   func(*testrunv1.TestRunTestFailed) bool
	}{
		{name: "a whole text the framework reported", failure: unitout.Failure{Text: "got 1"}, check: func(f *testrunv1.TestRunTestFailed) bool {
			return f.GetText().GetText() == "got 1" && f.GetText().GetWhole() != nil && f.GetReported() != nil
		}},
		{name: "a cut text says what it left out", failure: unitout.Failure{Text: "got", Omitted: 7}, check: func(f *testrunv1.TestRunTestFailed) bool {
			return f.GetText().GetCut().GetOmittedBytes() == 7 && f.GetText().GetWhole() == nil
		}},
		{name: "a test cut off", failure: unitout.Failure{Text: "killed", CutOff: true}, check: func(f *testrunv1.TestRunTestFailed) bool {
			return f.GetCutOff() != nil && f.GetReported() == nil
		}},
		{name: "a test that said nothing", failure: unitout.Failure{Why: unitout.NothingSaid}, check: func(f *testrunv1.TestRunTestFailed) bool {
			return f.GetUnattributed().GetNothingSaid() != nil && f.GetText() == nil
		}},
		{name: "a test whose subtests say why", failure: unitout.Failure{Why: unitout.OnSubtests}, check: func(f *testrunv1.TestRunTestFailed) bool {
			return f.GetUnattributed().GetOnSubtests() != nil
		}},
		{name: "a test past the unit's budget", failure: unitout.Failure{Why: unitout.OverUnitBudget}, check: func(f *testrunv1.TestRunTestFailed) bool {
			return f.GetUnattributed().GetOverUnitBudget() != nil
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := testFailedOf(unitout.Test{Name: "A", Outcome: unitout.Fail, Failure: &tc.failure})

			// Assert
			if !tc.check(got) {
				t.Fatalf("testFailedOf = %v", got)
			}
		})
	}
}

func TestTestFailedOfPanicsOnABrokenReader(t *testing.T) {
	for name, test := range map[string]unitout.Test{
		"a failed test read with no failure": {Name: "A", Outcome: unitout.Fail},
		"a reason unitout does not define":   {Name: "A", Outcome: unitout.Fail, Failure: &unitout.Failure{Why: 99}},
	} {
		t.Run(name, func(t *testing.T) {
			// Assert
			defer func() {
				if recover() == nil {
					t.Fatal("testFailedOf answered")
				}
			}()

			// Act
			testFailedOf(test)
		})
	}
}

func TestTestEndedStatesOneTestOfItsUnit(t *testing.T) {
	// Arrange
	var buf bytes.Buffer
	e := New(&buf, &run.Log{Out: io.Discard, Err: io.Discard, Now: time.Now})

	// Act
	e.TestEnded(run.Spec{Unit: sched.Unit{ID: "u1", Suite: "s"}}, unitout.Test{Name: "TestA", Outcome: unitout.Fail, Failure: &unitout.Failure{Text: "boom"}})

	// Assert
	got := readAll(t, &buf)
	if len(got) != 1 {
		t.Fatalf("events = %v, want one", got)
	}
	ev := got[0].GetTestEnded()
	if ev.GetUnitId() != "u1" || ev.GetSuite() != "s" || ev.GetTest().GetName() != "TestA" || ev.GetTest().GetFailed().GetText().GetText() != "boom" || ev.GetTest().InputsDigest != nil {
		t.Fatalf("test_ended = %v", ev)
	}
}

func TestAFailedUnitsOutputTailIsMadeValidUTF8(t *testing.T) {
	// Arrange
	var buf bytes.Buffer
	e := New(&buf, &run.Log{Out: io.Discard, Err: io.Discard, Now: time.Now})

	// Act
	e.UnitEnded(result("u", run.Failed), []byte("bad \xff byte\n"))

	// Assert
	got := readAll(t, &buf)
	if len(got) != 1 || got[0].GetUnitEnded().GetFailed().GetOutputTail() != "bad � byte\n" {
		t.Fatalf("events = %v, want the unit stated with its byte replaced", got)
	}
}
