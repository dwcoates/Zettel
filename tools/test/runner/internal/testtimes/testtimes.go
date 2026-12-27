// Package testtimes is every individual test's time in a run (unitout.Test, read
// off its unit's output) with the CPU it used, pushed to the always-on metrics
// store when the run ends.
//
// Each test is as fine as its runner reports out of the box: every `go test`
// test and subtest (its -v result line), every ERT test (its batch result
// line), every vitest test (tools/test/runner/vitest/items-reporter.mjs's tests file),
// and every harness group (its TESTRUN-ITEM line, with a TESTRUN-FAILED line for one that
// failed). A test's outcome is its own (pass, fail, skip), never its unit's.
//
// THE PUSH IS THE MERGE QUEUE'S. A run pushes only when the environment names
// a metrics root and a trigger (EnvRoot, EnvTrigger), which only the merge
// queue's gate sets (src/daemon/internal/merge gateArgv). The runner takes both
// out of its own environment before any unit starts, so a test that runs the
// runner again never pushes into the owner's store.
package testtimes

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"zettel/logging/clock"
	"zettel/logging/clock/census"
	"zettel/logging/metrics/storeimport"
	"zettel/testrun/internal/unitout"
)

// The environment the merge queue's gate names the push with.
const (
	EnvRoot    = "ZETTEL_TEST_METRICS_ROOT"
	EnvTrigger = "ZETTEL_TEST_METRICS_TRIGGER"
	// EnvMerge, EnvWorkspace and EnvGate name the merge a gate's run belongs
	// to: its lease ID, its workspace's name, and which of the merge's runs
	// this is. The merge queue's gate names all three or none.
	EnvMerge     = "ZETTEL_TEST_METRICS_MERGE"
	EnvWorkspace = "ZETTEL_TEST_METRICS_WORKSPACE"
	EnvGate      = "ZETTEL_TEST_METRICS_GATE"
	// EnvGateFirst is the kind of a two-phase run's first phase, where
	// EnvGate is its second's.
	EnvGateFirst = "ZETTEL_TEST_METRICS_GATE_FIRST"
)

// SeriesName is the gauge every test's time lands in, one sample per run.
const SeriesName = "zettel_test_seconds"

// CPUSeriesName is the gauge every test's CPU lands in, one sample per run,
// labeled as SeriesName (AttributeCPU says how a test's share is measured).
const CPUSeriesName = "zettel_test_cpu_seconds"

// ProcessesSeriesName is the gauge every test's share of the processes its
// unit started lands in, beside its CPU (AttributeCPU).
const ProcessesSeriesName = "zettel_test_processes_started"

// ProgramCPUSeriesName is the gauge every test's CPU by program lands in
// (unitout.Test.Programs), labeled as SeriesName and with the program (Program).
const ProgramCPUSeriesName = "zettel_test_program_cpu_seconds"

// LogRecordsSeriesName is the gauge every test's counted log records land in,
// for the tests whose harness counts them (unitout.Test.LogRecords).
const LogRecordsSeriesName = "zettel_test_log_records"

// SuiteSeriesName is the gauge every suite's slot time lands in, one sample
// per run.
const SuiteSeriesName = "zettel_test_suite_seconds"

// The gauges every unit's resource use lands in, one sample per run each: a
// unit is one process (a chunk of tests, a build, a harness group), the
// finest grain the kernel accounts resources at.
const (
	UnitWallSeriesName        = "zettel_test_unit_wall_seconds"
	UnitCPUSeriesName         = "zettel_test_unit_cpu_seconds"
	UnitMaxRSSSeriesName      = "zettel_test_unit_max_rss_bytes"
	UnitBlockReadsSeriesName  = "zettel_test_unit_block_reads"
	UnitBlockWritesSeriesName = "zettel_test_unit_block_writes"
	// UnitProgramCPUSeriesName is the unit's CPU by program (Unit.Programs),
	// one sample per program the unit's tree ran.
	UnitProgramCPUSeriesName = "zettel_test_unit_program_cpu_seconds"
	// UnitPhaseCPUSeriesName is the CPU the unit's harness told apart by
	// phase (Unit.Phases, testenv.PhasesOut), one sample per phase it
	// recorded.
	UnitPhaseCPUSeriesName = "zettel_test_unit_phase_cpu_seconds"
	// UnitTimerFiresSeriesName and UnitTimerSecondsSeriesName are how often a
	// timer armed at one site ran out in the unit's processes, and how long
	// those waits were together (Unit.Timers), one sample each per kind of
	// timer and site.
	UnitTimerFiresSeriesName   = "zettel_test_unit_timer_fires"
	UnitTimerSecondsSeriesName = "zettel_test_unit_timer_seconds"
)

