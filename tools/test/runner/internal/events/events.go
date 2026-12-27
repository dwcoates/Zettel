// Package events writes what a run reports, as testrun.v1.TestRunEvent
// messages, length-delimited, to the stream the caller handed the run (the
// daemon's pipe, --events-fd): the plan, each unit's verdict with the tests it
// ran, and how the run ended, or why it could not run.
//
// THE STREAM IS TYPED, NEVER PARSED. The daemon relays these messages to the
// agent that asked; nothing reads the run's log text to learn its verdicts.
package events

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protodelim"

	testrunv1 "zettel/proto/testrun/v1"

	"zettel/testrun/internal/outtail"
	"zettel/testrun/internal/ramdisk"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/seats"
	"zettel/testrun/internal/unitout"
)

// TailBytes bounds how much of a failed unit's output its event carries; the
// run's log holds all of it.
const TailBytes = outtail.Bytes

// Emitter writes a run's events to one stream.
//
// A unit's hold on the host's cores runs beside the run's own loop, so its
// CPU wait is stated from another goroutine: every write is one at a time.
type Emitter struct {
	mu  sync.Mutex
	w   io.Writer
	log *run.Log
	// broken is set once a write fails: the reader is gone, so the run goes
	// on and says so once, rather than once per event.
	broken bool
}

// New is an emitter writing to w, stating a failed write on log.
func New(w io.Writer, log *run.Log) *Emitter { return &Emitter{w: w, log: log} }

func (e *Emitter) write(ev *testrunv1.TestRunEvent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.broken {
		return
	}
	if _, err := protodelim.MarshalTo(e.w, ev); err != nil {
		e.broken = true
		e.log.Errorf("the run's events could not be written, so whoever asked for this run hears nothing more of it; the run goes on: %v", err)
	}
}

// Planned states the units the run will run, and its log.
func (e *Emitter) Planned(specs []run.Spec, logPath string) {
	planned := &testrunv1.TestRunPlanned{Log: &testrunv1.TestRunLog{Path: logPath}}
	for _, s := range specs {
		planned.Units = append(planned.Units, &testrunv1.TestRunPlannedUnit{UnitId: s.ID, Suite: s.Suite})
	}
	e.write(&testrunv1.TestRunEvent{Event: &testrunv1.TestRunEvent_Planned{Planned: planned}})
}

// UnitEnded states one unit's verdict.
func (e *Emitter) UnitEnded(res run.Result, output []byte) {
	e.write(&testrunv1.TestRunEvent{Event: &testrunv1.TestRunEvent_UnitEnded{UnitEnded: UnitEndedOf(res, output)}})
}

// TestEnded states that test t of the unit SPEC ended, ahead of its unit's
// verdict. It carries no inputs digest: a batch names a test's file only once
// the file has ended, and the unit's verdict states every digest.
func (e *Emitter) TestEnded(spec run.Spec, t unitout.Test) {
	e.write(&testrunv1.TestRunEvent{Event: &testrunv1.TestRunEvent_TestEnded{TestEnded: &testrunv1.TestRunTestEnded{
		UnitId: spec.ID, Suite: spec.Suite, Test: testResultOf(t, ""),
	}}})
}

// UnitEndedOf is the event stating one unit's verdict.
func UnitEndedOf(res run.Result, output []byte) *testrunv1.TestRunUnitEnded {
	ended := &testrunv1.TestRunUnitEnded{UnitId: res.Spec.ID, Suite: res.Spec.Suite, WallMs: res.End.Sub(res.Start).Milliseconds()}
	switch res.Outcome {
	case run.Passed:
		ended.Verdict = &testrunv1.TestRunUnitEnded_Passed{Passed: &testrunv1.TestRunUnitPassed{}}
	case run.Failed:
		ended.Verdict = &testrunv1.TestRunUnitEnded_Failed{Failed: &testrunv1.TestRunUnitFailed{ExitCode: int32(res.Exit), OutputTail: strings.ToValidUTF8(outtail.OfFailure(output), "�")}}
	case run.Cancelled:
		ended.WallMs = 0
		ended.Verdict = &testrunv1.TestRunUnitEnded_Cancelled{Cancelled: &testrunv1.TestRunUnitCancelled{CancelledByUnitId: res.CancelledBy}}
	default:
		panic("events: a unit result with no outcome the runner defines")
	}
	if res.Spec.InputsDigest != "" {
		ended.InputsDigest = &res.Spec.InputsDigest
	}
	for _, t := range res.Tests {
		ended.Tests = append(ended.Tests, testResultOf(t, TestDigest(res.Spec, t)))
	}
	return ended
}

