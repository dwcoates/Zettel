package testtimes

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zettel/logging/clock/census"
	"zettel/testrun/internal/unitout"
)

func TestTakeTarget(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		want    Target
		wantErr string
	}{
		{name: "neither set is no push", env: map[string]string{}},
		{name: "both set name the push", env: map[string]string{EnvRoot: "/m", EnvTrigger: "merge_queue"}, want: Target{Root: "/m", Trigger: "merge_queue"}},
		{name: "a root without a trigger is refused", env: map[string]string{EnvRoot: "/m"}, wantErr: "names both or neither"},
		{name: "a trigger without a root is refused", env: map[string]string{EnvTrigger: "merge_queue"}, wantErr: "names both or neither"},
		{name: "an empty root is refused", env: map[string]string{EnvRoot: "", EnvTrigger: "merge_queue"}, wantErr: "names both or neither"},
		{name: "a merge's identity rides the push", env: map[string]string{EnvRoot: "/m", EnvTrigger: "merge_queue", EnvMerge: "l1", EnvWorkspace: "w", EnvGate: "rules"},
			want: Target{Root: "/m", Trigger: "merge_queue", Merge: "l1", Workspace: "w", Gate: "rules"}},
		{name: "a run of two phases names both kinds", env: map[string]string{EnvRoot: "/m", EnvTrigger: "merge_queue", EnvMerge: "l1", EnvWorkspace: "w", EnvGate: "main", EnvGateFirst: "rules"},
			want: Target{Root: "/m", Trigger: "merge_queue", Merge: "l1", Workspace: "w", Gate: "main", GateFirst: "rules"}},
		{name: "a first phase's kind without the second's is refused", env: map[string]string{EnvRoot: "/m", EnvTrigger: "merge_queue", EnvGateFirst: "rules"}, wantErr: "both are named or neither"},
		{name: "an empty first phase's kind is refused", env: map[string]string{EnvRoot: "/m", EnvTrigger: "merge_queue", EnvMerge: "l1", EnvWorkspace: "w", EnvGate: "main", EnvGateFirst: ""}, wantErr: "both are named or neither"},
		{name: "a merge without its gate kind is refused", env: map[string]string{EnvRoot: "/m", EnvTrigger: "merge_queue", EnvMerge: "l1", EnvWorkspace: "w"}, wantErr: "names all three or none"},
		{name: "an empty workspace is refused", env: map[string]string{EnvRoot: "/m", EnvTrigger: "merge_queue", EnvMerge: "l1", EnvWorkspace: "", EnvGate: "main"}, wantErr: "names all three or none"},
		{name: "an identity with no push is refused", env: map[string]string{EnvMerge: "l1", EnvWorkspace: "w", EnvGate: "main"}, wantErr: "names no push"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			t.Setenv(EnvRoot, "")
			t.Setenv(EnvTrigger, "")
			os.Unsetenv(EnvRoot)
			os.Unsetenv(EnvTrigger)
			for _, name := range []string{EnvMerge, EnvWorkspace, EnvGate, EnvGateFirst} {
				t.Setenv(name, "")
				os.Unsetenv(name)
			}
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			// Act
			got, err := TakeTarget()

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("TakeTarget = %v, %v; want an error saying %q", got, err, tt.wantErr)
				}
			} else if err != nil || got != tt.want {
				t.Fatalf("TakeTarget = %+v, %v; want %+v", got, err, tt.want)
			}
			_, root := os.LookupEnv(EnvRoot)
			_, trigger := os.LookupEnv(EnvTrigger)
			_, merge := os.LookupEnv(EnvMerge)
			_, workspace := os.LookupEnv(EnvWorkspace)
			_, gate := os.LookupEnv(EnvGate)
			_, gateFirst := os.LookupEnv(EnvGateFirst)
			if root || trigger || merge || workspace || gate || gateFirst {
				t.Fatalf("the environment still names the push, so a unit would inherit it")
			}
		})
	}
}

func TestOfFirstPhaseCarriesTheFirstPhasesKind(t *testing.T) {
	// Arrange
	both := Target{Root: "/m", Trigger: "merge_queue", Merge: "l1", Workspace: "w", Gate: "main", GateFirst: "rules"}

	// Act
	got := both.OfFirstPhase()

	// Assert
	want := Target{Root: "/m", Trigger: "merge_queue", Merge: "l1", Workspace: "w", Gate: "rules"}
	if got != want || both.Gate != "main" {
		t.Fatalf("OfFirstPhase() = %+v (of %+v), want %+v", got, both, want)
	}
}