// CompletionToAdmissionSeriesName is the gauge the time from a unit's
// completion to the governor's next admission of any unit lands in, one
// sample per run for each unit that completed while a unit waited
// (Unit.CompletionGap), labeled as the unit series and with the admitted
// unit's suite (admitted_suite; AnotherRun for another run's unit, RestOfRun
// for what else this run holds cores for).
const CompletionToAdmissionSeriesName = "zettel_test_completion_to_admission_seconds"

// AnotherRun is the admitted_suite of a unit another run on the host holds.
const AnotherRun = "(another run)"

// RestOfRun is the admitted_suite of what the reporting run admitted beside the
// units it reports: a listing of its planning, or a unit of its other phase.
const RestOfRun = "(the rest of this run)"

// The gauges a unit's admission by the CPU governor lands in, one sample per
// run each (Unit.Admission; cores.Summarize measures them).
const (
	// UnitAdmissionWaitSeriesName is from the unit's ask for core seats to
	// its admission.
	UnitAdmissionWaitSeriesName = "zettel_test_unit_admission_wait_seconds"
	// UnitAdmissionIdleGapSeriesName is from the last unit end during the
	// wait to the admission; no sample when no unit ended during it.
	UnitAdmissionIdleGapSeriesName = "zettel_test_unit_admission_idle_gap_seconds"
	// UnitAdmissionHoldsSeriesName counts the governor's decisions that held
	// the waiting unit back, labeled with each reason (cores.HoldReason).
	UnitAdmissionHoldsSeriesName = "zettel_test_unit_admission_holds"
	// UnitAdmissionHeldSeriesName is how long each reason held it.
	UnitAdmissionHeldSeriesName = "zettel_test_unit_admission_held_seconds"
)

// The gauges every CPU governor decision over the run's window lands in, one
// sample per decision stamped at its beginning (Report.Decisions), and the
// count of the window's decisions by cause, one sample per run. Every label
// set is bounded: the cause, the limits' name, a load's part, a bound and a
// hold's reason.
const (
	// GovernorDecisionSeriesName is how long each decision took, its reads
	// included, labeled with its cause.
	GovernorDecisionSeriesName = "zettel_test_governor_decision_seconds"
	// GovernorIntervalSeriesName is the time since the decision before,
	// labeled with its cause; no sample for a governor's first.
	GovernorIntervalSeriesName = "zettel_test_governor_decision_interval_seconds"
	// GovernorLoadSeriesName is the load each measured decision decided on,
	// labeled with its part (LoadParts).
	GovernorLoadSeriesName = "zettel_test_governor_load_cores"
	// GovernorLimitSeriesName is the limits in force, labeled with the
	// bound (target or ceiling, or the core budget alone while the governor is
	// off) and the limits' name.
	GovernorLimitSeriesName = "zettel_test_governor_limit_cores"
	// GovernorWaitingSeriesName is how many units waited at each decision.
	GovernorWaitingSeriesName = "zettel_test_governor_waiting_units"
	// GovernorAdmittedSeriesName is how many each decision admitted.
	GovernorAdmittedSeriesName = "zettel_test_governor_admitted_units"
	// GovernorHeldSeriesName is how many waiting units each decision held
	// back, labeled with the reason; no sample for a reason holding none.
	GovernorHeldSeriesName = "zettel_test_governor_held_units"
	// GovernorDecisionsSeriesName is how many decisions the run's window
	// held, labeled with their cause, one sample per run.
	GovernorDecisionsSeriesName = "zettel_test_governor_decisions"
)