// TestDigest is the digest of the inputs test T of the unit SPEC reads
// (testrun.v1.TestRunTestResult.inputs_digest): its file's own in a batch,
// whichever batch runs it, the unit's in any other confined unit. "" for a
// test of an unconfined unit, and for a batch's test whose file the run
// cannot name.
func TestDigest(spec run.Spec, t unitout.Test) string {
	if spec.MemberDigests != nil {
		digest, member := spec.MemberDigests[t.File]
		if t.File != "" && !member {
			panic(fmt.Sprintf("events: %s's test %s names the file %s, which is no member of its batch", spec.ID, t.Name, t.File))
		}
		return digest
	}
	return spec.InputsDigest
}

func testResultOf(t unitout.Test, digest string) *testrunv1.TestRunTestResult {
	r := &testrunv1.TestRunTestResult{Name: t.Name, WallMs: int64(t.Seconds * 1000)}
	if digest != "" {
		r.InputsDigest = &digest
	}
	switch t.Outcome {
	case unitout.Pass:
		r.Outcome = &testrunv1.TestRunTestResult_Passed{Passed: &testrunv1.TestRunTestPassed{}}
	case unitout.Fail:
		r.Outcome = &testrunv1.TestRunTestResult_Failed{Failed: testFailedOf(t)}
	case unitout.Skip:
		r.Outcome = &testrunv1.TestRunTestResult_Skipped{Skipped: &testrunv1.TestRunTestSkipped{}}
	default:
		panic("events: a test with an outcome unitout does not define: " + t.Outcome)
	}
	return r
}

// testFailedOf is what a failed test's result says of its failure. Every
// reader of a runner's output gives a failed test one, so a failed test
// without is a broken reader.
func testFailedOf(t unitout.Test) *testrunv1.TestRunTestFailed {
	f := t.Failure
	if f == nil {
		panic("events: the failed test " + t.Name + " was read with no failure")
	}
	failed := &testrunv1.TestRunTestFailed{}
	if f.CutOff {
		failed.Ending = &testrunv1.TestRunTestFailed_CutOff{CutOff: &testrunv1.TestRunTestFailureCutOff{}}
	} else {
		failed.Ending = &testrunv1.TestRunTestFailed_Reported{Reported: &testrunv1.TestRunTestFailureReported{}}
	}
	why := &testrunv1.TestRunTestFailureUnattributed{}
	switch f.Why {
	case unitout.Attributed:
		text := &testrunv1.TestRunTestFailureText{Text: f.Text,
			Extent: &testrunv1.TestRunTestFailureText_Whole{Whole: &testrunv1.TestRunTestFailureTextWhole{}}}
		if f.Omitted > 0 {
			text.Extent = &testrunv1.TestRunTestFailureText_Cut{Cut: &testrunv1.TestRunTestFailureTextCut{OmittedBytes: uint64(f.Omitted)}}
		}
		failed.Failure = &testrunv1.TestRunTestFailed_Text{Text: text}
		return failed
	case unitout.NothingSaid:
		why.Reason = &testrunv1.TestRunTestFailureUnattributed_NothingSaid{NothingSaid: &testrunv1.TestRunTestFailureNothingSaid{}}
	case unitout.OnSubtests:
		why.Reason = &testrunv1.TestRunTestFailureUnattributed_OnSubtests{OnSubtests: &testrunv1.TestRunTestFailureOnSubtests{}}
	case unitout.OverUnitBudget:
		why.Reason = &testrunv1.TestRunTestFailureUnattributed_OverUnitBudget{OverUnitBudget: &testrunv1.TestRunTestFailureOverUnitBudget{}}
	default:
		panic(fmt.Sprintf("events: a test failure unattributed for no reason unitout defines: %d", f.Why))
	}
	failed.Failure = &testrunv1.TestRunTestFailed_Unattributed{Unattributed: why}
	return failed
}