func TestEncodeStampsEverySampleWithTheTriggerAndTheRunsEnd(t *testing.T) {
	// Arrange
	at := time.UnixMilli(1_700_000_000_123)

	// Act
	got := string(Encode(Report{
		Tests: []unitout.Test{
			{Suite: "webapp", Name: `a > says "hi"\n`, Outcome: unitout.Pass, Seconds: 0.5},
			{Suite: "webapp", Name: "b", Outcome: unitout.Pass, Seconds: 2, CPU: 0.75, HasCPU: true, Processes: 1.5},
			{Suite: "daemon", Name: "c", Outcome: unitout.Pass, Seconds: 1, LogRecords: 42, HasLogRecords: true},
		},
		Suites:     []Suite{{Name: "webapp", Outcome: unitout.Pass, Seconds: 12, Batching: "max30-min8"}},
		Units:      []Unit{{Suite: "webapp", ID: "webapp#00", Outcome: unitout.Fail, Wall: 3, CPU: 2.5, MaxRSSBytes: 1048576, BlockReads: 7, BlockWrites: 9}},
		Run:        &Run{Seconds: 95.5, PredictedSeconds: 80, Outcome: unitout.Fail},
		SuiteUnits: []SuiteUnits{{Suite: "webapp", Run: 15, Reused: 2, Batching: "max30-min8"}},
		Batching:   "ert=max48-min12,webapp=max30-min8",
	}, "merge_queue", at))

	// Assert
	unit := `{suite="webapp",unit="webapp#00",outcome="fail",trigger="merge_queue"}`
	run := `{outcome="fail",trigger="merge_queue",batching="ert=max48-min12,webapp=max30-min8"}`
	want := `zettel_test_seconds{suite="webapp",test="a > says \"hi\"\\n",outcome="pass",trigger="merge_queue"} 0.5 1700000000123` + "\n" +
		`zettel_test_seconds{suite="webapp",test="b",outcome="pass",trigger="merge_queue"} 2 1700000000123` + "\n" +
		`zettel_test_cpu_seconds{suite="webapp",test="b",outcome="pass",trigger="merge_queue"} 0.75 1700000000123` + "\n" +
		`zettel_test_processes_started{suite="webapp",test="b",outcome="pass",trigger="merge_queue"} 1.5 1700000000123` + "\n" +
		`zettel_test_seconds{suite="daemon",test="c",outcome="pass",trigger="merge_queue"} 1 1700000000123` + "\n" +
		`zettel_test_log_records{suite="daemon",test="c",outcome="pass",trigger="merge_queue"} 42 1700000000123` + "\n" +
		`zettel_test_suite_seconds{suite="webapp",outcome="pass",trigger="merge_queue",batching="max30-min8"} 12 1700000000123` + "\n" +
		`zettel_test_run_seconds` + run + ` 95.5 1700000000123` + "\n" +
		`zettel_test_run_predicted_seconds` + run + ` 80 1700000000123` + "\n" +
		`zettel_test_run_idle_capacity_seconds` + run + ` 0 1700000000123` + "\n" +
		`zettel_test_run_cpu_seconds` + run + ` 2.5 1700000000123` + "\n" +
		`zettel_test_suite_units{suite="webapp",state="run",trigger="merge_queue",batching="max30-min8"} 15 1700000000123` + "\n" +
		`zettel_test_suite_units{suite="webapp",state="reused",trigger="merge_queue",batching="max30-min8"} 2 1700000000123` + "\n" +
		`zettel_test_unit_wall_seconds` + unit + ` 3 1700000000123` + "\n" +
		`zettel_test_unit_cpu_seconds` + unit + ` 2.5 1700000000123` + "\n" +
		`zettel_test_unit_max_rss_bytes` + unit + ` 1048576 1700000000123` + "\n" +
		`zettel_test_unit_block_reads` + unit + ` 7 1700000000123` + "\n" +
		`zettel_test_unit_block_writes` + unit + ` 9 1700000000123` + "\n"
	if got != want {
		t.Fatalf("Encode =\n%s\nwant\n%s", got, want)
	}
}