// Decision is one CPU governor decision (cores.JournalEntry), in seconds and
// cores.
type Decision struct {
	At       time.Time
	Cause    string
	Took     float64
	Since    float64
	HasSince bool
	Measured bool
	// Host, Tests, Ramp, Ended and Other are the load's parts in cores: the
	// decision counted Tests less Ended, plus Ramp.
	Host, Tests, Ramp, Ended, Other float64
	Limits                          string
	Target, Ceiling                 float64
	// Budget is the core budget in force while the governor is off, else 0.
	Budget            float64
	Waiting, Admitted int
	// Held is how many waiting units it held back, by reason.
	Held map[string]int
}

// RunIdleCapacitySeriesName is the gauge a run's idle capacity lands in: how
// long any of its units waited while the tests' measured cores were under
// their target (Run.IdleCapacitySeconds), labeled as RunSeriesName.
const RunIdleCapacitySeriesName = "zettel_test_run_idle_capacity_seconds"

// RunCPUSeriesName is the gauge a run's CPU lands in: the sum of its units'
// CPU, labeled as RunSeriesName.
const RunCPUSeriesName = "zettel_test_run_cpu_seconds"

// The gauges how steadily the tests used their cores lands in, one sample per
// part of a run (Run.CoreUses), labeled as RunSeriesName with the part.
const (
	// RunPartSeriesName is how long the part took.
	RunPartSeriesName = "zettel_test_run_part_seconds"
	// RunPartCoresSeriesName is the average cores over it, of "budget", what
	// the tests might hold, and "tests", what they used.
	RunPartCoresSeriesName = "zettel_test_run_part_cores"
	// RunPartUnderHalfSeriesName is the share of it, 0-1, in which the tests
	// used less than half the budget.
	RunPartUnderHalfSeriesName = "zettel_test_run_part_under_half_ratio"
)

// RunSeriesName is the gauge a whole run's wall time lands in, from its
// first unit's start to its last unit's end, one sample per run;
// RunPredictedSeriesName the plan's predicted makespan beside it.
const (
	RunSeriesName          = "zettel_test_run_seconds"
	RunPredictedSeriesName = "zettel_test_run_predicted_seconds"
)

// SuiteUnitsSeriesName is the gauge every suite's unit count lands in, one
// sample per run for each state: "run" (units that ran, each a process) and
// "reused" (units a pass record let the run skip). Batching trades these:
// larger batches start fewer processes and reuse less after a change.
const SuiteUnitsSeriesName = "zettel_test_suite_units"

// The unit states SuiteUnitsSeriesName is labeled with.
const (
	UnitsRun    = "run"
	UnitsReused = "reused"
)

// Suite is one suite's time in a run.
type Suite struct {
	Name    string
	Outcome string
	Seconds float64
	// Batching names the suite's own file batching (roster.Batching.Label),
	// or Unbatched.
	Batching string
}

// Unbatched is the batching label of a suite whose files are not batched.
const Unbatched = "unbatched"

// Unit is one unit's resource use in a run.
type Unit struct {
	Suite   string
	ID      string
	Outcome string
	// Wall and CPU are seconds.
	Wall, CPU float64
	// MaxRSSBytes is the largest resident set of the unit's process or any
	// one descendant it reaped.
	MaxRSSBytes int64
	// BlockReads and BlockWrites are block I/O operations to storage.
	BlockReads, BlockWrites int64
	// Programs is the unit's CPU by program label (UnitPrograms); nil where
	// the run did not measure its tree.
	Programs map[string]float64
	// Phases is the CPU its harness told apart by phase (testenv.ReadPhases);
	// nil where it recorded none.
	Phases map[string]float64
	// Timers is what ran out in its processes, each kind and site once
	// (census.Read); nil where no timer did, or the unit counts none.
	Timers []census.Count
	// Admission is how the CPU governor admitted the unit; nil for a unit
	// the run's core seats never admitted.
	Admission *Admission
	// CompletionGap is the time from the unit's completion to the next
	// admission; nil when nothing waited as it completed.
	CompletionGap *CompletionGap
}