// Ended states how the run ended, from every unit's result, the suites that
// could not even be planned (unplanned, one line each for a person: such a
// suite has no unit to state its failure), and the run's own failures apart
// from any unit's (runFailures, each for a person). A run with a failure of its own ended
// failed though every unit passed, so the ended state always agrees with the
// run's exit status. A profiling run names its profiles directory
// (profileDir); any other run passes "".
func (e *Emitter) Ended(results []run.Result, unplanned, runFailures []string, profileDir string) {
	var passed, failed, cancelled int32
	for _, r := range results {
		switch r.Outcome {
		case run.Passed:
			passed++
		case run.Failed:
			failed++
		case run.Cancelled:
			cancelled++
		}
	}
	failed += int32(len(unplanned))
	runFailures = slices.Concat(unplanned, runFailures)
	ended := &testrunv1.TestRunEnded{ProfileDir: profileDir}
	if failed+cancelled == 0 && len(runFailures) == 0 {
		ended.Outcome = &testrunv1.TestRunEnded_Passed{Passed: &testrunv1.TestRunEndedPassed{PassedUnits: passed}}
	} else {
		ended.Outcome = &testrunv1.TestRunEnded_Failed{Failed: &testrunv1.TestRunEndedFailed{
			FailedUnits: failed, CancelledUnits: cancelled, PassedUnits: passed, RunFailures: runFailures,
		}}
	}
	e.write(&testrunv1.TestRunEvent{Event: &testrunv1.TestRunEvent_Ended{Ended: ended}})
}

// PlannedOnly states that a plan-only run planned N units and ran none.
func (e *Emitter) PlannedOnly(n int) {
	e.write(&testrunv1.TestRunEvent{Event: &testrunv1.TestRunEvent_Ended{Ended: &testrunv1.TestRunEnded{
		Outcome: &testrunv1.TestRunEnded_Planned{Planned: &testrunv1.TestRunEndedPlanned{PlannedUnits: int32(n)}}}}})
}

// Aborted states that the run stopped before it planned: what it was asked to
// run, why it stopped, and whether the fault is the tested tree's own rather
// than the runner's.
func (e *Emitter) Aborted(selection, detail string, treeFault bool) {
	aborted := &testrunv1.TestRunAborted{Selection: selection, Detail: detail}
	if treeFault {
		aborted.TreeFault = &testrunv1.TestRunAbortedTreeFault{}
	}
	e.write(&testrunv1.TestRunEvent{Event: &testrunv1.TestRunEvent_Aborted{Aborted: aborted}})
}

// Refused states that the selection could not be run, and why.
func (e *Emitter) Refused(detail string) {
	e.write(&testrunv1.TestRunEvent{Event: &testrunv1.TestRunEvent_Refused{Refused: &testrunv1.TestRunRefused{Detail: detail}}})
}

// Dropped states the cases a rerun dropped because the tree no longer holds
// them, each with why.
func (e *Emitter) Dropped(dropped []*testrunv1.TestRunDroppedCase) {
	e.write(&testrunv1.TestRunEvent{Event: &testrunv1.TestRunEvent_Dropped{Dropped: &testrunv1.TestRunDropped{Cases: dropped}}})
}

// RefusedNothingLeft states that a rerun was refused because the tree holds
// none of its cases any more.
func (e *Emitter) RefusedNothingLeft(detail string) {
	e.write(&testrunv1.TestRunEvent{Event: &testrunv1.TestRunEvent_Refused{Refused: &testrunv1.TestRunRefused{
		Detail: detail, NothingLeft: &testrunv1.TestRunRefusedNothingLeft{}}}})
}

// WaitingForCPU states that unit id waits to start because the host is too
// busy for tests to add to.
func (e *Emitter) WaitingForCPU(id string, busyPercent float64, capPercent int) {
	e.write(&testrunv1.TestRunEvent{Event: &testrunv1.TestRunEvent_WaitingForCpu{WaitingForCpu: &testrunv1.TestRunWaitingForCpu{
		UnitId: id, BusyPercent: busyPercent, CapPercent: uint32(capPercent),
	}}})
}