func TestEncodeLabelsTheRunSeriesWithTheMergeEntryAndSumsTheRunsCPU(t *testing.T) {
	tests := []struct {
		name       string
		run        Run
		wantLabels string
	}{
		{name: "a merge's gate labels cost series with its entry", run: Run{Seconds: 10, PredictedSeconds: 8, Outcome: unitout.Pass, Merge: "l\"1", Workspace: "ws-one", Gate: "rerun"},
			wantLabels: `,merge="l\"1",workspace="ws-one",gate="rerun"`},
		{name: "a run outside a gate carries no entry labels", run: Run{Seconds: 10, PredictedSeconds: 8, Outcome: unitout.Pass}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			at := time.UnixMilli(1_700_000_000_123)
			report := Report{
				Units:    []Unit{{Suite: "a", ID: "a#00", Outcome: unitout.Pass, CPU: 1.5}, {Suite: "b", ID: "b#00", Outcome: unitout.Pass, CPU: 2.25}},
				Run:      &tt.run,
				Batching: "b",
			}
			base := `{outcome="pass",trigger="merge_queue",batching="b"`

			// Act
			got := string(Encode(report, "merge_queue", at))

			// Assert
			for _, name := range []string{RunSeriesName, RunPredictedSeriesName} {
				if !strings.Contains(got, name+base+tt.wantLabels+"} ") {
					t.Errorf("%s lacks the labels %q in:\n%s", name, tt.wantLabels, got)
				}
			}
			if want := RunCPUSeriesName + base + tt.wantLabels + "} 3.75 1700000000123\n"; !strings.Contains(got, want) {
				t.Errorf("want the run's CPU sum line %q in:\n%s", want, got)
			}
			if want := RunIdleCapacitySeriesName + base + "} 0 "; !strings.Contains(got, want) {
				t.Errorf("want the idle capacity series unlabeled with the entry: %q in:\n%s", want, got)
			}
			if strings.Contains(got, `unit_cpu_seconds{suite="a",unit="a#00",outcome="pass",trigger="merge_queue",merge`) {
				t.Errorf("a unit series carries the merge label:\n%s", got)
			}
		})
	}
}