// CompletionGap is the time from a unit's completion to the next admission,
// and the admitted unit's suite.
type CompletionGap struct {
	Seconds       float64
	AdmittedSuite string
}

// Admission is one unit's admission, in seconds (cores.UnitAdmission).
type Admission struct {
	Wait float64
	// IdleGap is set when HasIdleGap.
	IdleGap    float64
	HasIdleGap bool
	// Holds and Held are by reason.
	Holds map[string]int
	Held  map[string]float64
}

// Run is a whole run's time: its wall time, its plan's prediction, and
// whether every suite passed.
type Run struct {
	Seconds, PredictedSeconds float64
	Outcome                   string
	// IdleCapacitySeconds is how long any of the run's units waited while
	// the tests' measured cores were under their target.
	IdleCapacitySeconds float64
	// CoreUses is how the tests used the host over each part of the run.
	CoreUses []CoreUse
	// Merge, Workspace and Gate identify the merge entry whose gate ran the
	// run (Target's): the run-level series carry them as labels. All empty
	// for a run no merge's gate started.
	Merge, Workspace, Gate string
}

// CoreUse is how every test on the host used the cores the tests might have over
// one PART of a run: planning, tests, recording, or the whole of it.
type CoreUse struct {
	Part    string
	Seconds float64
	// Known is whether the CPU governor's journal told the rest.
	Known bool
	// Budget and Tests are the average cores in force and used, and UnderHalf
	// the share of the time, 0-1, the tests used less than half of what was in
	// force.
	Budget, Tests, UnderHalf float64
}

// SuiteUnits is how many of a suite's units a run ran and reused.
type SuiteUnits struct {
	Suite       string
	Run, Reused int
	// Batching is the suite's own, as Suite.Batching.
	Batching string
}

// Report is everything one run pushes. Batching names the file batching the
// run's suites were cut under (suites.BatchingLabel); it labels the run, suite
// and unit-count series so runs under different batch sizes compare.
type Report struct {
	// Decisions are the CPU governor's over the run's window.
	Decisions  []Decision
	Tests      []unitout.Test
	Suites     []Suite
	Units      []Unit
	Run        *Run
	SuiteUnits []SuiteUnits
	Batching   string
}

// Target is where a run pushes and what ran it.
type Target struct {
	Root    string
	Trigger string
	// Merge, Workspace and Gate identify the merge entry whose gate started
	// the run: its lease ID, its workspace's name, and the gate run's kind
	// (the daemon's merge.GateRules, GateMain or GateRerun). All empty for a
	// run no merge's gate started.
	Merge, Workspace, Gate string
	// GateFirst is the kind of the first phase of a run of two (cli's
	// --first), whose second phase's is Gate; "" in a run of one.
	GateFirst string
}

// OfFirstPhase is the target of a two-phase run's first phase.
func (t Target) OfFirstPhase() Target {
	t.Gate, t.GateFirst = t.GateFirst, ""
	return t
}

// TakeTarget reads the push's target from the environment and removes its
// variables from it, so no unit inherits them. Neither set is no push (a
// zero Target); one without the other is a gate that broke its contract.
func TakeTarget() (Target, error) {
	root, hasRoot := os.LookupEnv(EnvRoot)
	trigger, hasTrigger := os.LookupEnv(EnvTrigger)
	merge, hasMerge := os.LookupEnv(EnvMerge)
	workspace, hasWorkspace := os.LookupEnv(EnvWorkspace)
	gate, hasGate := os.LookupEnv(EnvGate)
	gateFirst, hasGateFirst := os.LookupEnv(EnvGateFirst)
	for _, name := range []string{EnvRoot, EnvTrigger, EnvMerge, EnvWorkspace, EnvGate, EnvGateFirst} {
		if err := os.Unsetenv(name); err != nil {
			return Target{}, fmt.Errorf("testtimes: unset %s: %w", name, err)
		}
	}
	if hasMerge || hasWorkspace || hasGate {
		if merge == "" || workspace == "" || gate == "" {
			return Target{}, fmt.Errorf("testtimes: %s=%q, %s=%q and %s=%q: a merge's identity names all three or none", EnvMerge, merge, EnvWorkspace, workspace, EnvGate, gate)
		}
		if !hasRoot {
			return Target{}, fmt.Errorf("testtimes: %s names a merge but %s names no push", EnvMerge, EnvRoot)
		}
	}
	if hasGateFirst && (gateFirst == "" || !hasGate) {
		return Target{}, fmt.Errorf("testtimes: %s=%q names the first of two phases, with %s=%q for the second: both are named or neither", EnvGateFirst, gateFirst, EnvGate, gate)
	}
	switch {
	case !hasRoot && !hasTrigger:
		return Target{}, nil
	case root == "" || trigger == "":
		return Target{}, fmt.Errorf("testtimes: %s=%q and %s=%q: a push names both or neither", EnvRoot, root, EnvTrigger, trigger)
	}
	return Target{Root: root, Trigger: trigger, Merge: merge, Workspace: workspace, Gate: gate, GateFirst: gateFirst}, nil
}