// CPUWaitEnded states that unit id, which waited for the host's CPU, has its
// cores after waiting waited.
func (e *Emitter) CPUWaitEnded(id string, waited time.Duration) {
	e.write(&testrunv1.TestRunEvent{Event: &testrunv1.TestRunEvent_CpuWaitEnded{CpuWaitEnded: &testrunv1.TestRunCpuWaitEnded{
		UnitId: id, WaitedMs: waited.Milliseconds(),
	}}})
}

// WaitingForRAMDisk states that the run waits for a RAM disk, and for what.
func (e *Emitter) WaitingForRAMDisk(w ramdisk.SeatWait) {
	e.write(&testrunv1.TestRunEvent{Event: &testrunv1.TestRunEvent_WaitingForRamDisk{WaitingForRamDisk: waitingForRAMDiskOf(w)}})
}

func waitingForRAMDiskOf(w ramdisk.SeatWait) *testrunv1.TestRunWaitingForRamDisk {
	out := &testrunv1.TestRunWaitingForRamDisk{}
	switch w.Why {
	case seats.Outranked:
		out.Reason = &testrunv1.TestRunWaitingForRamDisk_Outranked{Outranked: &testrunv1.TestRunWaitingForRamDiskOutranked{}}
	case seats.InLine:
		out.Reason = &testrunv1.TestRunWaitingForRamDisk_InLine{InLine: &testrunv1.TestRunWaitingForRamDiskInLine{RunsAhead: uint32(w.Ahead)}}
	case seats.Full:
		out.Reason = &testrunv1.TestRunWaitingForRamDisk_NoRoom{NoRoom: &testrunv1.TestRunWaitingForRamDiskNoRoom{NeededMib: w.NeededMiB, CeilingMib: w.CeilingMiB}}
	case seats.Refused:
		out.Reason = &testrunv1.TestRunWaitingForRamDisk_LowMemory{LowMemory: &testrunv1.TestRunWaitingForRamDiskLowMemory{AvailableMib: w.AvailableMiB, FloorMib: w.FloorMiB}}
	default:
		panic(fmt.Sprintf("events: a run waits for a RAM disk for no reason the seats define: %d", w.Why))
	}
	for _, h := range w.Holders {
		holder := &testrunv1.TestRunRamDiskHolder{Run: &testrunv1.TestRunRamDiskHolder_ByHand{ByHand: &testrunv1.TestRunRamDiskHolderByHand{Pid: uint32(h.Pid)}}}
		if h.Workspace != "" {
			holder.Run = &testrunv1.TestRunRamDiskHolder_Workspace{Workspace: &testrunv1.TestRunRamDiskHolderWorkspace{Name: h.Workspace}}
		}
		out.Holders = append(out.Holders, holder)
	}
	return out
}

// RAMDiskWaitEnded states that the run's wait for a RAM disk is over after
// waited: with its disk, or without one because of failed.
func (e *Emitter) RAMDiskWaitEnded(waited time.Duration, failed error) {
	ended := &testrunv1.TestRunRamDiskWaitEnded{WaitedMs: waited.Milliseconds(),
		Outcome: &testrunv1.TestRunRamDiskWaitEnded_Granted{Granted: &testrunv1.TestRunRamDiskWaitEndedGranted{}}}
	if failed != nil {
		ended.Outcome = &testrunv1.TestRunRamDiskWaitEnded_Failed{Failed: &testrunv1.TestRunRamDiskWaitEndedFailed{Detail: failed.Error()}}
	}
	e.write(&testrunv1.TestRunEvent{Event: &testrunv1.TestRunEvent_RamDiskWaitEnded{RamDiskWaitEnded: ended}})
}

// Read reads the next event off r: the daemon's side of the stream.
func Read(r protodelim.Reader) (*testrunv1.TestRunEvent, error) {
	ev := &testrunv1.TestRunEvent{}
	if err := protodelim.UnmarshalFrom(r, ev); err != nil {
		return nil, err
	}
	return ev, nil
}