func TestPushSendsTheEncodedTimesToTheStore(t *testing.T) {
	// Arrange
	var body, labels string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body, labels = string(raw), strings.Join(r.URL.Query()["extra_label"], ",")
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "store.json"), []byte(`{"import_url":"`+srv.URL+`/api/v1/import/prometheus","job":"zettel"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	report := Report{Tests: []unitout.Test{{Suite: "elisp", Name: "t", Outcome: unitout.Pass, Seconds: 1}}}

	// Act
	err := Push(context.Background(), srv.Client(), Target{Root: root, Trigger: "merge_queue"}, report, time.UnixMilli(5))

	// Assert
	if err != nil || body != string(Encode(report, "merge_queue", time.UnixMilli(5))) || labels != "job=zettel,instance=testrun" {
		t.Fatalf("Push = %v; store got %q labeled %q", err, body, labels)
	}
}

func TestPushAnswersAStoreThatCannotBeReached(t *testing.T) {
	// Arrange
	root := t.TempDir()

	// Act
	err := Push(context.Background(), http.DefaultClient, Target{Root: root, Trigger: "merge_queue"}, Report{Tests: []unitout.Test{{Name: "t"}}}, time.Now())

	// Assert
	if err == nil || !strings.Contains(err.Error(), "1 test, 0 suite and 0 unit records were not pushed") {
		t.Fatalf("Push = %v, want the unpushed times named", err)
	}
}

func TestEncodeLandsEachTestsAndUnitsCPUByProgramAndPhase(t *testing.T) {
	// Arrange
	at := time.UnixMilli(1_700_000_000_123)

	// Act
	got := string(Encode(Report{
		Tests: []unitout.Test{{Suite: "daemon", Name: "TestA", Outcome: unitout.Pass, Seconds: 1, CPU: 3, HasCPU: true, Processes: 2,
			Programs: map[string]float64{ProgramTestBinary: 0.5, ProgramDaemon: 2.5}}},
		Units: []Unit{{Suite: "daemon", ID: "daemon:x#00", Outcome: unitout.Pass, Wall: 2, CPU: 4,
			Programs: map[string]float64{ProgramDaemon: 3, ProgramTestBinary: 1},
			Phases:   map[string]float64{"harness_setup": 0.25, "daemon_boot_fresh": 1.5}}},
	}, "merge_queue", at))

	// Assert: every program and phase in its own sample, sorted by label.
	test := `{suite="daemon",test="TestA",outcome="pass",trigger="merge_queue"`
	unit := `{suite="daemon",unit="daemon:x#00",outcome="pass",trigger="merge_queue"`
	for _, line := range []string{
		`zettel_test_program_cpu_seconds` + test + `,program="daemon"} 2.5 1700000000123`,
		`zettel_test_program_cpu_seconds` + test + `,program="test_binary"} 0.5 1700000000123`,
		`zettel_test_unit_program_cpu_seconds` + unit + `,program="daemon"} 3 1700000000123`,
		`zettel_test_unit_program_cpu_seconds` + unit + `,program="test_binary"} 1 1700000000123`,
		`zettel_test_unit_phase_cpu_seconds` + unit + `,phase="daemon_boot_fresh"} 1.5 1700000000123`,
		`zettel_test_unit_phase_cpu_seconds` + unit + `,phase="harness_setup"} 0.25 1700000000123`,
	} {
		if !strings.Contains(got, line+"\n") {
			t.Fatalf("Encode =\n%s\nwant a line\n%s", got, line)
		}
	}
	if i, j := strings.Index(got, `program="daemon"} 3`), strings.Index(got, `program="test_binary"} 1`); i > j {
		t.Fatalf("Encode wrote the unit's programs out of order:\n%s", got)
	}
}

func TestEncodeLandsEachUnitsTimersByKindAndSite(t *testing.T) {
	// Arrange.
	at := time.UnixMilli(1_700_000_000_123)
	unit := Unit{Suite: "daemon", ID: "daemon:x#00", Outcome: unitout.Pass, Timers: []census.Count{
		{Kind: census.After, Site: "zettel/x.(*T).wait", Fires: 3, Waited: 1500 * time.Millisecond},
		{Kind: census.Timeout, Site: "zettel/x.ask.func1", Fires: 1, Waited: 5 * time.Second},
	}}

	// Act.
	got := string(Encode(Report{Units: []Unit{unit, {Suite: "daemon", ID: "daemon:y#00", Outcome: unitout.Pass}}}, "merge_queue", at))

	// Assert: a unit no timer ran out in lands no sample.
	labels := `{suite="daemon",unit="daemon:x#00",outcome="pass",trigger="merge_queue"`
	for _, line := range []string{
		`zettel_test_unit_timer_fires` + labels + `,kind="after",site="zettel/x.(*T).wait"} 3 1700000000123`,
		`zettel_test_unit_timer_seconds` + labels + `,kind="after",site="zettel/x.(*T).wait"} 1.5 1700000000123`,
		`zettel_test_unit_timer_fires` + labels + `,kind="timeout",site="zettel/x.ask.func1"} 1 1700000000123`,
		`zettel_test_unit_timer_seconds` + labels + `,kind="timeout",site="zettel/x.ask.func1"} 5 1700000000123`,
	} {
		if !strings.Contains(got, line+"\n") {
			t.Fatalf("Encode =\n%s\nwant a line\n%s", got, line)
		}
	}
	if n := strings.Count(got, "zettel_test_unit_timer_"); n != 4 {
		t.Fatalf("Encode wrote %d timer samples, want 4:\n%s", n, got)
	}
}

func TestEncodeLandsEachUnitsAdmissionAndCompletionGap(t *testing.T) {
	// Arrange
	at := time.UnixMilli(1_700_000_000_123)

	// Act
	got := string(Encode(Report{
		Units: []Unit{
			{Suite: "daemon", ID: "daemon:a#00", Outcome: unitout.Pass,
				Admission:     &Admission{Wait: 2.5, IdleGap: 1.25, HasIdleGap: true, Holds: map[string]int{"ramp": 2, "target": 1}, Held: map[string]float64{"ramp": 1.5, "target": 0.75}},
				CompletionGap: &CompletionGap{Seconds: 0.4, AdmittedSuite: "webapp"}},
			{Suite: "daemon", ID: "daemon:b#00", Outcome: unitout.Pass, Admission: &Admission{Wait: 0}},
		},
		Run: &Run{Seconds: 90, Outcome: unitout.Pass, IdleCapacitySeconds: 12.5},
	}, "merge_queue", at))

	// Assert
	a := `{suite="daemon",unit="daemon:a#00",outcome="pass",trigger="merge_queue"`
	b := `{suite="daemon",unit="daemon:b#00",outcome="pass",trigger="merge_queue"`
	for _, line := range []string{
		`zettel_test_completion_to_admission_seconds` + a + `,admitted_suite="webapp"} 0.4 1700000000123`,
		`zettel_test_unit_admission_wait_seconds` + a + `} 2.5 1700000000123`,
		`zettel_test_unit_admission_idle_gap_seconds` + a + `} 1.25 1700000000123`,
		`zettel_test_unit_admission_holds` + a + `,reason="ramp"} 2 1700000000123`,
		`zettel_test_unit_admission_held_seconds` + a + `,reason="ramp"} 1.5 1700000000123`,
		`zettel_test_unit_admission_holds` + a + `,reason="target"} 1 1700000000123`,
		`zettel_test_unit_admission_held_seconds` + a + `,reason="target"} 0.75 1700000000123`,
		`zettel_test_unit_admission_wait_seconds` + b + `} 0 1700000000123`,
		`zettel_test_run_idle_capacity_seconds{outcome="pass",trigger="merge_queue",batching=""} 12.5 1700000000123`,
	} {
		if !strings.Contains(got, line+"\n") {
			t.Fatalf("Encode =\n%s\nwant a line\n%s", got, line)
		}
	}
	for _, absent := range []string{
		`zettel_test_unit_admission_idle_gap_seconds` + b,
		`zettel_test_completion_to_admission_seconds` + b,
		`zettel_test_unit_admission_holds` + b,
	} {
		if strings.Contains(got, absent) {
			t.Fatalf("Encode =\n%s\nwant no sample %s", got, absent)
		}
	}
}

func TestEncodeLandsEveryGovernorDecisionAtItsOwnInstant(t *testing.T) {
	// Arrange: an unmeasured first decision, then a measured tick that held
	// two units.
	end := time.UnixMilli(1_700_000_009_000)
	first, second := time.UnixMilli(1_700_000_001_000), time.UnixMilli(1_700_000_002_000)

	// Act
	got := string(Encode(Report{Decisions: []Decision{
		{At: first, Cause: "start", Took: 0.002, Limits: "base", Target: 5.6, Ceiling: 8},
		{At: second, Cause: "tick", Took: 0.004, Since: 1, HasSince: true, Measured: true, Host: 6, Tests: 4, Ramp: 1.5, Ended: 0.5, Other: 2,
			Limits: "base", Target: 5.6, Ceiling: 8, Waiting: 2, Held: map[string]int{"ramp": 1, "behind": 1}},
	}}, "merge_queue", end))

	// Assert
	want := `zettel_test_governor_decision_seconds{cause="start",trigger="merge_queue"} 0.002 1700000001000` + "\n" +
		`zettel_test_governor_limit_cores{bound="target",limits="base",trigger="merge_queue"} 5.6 1700000001000` + "\n" +
		`zettel_test_governor_limit_cores{bound="ceiling",limits="base",trigger="merge_queue"} 8 1700000001000` + "\n" +
		`zettel_test_governor_waiting_units{trigger="merge_queue"} 0 1700000001000` + "\n" +
		`zettel_test_governor_admitted_units{trigger="merge_queue"} 0 1700000001000` + "\n" +
		`zettel_test_governor_decision_seconds{cause="tick",trigger="merge_queue"} 0.004 1700000002000` + "\n" +
		`zettel_test_governor_decision_interval_seconds{cause="tick",trigger="merge_queue"} 1 1700000002000` + "\n" +
		`zettel_test_governor_load_cores{part="host",trigger="merge_queue"} 6 1700000002000` + "\n" +
		`zettel_test_governor_load_cores{part="tests",trigger="merge_queue"} 4 1700000002000` + "\n" +
		`zettel_test_governor_load_cores{part="ramp",trigger="merge_queue"} 1.5 1700000002000` + "\n" +
		`zettel_test_governor_load_cores{part="ended",trigger="merge_queue"} 0.5 1700000002000` + "\n" +
		`zettel_test_governor_load_cores{part="other",trigger="merge_queue"} 2 1700000002000` + "\n" +
		`zettel_test_governor_limit_cores{bound="target",limits="base",trigger="merge_queue"} 5.6 1700000002000` + "\n" +
		`zettel_test_governor_limit_cores{bound="ceiling",limits="base",trigger="merge_queue"} 8 1700000002000` + "\n" +
		`zettel_test_governor_waiting_units{trigger="merge_queue"} 2 1700000002000` + "\n" +
		`zettel_test_governor_admitted_units{trigger="merge_queue"} 0 1700000002000` + "\n" +
		`zettel_test_governor_held_units{reason="behind",trigger="merge_queue"} 1 1700000002000` + "\n" +
		`zettel_test_governor_held_units{reason="ramp",trigger="merge_queue"} 1 1700000002000` + "\n" +
		`zettel_test_governor_decisions{cause="start",trigger="merge_queue"} 1 1700000009000` + "\n" +
		`zettel_test_governor_decisions{cause="tick",trigger="merge_queue"} 1 1700000009000` + "\n"
	if got != want {
		t.Fatalf("Encode =\n%s\nwant\n%s", got, want)
	}
}

func TestEncodeLandsTheCoreBudgetInPlaceOfTheLimitsOfAGovernorTurnedOff(t *testing.T) {
	// Arrange
	at := time.UnixMilli(1_700_000_001_000)

	// Act
	got := string(Encode(Report{Decisions: []Decision{{At: at, Cause: "tick", Limits: "off", Target: 16, Ceiling: 16, Budget: 12}}}, "merge_queue", at))

	// Assert
	want := `zettel_test_governor_limit_cores{bound="budget",limits="off",trigger="merge_queue"} 12 1700000001000` + "\n"
	if !strings.Contains(got, want) || strings.Count(got, "zettel_test_governor_limit_cores{") != 1 {
		t.Fatalf("Encode =\n%s\nwant the one limit\n%s", got, want)
	}
}

func TestEncodeLandsHowTheTestsUsedTheCoresInEachPartOfTheRun(t *testing.T) {
	// Arrange: the governor's journal told of the tests and not of the plan.
	report := Report{Batching: "one", Run: &Run{Outcome: "pass", Merge: "m1", CoreUses: []CoreUse{
		{Part: "planning", Seconds: 40.5},
		{Part: "tests", Seconds: 180, Known: true, Budget: 12, Tests: 11.5, UnderHalf: 0.02},
	}}}

	// Act
	got := string(Encode(report, "merge_queue", time.UnixMilli(1_700_000_000_123)))

	// Assert
	labels := func(part string) string {
		return `{part="` + part + `",outcome="pass",trigger="merge_queue",batching="one"`
	}
	want := "zettel_test_run_part_seconds" + labels("planning") + "} 40.5 1700000000123\n" +
		"zettel_test_run_part_seconds" + labels("tests") + "} 180 1700000000123\n" +
		"zettel_test_run_part_cores" + labels("tests") + `,of="budget"} 12 1700000000123` + "\n" +
		"zettel_test_run_part_cores" + labels("tests") + `,of="tests"} 11.5 1700000000123` + "\n" +
		"zettel_test_run_part_under_half_ratio" + labels("tests") + "} 0.02 1700000000123\n"
	var parts string
	for line := range strings.Lines(got) {
		if strings.HasPrefix(line, "zettel_test_run_part_") {
			parts += line
		}
	}
	if parts != want {
		t.Fatalf("the parts' samples =\n%s\nwant\n%s", parts, want)
	}
}

func TestNumFormatsASampleValueAtItsShortestExactForm(t *testing.T) {
	cases := []struct {
		name string
		v    float64
		want string
	}{
		{name: "a whole number has no point", v: 95, want: "95"},
		{name: "a fraction keeps its digits", v: 0.004, want: "0.004"},
		{name: "a large value is in exponent form", v: 1.5e21, want: "1.5e+21"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := num(tc.v)

			// Assert
			if got != tc.want {
				t.Fatalf("num(%v) = %q; want %q", tc.v, got, tc.want)
			}
		})
	}
}

func TestEncodeRecordsNoSampleOfAnUntimedCase(t *testing.T) {
	// Arrange
	report := Report{Tests: []unitout.Test{
		{Suite: "h", Name: "a case", Outcome: unitout.Fail, Untimed: true},
		{Suite: "h", Name: "a group", Outcome: unitout.Pass, Seconds: 1},
	}}

	// Act
	got := string(Encode(report, "local", time.UnixMilli(5)))

	// Assert
	if strings.Contains(got, `test="a case"`) || !strings.Contains(got, `test="a group"`) {
		t.Fatalf("encoded:\n%s", got)
	}
}