// Enabled reports whether the run pushes.
func (t Target) Enabled() bool { return t.Root != "" }

// num formats V as a Prometheus text exposition sample value.
func num(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }

// labelValue escapes V for a Prometheus text exposition label value.
func labelValue(v string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return r.Replace(v)
}

// Encode writes REPORT as Prometheus text exposition, every sample labeled
// with TRIGGER and stamped AT.
func Encode(report Report, trigger string, at time.Time) []byte {
	var b bytes.Buffer
	ms := at.UnixMilli()
	for _, t := range report.Tests {
		if t.Untimed {
			continue
		}
		labels := fmt.Sprintf("suite=\"%s\",test=\"%s\",outcome=\"%s\",trigger=\"%s\"",
			labelValue(t.Suite), labelValue(t.Name), t.Outcome, labelValue(trigger))
		fmt.Fprintf(&b, "%s{%s} %s %d\n", SeriesName, labels, num(t.Seconds), ms)
		if t.HasCPU {
			fmt.Fprintf(&b, "%s{%s} %s %d\n", CPUSeriesName, labels, num(t.CPU), ms)
			fmt.Fprintf(&b, "%s{%s} %s %d\n", ProcessesSeriesName, labels, num(t.Processes), ms)
			for _, prog := range slices.Sorted(maps.Keys(t.Programs)) {
				fmt.Fprintf(&b, "%s{%s,program=\"%s\"} %s %d\n", ProgramCPUSeriesName, labels, labelValue(prog), num(t.Programs[prog]), ms)
			}
		}
		if t.HasLogRecords {
			fmt.Fprintf(&b, "%s{%s} %d %d\n", LogRecordsSeriesName, labels, t.LogRecords, ms)
		}
	}
	batching := labelValue(report.Batching)
	for _, s := range report.Suites {
		fmt.Fprintf(&b, "%s{suite=\"%s\",outcome=\"%s\",trigger=\"%s\",batching=\"%s\"} %s %d\n",
			SuiteSeriesName, labelValue(s.Name), s.Outcome, labelValue(trigger), labelValue(s.Batching), num(s.Seconds), ms)
	}
	if r := report.Run; r != nil {
		var runCPU float64
		for _, u := range report.Units {
			runCPU += u.CPU
		}
		for _, v := range []struct {
			name  string
			value float64
		}{{RunSeriesName, r.Seconds}, {RunPredictedSeriesName, r.PredictedSeconds}, {RunIdleCapacitySeriesName, r.IdleCapacitySeconds}, {RunCPUSeriesName, runCPU}} {
			labels := fmt.Sprintf("outcome=\"%s\",trigger=\"%s\",batching=\"%s\"", r.Outcome, labelValue(trigger), batching)
			// ONLY THE SERIES THAT ARE ABOUT THE RUN'S COST CARRY THE MERGE:
			// the idle capacity series stays as it was.
			if r.Merge != "" && v.name != RunIdleCapacitySeriesName {
				labels += fmt.Sprintf(",merge=\"%s\",workspace=\"%s\",gate=\"%s\"", labelValue(r.Merge), labelValue(r.Workspace), labelValue(r.Gate))
			}
			fmt.Fprintf(&b, "%s{%s} %s %d\n", v.name, labels, num(v.value), ms)
		}
		for _, u := range r.CoreUses {
			labels := fmt.Sprintf("part=\"%s\",outcome=\"%s\",trigger=\"%s\",batching=\"%s\"", labelValue(u.Part), r.Outcome, labelValue(trigger), batching)
			fmt.Fprintf(&b, "%s{%s} %s %d\n", RunPartSeriesName, labels, num(u.Seconds), ms)
			if !u.Known {
				continue
			}
			fmt.Fprintf(&b, "%s{%s,of=\"budget\"} %s %d\n", RunPartCoresSeriesName, labels, num(u.Budget), ms)
			fmt.Fprintf(&b, "%s{%s,of=\"tests\"} %s %d\n", RunPartCoresSeriesName, labels, num(u.Tests), ms)
			fmt.Fprintf(&b, "%s{%s} %s %d\n", RunPartUnderHalfSeriesName, labels, num(u.UnderHalf), ms)
		}
	}
	for _, su := range report.SuiteUnits {
		for _, v := range []struct {
			state string
			n     int
		}{{UnitsRun, su.Run}, {UnitsReused, su.Reused}} {
			fmt.Fprintf(&b, "%s{suite=\"%s\",state=\"%s\",trigger=\"%s\",batching=\"%s\"} %d %d\n",
				SuiteUnitsSeriesName, labelValue(su.Suite), v.state, labelValue(trigger), labelValue(su.Batching), v.n, ms)
		}
	}
	for _, u := range report.Units {
		labels := fmt.Sprintf("suite=\"%s\",unit=\"%s\",outcome=\"%s\",trigger=\"%s\"",
			labelValue(u.Suite), labelValue(u.ID), u.Outcome, labelValue(trigger))
		for _, v := range []struct {
			name  string
			value string
		}{
			{UnitWallSeriesName, num(u.Wall)},
			{UnitCPUSeriesName, num(u.CPU)},
			{UnitMaxRSSSeriesName, strconv.FormatInt(u.MaxRSSBytes, 10)},
			{UnitBlockReadsSeriesName, strconv.FormatInt(u.BlockReads, 10)},
			{UnitBlockWritesSeriesName, strconv.FormatInt(u.BlockWrites, 10)},
		} {
			fmt.Fprintf(&b, "%s{%s} %s %d\n", v.name, labels, v.value, ms)
		}
		for _, prog := range slices.Sorted(maps.Keys(u.Programs)) {
			fmt.Fprintf(&b, "%s{%s,program=\"%s\"} %s %d\n", UnitProgramCPUSeriesName, labels, labelValue(prog), num(u.Programs[prog]), ms)
		}
		for _, phase := range slices.Sorted(maps.Keys(u.Phases)) {
			fmt.Fprintf(&b, "%s{%s,phase=\"%s\"} %s %d\n", UnitPhaseCPUSeriesName, labels, labelValue(phase), num(u.Phases[phase]), ms)
		}
		for _, timer := range u.Timers {
			site := fmt.Sprintf("%s,kind=\"%s\",site=\"%s\"", labels, labelValue(string(timer.Kind)), labelValue(timer.Site))
			fmt.Fprintf(&b, "%s{%s} %d %d\n", UnitTimerFiresSeriesName, site, timer.Fires, ms)
			fmt.Fprintf(&b, "%s{%s} %s %d\n", UnitTimerSecondsSeriesName, site, num(timer.Waited.Seconds()), ms)
		}
		if c := u.CompletionGap; c != nil {
			fmt.Fprintf(&b, "%s{%s,admitted_suite=\"%s\"} %s %d\n", CompletionToAdmissionSeriesName, labels, labelValue(c.AdmittedSuite), num(c.Seconds), ms)
		}
		if a := u.Admission; a != nil {
			fmt.Fprintf(&b, "%s{%s} %s %d\n", UnitAdmissionWaitSeriesName, labels, num(a.Wait), ms)
			if a.HasIdleGap {
				fmt.Fprintf(&b, "%s{%s} %s %d\n", UnitAdmissionIdleGapSeriesName, labels, num(a.IdleGap), ms)
			}
			for _, reason := range slices.Sorted(maps.Keys(a.Holds)) {
				fmt.Fprintf(&b, "%s{%s,reason=\"%s\"} %d %d\n", UnitAdmissionHoldsSeriesName, labels, labelValue(reason), a.Holds[reason], ms)
				fmt.Fprintf(&b, "%s{%s,reason=\"%s\"} %s %d\n", UnitAdmissionHeldSeriesName, labels, labelValue(reason), num(a.Held[reason]), ms)
			}
		}
	}
	encodeDecisions(&b, report.Decisions, labelValue(trigger), ms)
	return b.Bytes()
}

// encodeDecisions writes every decision's samples, each stamped at its
// beginning, and the count of DECISIONS by cause, stamped MS.
func encodeDecisions(b *bytes.Buffer, decisions []Decision, trigger string, ms int64) {
	counts := map[string]int{}
	for _, d := range decisions {
		counts[d.Cause]++
		at := d.At.UnixMilli()
		cause := fmt.Sprintf("cause=\"%s\",trigger=\"%s\"", labelValue(d.Cause), trigger)
		fmt.Fprintf(b, "%s{%s} %s %d\n", GovernorDecisionSeriesName, cause, num(d.Took), at)
		if d.HasSince {
			fmt.Fprintf(b, "%s{%s} %s %d\n", GovernorIntervalSeriesName, cause, num(d.Since), at)
		}
		if d.Measured {
			for _, p := range []struct {
				part  string
				cores float64
			}{{"host", d.Host}, {"tests", d.Tests}, {"ramp", d.Ramp}, {"ended", d.Ended}, {"other", d.Other}} {
				fmt.Fprintf(b, "%s{part=\"%s\",trigger=\"%s\"} %s %d\n", GovernorLoadSeriesName, p.part, trigger, num(p.cores), at)
			}
		}
		type bound struct {
			bound string
			cores float64
		}
		bounds := []bound{{"target", d.Target}, {"ceiling", d.Ceiling}}
		if d.Budget > 0 {
			bounds = []bound{{"budget", d.Budget}}
		}
		for _, l := range bounds {
			fmt.Fprintf(b, "%s{bound=\"%s\",limits=\"%s\",trigger=\"%s\"} %s %d\n", GovernorLimitSeriesName, l.bound, labelValue(d.Limits), trigger, num(l.cores), at)
		}
		fmt.Fprintf(b, "%s{trigger=\"%s\"} %d %d\n", GovernorWaitingSeriesName, trigger, d.Waiting, at)
		fmt.Fprintf(b, "%s{trigger=\"%s\"} %d %d\n", GovernorAdmittedSeriesName, trigger, d.Admitted, at)
		for _, reason := range slices.Sorted(maps.Keys(d.Held)) {
			fmt.Fprintf(b, "%s{reason=\"%s\",trigger=\"%s\"} %d %d\n", GovernorHeldSeriesName, labelValue(reason), trigger, d.Held[reason], at)
		}
	}
	for _, cause := range slices.Sorted(maps.Keys(counts)) {
		fmt.Fprintf(b, "%s{cause=\"%s\",trigger=\"%s\"} %d %d\n", GovernorDecisionsSeriesName, labelValue(cause), trigger, counts[cause], ms)
	}
}

// pushBound bounds the push, so a store that does not answer cannot hold the
// run's exit.
const pushBound = 10 * time.Second

// Push sends REPORT, stamped AT, to the store under the target's root,
// labeled as the test runner's.
func Push(ctx context.Context, client *http.Client, target Target, report Report, at time.Time) error {
	ctx, cancel := clock.System{}.WithTimeout(ctx, pushBound)
	defer cancel()
	body := Encode(report, target.Trigger, at)
	if err := storeimport.Post(ctx, client, target.Root, body, "instance=testrun"); err != nil {
		return fmt.Errorf("testtimes: %d test, %d suite and %d unit records were not pushed: %w",
			len(report.Tests), len(report.Suites), len(report.Units), err)
	}
	return nil
}
