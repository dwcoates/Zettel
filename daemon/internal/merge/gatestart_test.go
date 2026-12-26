package merge

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/internal/testsclient"
	"zettel/testrun/gatephases"
	"zettel/testrun/gatesuites"
)

// ruleSuitesOfTest are the rule suites phasedGateRun's roster names, both of
// which shimChange selects.
var ruleSuitesOfTest = []string{"repo-scans", "shellcheck"}

// shimSelection is what the tested tree selects for shimChange.
func shimSelection() SuiteSelection {
	selection := gatesuites.Select(shimChange)
	return SuiteSelection{Suites: selection.Suites, Full: selection.Full, Reason: selection.Reason}
}

// scriptStages declares that the harness's test script takes --first, so a
// gate of two phases is one start of it.
func scriptStages(t *testing.T, h *harness) {
	t.Helper()
	if err := os.WriteFile(h.script+gatephases.AcceptsSuffix, []byte(gatephases.Flag+"\n"), 0o644); err != nil {
		t.Fatalf("declaring the script's flags: %v", err)
	}
}

// stagedOutput is what a run of both phases writes when its rule suites pass,
// ended by REST.
func stagedOutput(rest string) string {
	return "[zettel-tests] repo-scans: passed in 3s\n[zettel-tests] shellcheck: passed in 3s\n" +
		"[zettel-tests] " + gatephases.PassedLine(ruleSuitesOfTest, 1) + "\n" + rest
}

// stagedPass is a passing run of both phases.
var stagedPass = scriptedRun{Output: stagedOutput("[zettel-tests] shim: passed in 3s\n")}

// stagedRun answers a run whose gate has two phases that its script stages,
// scripted to answer RUNS.
func stagedRun(t *testing.T, h *harness, runs ...scriptedRun) *run {
	t.Helper()
	r := phasedGateRun(t, h, shimChange)
	scriptStages(t, h)
	h.runner.runs = append(h.runner.runs, runs...)
	return r
}

// noCheckpointWanted fails the test when the gate records a second start.
func noCheckpointWanted(t *testing.T) func(int) error {
	return func(phase int) error {
		t.Errorf("the gate recorded phase %d, want one start and no boundary", phase)
		return nil
	}
}

// flagOf answers the value of FLAG in the harness's only runner invocation.
func flagOf(t *testing.T, h *harness, flag string) string {
	t.Helper()
	h.runner.mu.Lock()
	defer h.runner.mu.Unlock()
	if len(h.runner.argv) != 1 {
		t.Fatalf("runs = %v, want one", h.runner.argv)
	}
	argv := h.runner.argv[0]
	i := slices.Index(argv, flag)
	if i < 0 || i+1 >= len(argv) {
		return ""
	}
	return argv[i+1]
}

func TestGateStarts(t *testing.T) {
	full := gatesuites.Full("all").Suites
	both := SuiteSelection{Suites: []string{"repo-scans", "shellcheck", "shim"}, Reason: "paths"}
	tests := []struct {
		name      string
		selection SuiteSelection
		accepts   string
		want      [][]string
		wantFirst []string
		wantFull  bool
	}{
		{name: "a script that stages runs both phases in one start", selection: both, accepts: "--first\n", want: [][]string{both.Suites}, wantFirst: ruleSuitesOfTest},
		{name: "a script that declares nothing is started for each phase", selection: both, want: [][]string{ruleSuitesOfTest, {"shim"}}},
		{name: "a script that declares other flags is started for each phase", selection: both, accepts: "--other\n", want: [][]string{ruleSuitesOfTest, {"shim"}}},
		{name: "a selection of one phase is one start with none first", selection: SuiteSelection{Suites: []string{"shim"}}, accepts: "--first\n", want: [][]string{{"shim"}}},
		{name: "a full selection stays full in one start", selection: SuiteSelection{Suites: full, Full: true, Reason: "all"}, accepts: "--first\n", want: [][]string{full}, wantFirst: ruleSuitesOfTest, wantFull: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			script := filepath.Join(t.TempDir(), "test-all.sh")
			if tt.accepts != "" {
				if err := os.WriteFile(script+gatephases.AcceptsSuffix, []byte(tt.accepts), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			starts, err := gateStarts(tt.selection, ruleSuitesOfTest, script)

			// Assert
			var got [][]string
			for _, start := range starts {
				got = append(got, start.Suites)
			}
			if err != nil || !slices.EqualFunc(got, tt.want, slices.Equal) {
				t.Fatalf("starts = %v, %v; want %v", got, err, tt.want)
			}
			if !slices.Equal(starts[0].First, tt.wantFirst) || starts[0].Full != tt.wantFull {
				t.Fatalf("start = %+v, want first %v, full %v", starts[0], tt.wantFirst, tt.wantFull)
			}
		})
	}
}

func TestGateStartFlags(t *testing.T) {
	tests := []struct {
		name  string
		start gateStart
		want  []string
	}{
		{name: "one phase", start: gateStart{SuiteSelection: SuiteSelection{Suites: []string{"a", "b"}}}, want: []string{"--suites", "a,b"}},
		{name: "both phases", start: gateStart{SuiteSelection: SuiteSelection{Suites: []string{"a", "b"}}, First: []string{"a"}}, want: []string{"--suites", "a,b", "--first", "a"}},
		{name: "a full selection of one phase", start: gateStart{SuiteSelection: SuiteSelection{Suites: []string{"a"}, Full: true}}},
		{name: "a full selection of both phases", start: gateStart{SuiteSelection: SuiteSelection{Suites: []string{"a", "b"}, Full: true}, First: []string{"a"}}, want: []string{"--suites", "a,b", "--first", "a"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.start.flags()

			// Assert
			if !slices.Equal(got, tt.want) {
				t.Fatalf("flags = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestStaleGate(t *testing.T) {
	one := []gateStart{{SuiteSelection: SuiteSelection{Suites: []string{"a", "b"}}, First: []string{"a"}}}
	two := []gateStart{{SuiteSelection: SuiteSelection{Suites: []string{"a"}}}, {SuiteSelection: SuiteSelection{Suites: []string{"b"}}}}
	tests := []struct {
		name   string
		doc    progressDoc
		starts []gateStart
		// want is a part of the reason, empty for a record that stands.
		want string
	}{
		{name: "a gate just opened", starts: one},
		{name: "a run of both phases", doc: progressDoc{TestRun: "r", TestRunSuites: []string{"a", "b"}, TestRunFirst: []string{"a"}}, starts: one},
		{name: "a run of the first phase", doc: progressDoc{TestRun: "r", TestRunSuites: []string{"a"}}, starts: two},
		{name: "a run of the second phase", doc: progressDoc{GatePhase: 1, GatePassed: []string{"a"}, TestRun: "r", TestRunSuites: []string{"b"}}, starts: two},
		{name: "the second phase before its run started", doc: progressDoc{GatePhase: 1, GatePassed: []string{"a"}}, starts: two},
		{name: "a record that does not say its suites", doc: progressDoc{TestRun: "r"}, starts: one, want: "its run was started with suites ()"},
		{name: "a run of other suites", doc: progressDoc{TestRun: "r", TestRunSuites: []string{"a"}, TestRunFirst: []string{"a"}}, starts: one, want: "its run was started with suites (a)"},
		{name: "a run that runs others first", doc: progressDoc{TestRun: "r", TestRunSuites: []string{"a", "b"}, TestRunFirst: []string{"b"}}, starts: one, want: "first (b)"},
		{name: "a run of the first phase alone where one start runs both", doc: progressDoc{TestRun: "r", TestRunSuites: []string{"a"}}, starts: one, want: "its run was started with suites (a)"},
		{name: "a second phase that does not say what passed", doc: progressDoc{GatePhase: 1}, starts: two, want: "the suites recorded as passed ()"},
		{name: "a second phase after other suites", doc: progressDoc{GatePhase: 1, GatePassed: []string{"c"}}, starts: two, want: "the suites recorded as passed (c)"},
		{name: "a second phase of a gate that has one", doc: progressDoc{GatePhase: 1, GatePassed: []string{"a"}}, starts: one, want: "stands at phase 1, and the gate now has 1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.doc.staleGate(tt.starts)

			// Assert
			if (got == "") != (tt.want == "") || !strings.Contains(got, tt.want) {
				t.Fatalf("staleGate() = %q, want %q in it", got, tt.want)
			}
		})
	}
}

func TestAGateOfBothPhasesStartsItsScriptOnce(t *testing.T) {
	// Arrange
	h := newHarness(t)
	r := stagedRun(t, h, stagedPass)
	round := r.openTestsRound(context.Background())

	// Act
	verdict, err := r.gatePhases(context.Background(), round, "tip", "head", noCheckpointWanted(t))

	// Assert
	if err != nil || !verdict.result.Passed || verdict.round != round.n || r.testsRound() != 1 {
		t.Fatalf("gate = %+v, %v; want a pass in the one round", verdict, err)
	}
	all := shimSelection().Suites
	if suites, first := flagOf(t, h, "--suites"), flagOf(t, h, "--first"); suites != strings.Join(all, ",") || first != strings.Join(ruleSuitesOfTest, ",") {
		t.Fatalf("--suites %s --first %s, want %v with the rule suites first", suites, first, all)
	}
	if !slices.Equal(r.prog.TestRunSuites, all) || !slices.Equal(r.prog.TestRunFirst, ruleSuitesOfTest) || r.prog.GatePhase != 0 {
		t.Fatalf("record = %+v, want what the run was started with, at phase 0", r.prog)
	}
	if n := gateRecords(h, "the merge's rule suites passed; the rest of its suites run in the same run"); n != 1 {
		t.Fatalf("the edge between the phases was recorded %d times, want once", n)
	}
	runs := runPushes(h)
	if got := standings(runs[len(runs)-1]); got["repo-scans"] != "passed" || got["shellcheck"] != "passed" || got["shim"] != "passed" {
		t.Fatalf("suites = %v, want both phases' suites settled in the one list", got)
	}
}

func TestAGateOfBothPhasesNamesBothKinds(t *testing.T) {
	tests := []struct {
		name      string
		attempt   int
		wantGate  string
		wantFirst string
		wantLog   string
	}{
		{name: "the first run", wantGate: "main", wantFirst: "rules", wantLog: "rules,main"},
		{name: "a run after a fixing attempt", attempt: 1, wantGate: "rerun", wantFirst: "rerun", wantLog: "rerun,rerun"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.o.deps.TestMetricsRoot = "/m"
			r := stagedRun(t, h, stagedPass)
			r.prog.FixAttempt = tt.attempt
			round := r.openTestsRound(context.Background())

			// Act
			_, err := r.gatePhases(context.Background(), round, "tip", "head", noCheckpointWanted(t))

			// Assert
			if err != nil {
				t.Fatalf("gate: %v", err)
			}
			args := h.metricsArgs()[0]
			if !slices.Contains(args, "ZETTEL_TEST_METRICS_GATE="+tt.wantGate) || !slices.Contains(args, "ZETTEL_TEST_METRICS_GATE_FIRST="+tt.wantFirst) {
				t.Fatalf("settings = %v, want %s, first %s", args, tt.wantGate, tt.wantFirst)
			}
			if rec := gateRecord(t, h, "started the gate's run on the test service"); rec["gate"] != tt.wantLog {
				t.Fatalf("record names %v, want %s", rec["gate"], tt.wantLog)
			}
		})
	}
}

func TestAGateOfBothPhasesFailsAsTheTwoStartsDo(t *testing.T) {
	const notRun = "the merge's rule suites did not pass, so the rest of its suites do not run"
	tests := []struct {
		name       string
		output     string
		wantFailed []string
		wantShim   string
		wantNotRun int
	}{
		{name: "a rule suite fails and the rest does not run", output: "[zettel-tests] ERROR: repo-scans failed after 4s with exit code 1\n",
			wantFailed: []string{"repo-scans"}, wantShim: "not_run", wantNotRun: 1},
		{name: "a suite of the rest fails", output: stagedOutput("[zettel-tests] ERROR: shim failed after 4s with exit code 1\n"),
			wantFailed: []string{"shim"}, wantShim: "failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			r := stagedRun(t, h, scriptedRun{Output: tt.output, Code: 1})
			round := r.openTestsRound(context.Background())

			// Act
			verdict, err := r.gatePhases(context.Background(), round, "tip", "head", noCheckpointWanted(t))

			// Assert
			if err != nil || verdict.result.Passed || verdict.broken != "" || !r.testsFailed || !slices.Equal(failedSuites(verdict.result.Suites), tt.wantFailed) {
				t.Fatalf("gate = %+v, %v; want it failed on %v", verdict, err, tt.wantFailed)
			}
			runs := runPushes(h)
			if got := standings(runs[len(runs)-1]); got["shim"] != tt.wantShim {
				t.Fatalf("suites = %v, want shim %s", got, tt.wantShim)
			}
			if n := gateRecords(h, notRun); n != tt.wantNotRun {
				t.Fatalf("%q recorded %d times, want %d", notRun, n, tt.wantNotRun)
			}
		})
	}
}

func TestAPassThatNeverSaidItsRuleSuitesPassedIsABrokenGate(t *testing.T) {
	// Arrange
	h := newHarness(t)
	r := stagedRun(t, h, scriptedRun{Output: "[zettel-tests] shim: passed in 3s\n"})
	round := r.openTestsRound(context.Background())

	// Act
	verdict, err := r.gatePhases(context.Background(), round, "tip", "head", noCheckpointWanted(t))

	// Assert
	if err != nil || !strings.Contains(verdict.broken, "never said that the suites it runs first had") {
		t.Fatalf("gate = %+v, %v; want a broken gate", verdict, err)
	}
}

func TestAGateWhoseFormCannotBeReadEndsOnTheErrorAndStartsNothing(t *testing.T) {
	// Arrange: a directory stands where the declared flags should.
	h := newHarness(t)
	r := phasedGateRun(t, h, shimChange)
	if err := os.Mkdir(h.script+gatephases.AcceptsSuffix, 0o755); err != nil {
		t.Fatal(err)
	}
	round := r.openTestsRound(context.Background())
	recorded := startedHeld(t, h)
	r.prog.TestRun = recorded

	// Act
	_, err := r.gatePhases(context.Background(), round, "tip", "head", noCheckpointWanted(t))

	// Assert
	if err == nil || !strings.Contains(err.Error(), "which form of the gate") || len(h.tests.started()) != 1 {
		t.Fatalf("gate = %v with %d runs started, want the error and the recorded run alone", err, len(h.tests.started()))
	}
	if stops := h.tests.stopped(); !slices.Equal(stops, []string{recorded}) {
		t.Fatalf("stopped %v, want the recorded run %s, which nothing watches again", stops, recorded)
	}
	runs := runPushes(h)
	if len(runs) == 0 || runs[len(runs)-1].GetSettled().GetFailed() == nil {
		t.Fatalf("pushes = %v, want the tests tab settled as failed", runs)
	}
}

func TestARunLostAfterItsRuleSuitesPassedForgetsThatTheyDid(t *testing.T) {
	// Arrange
	h := newHarness(t)
	r := stagedRun(t, h)
	g := r.newGateRun(r.openTestsRound(context.Background()), h.clock(), shimSelection().Suites)
	g.start = gateStart{SuiteSelection: shimSelection(), First: ruleSuitesOfTest}
	line := "[zettel-tests] " + gatephases.PassedLine(ruleSuitesOfTest, 1)
	g.edge(line)
	g.edge(line)
	seen := g.sawRulesPass()
	recorded := gateRecords(h, "the merge's rule suites passed")

	// Act
	g.reset(context.Background())

	// Assert
	if recorded != 1 {
		t.Fatalf("one run's edge between the phases was recorded %d times, want once", recorded)
	}
	if !seen || g.sawRulesPass() {
		t.Fatalf("saw the rule suites pass: %v, then %v after the reset; want true, then false", seen, g.sawRulesPass())
	}
}

func TestAResumedGateTakesItsRecordedRunOnlyForTheSuitesItWasStartedWith(t *testing.T) {
	all := shimSelection().Suites
	tests := []struct {
		name   string
		stages bool
		record func(d *progressDoc)
		// wantStarts counts the runs the resumed gate starts itself.
		wantStarts int
		wantWhy    string
	}{
		{name: "a run of both phases is the whole gate", stages: true,
			record: func(d *progressDoc) { d.TestRunSuites, d.TestRunFirst = all, ruleSuitesOfTest }},
		{name: "a run with other suites first is started over", stages: true,
			record: func(d *progressDoc) { d.TestRunSuites, d.TestRunFirst = all, []string{"repo-scans"} }, wantStarts: 1, wantWhy: "its run was started with"},
		{name: "a run of the rule suites alone does not pass both phases", stages: true,
			record: func(d *progressDoc) { d.TestRunSuites = ruleSuitesOfTest }, wantStarts: 1, wantWhy: "its run was started with"},
		{name: "an older daemon's record, which does not say, is started over", stages: true,
			record: func(d *progressDoc) {}, wantStarts: 1, wantWhy: "suites ()"},
		{name: "an older daemon's second phase is started over in one start", stages: true,
			record: func(d *progressDoc) { d.GatePhase = 1 }, wantStarts: 1, wantWhy: "stands at phase 1"},
		{name: "a second phase after other rule suites is started over", record: func(d *progressDoc) {
			d.GatePhase, d.GatePassed, d.TestRunSuites = 1, []string{"repo-scans"}, all
		}, wantStarts: 2, wantWhy: "the suites recorded as passed (repo-scans)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the dead daemon's run passes both phases and is played to
			// its end before any other run starts.
			h := newHarness(t)
			r := phasedGateRun(t, h, shimChange)
			if tt.stages {
				scriptStages(t, h)
			}
			h.runner.runs = append(h.runner.runs, stagedPass)
			recorded, err := h.tests.Start(context.Background(), testsclient.Spec{Dir: h.sourceD, Argv: []string{"bash", h.script}, Label: deadGateLabel})
			if err != nil {
				t.Fatalf("starting the dead daemon's run: %v", err)
			}
			if err := receiveWithin(t, watchAsync(h.tests, recorded), "the dead daemon's run ending"); err != nil {
				t.Fatalf("the dead daemon's run ended on %v", err)
			}
			for range tt.wantStarts {
				h.runner.runs = append(h.runner.runs, stagedPass)
			}
			round := r.openTestsRound(context.Background())
			r.prog.GateLog = &gateLogDoc{}
			r.prog.TestRun = recorded
			tt.record(&r.prog)

			// Act
			verdict, err := r.gatePhases(context.Background(), round, "tip", "head", noCheckpoint)

			// Assert
			if err != nil || !verdict.result.Passed || verdict.round != round.n {
				t.Fatalf("gate = %+v, %v; want a pass in the live round", verdict, err)
			}
			if got := len(h.tests.started()) - 1; got != tt.wantStarts {
				t.Fatalf("the gate started %d runs, want %d", got, tt.wantStarts)
			}
			if stopped := h.tests.stopped(); slices.Contains(stopped, recorded) != (tt.wantStarts > 0) {
				t.Fatalf("stopped %v, want the recorded run stopped only when it is not watched", stopped)
			}
			if tt.wantWhy == "" {
				return
			}
			rec := gateRecord(t, h, "the gate's record does not stand for the gate that would run now")
			if why, _ := rec["why"].(string); !strings.Contains(why, tt.wantWhy) {
				t.Fatalf("why = %q, want %q in it", why, tt.wantWhy)
			}
		})
	}
}

func TestAResumedGateWhoseLogCannotBeReadEndsOnTheError(t *testing.T) {
	// Arrange: a file stands where the log's directory should.
	h := newHarness(t)
	r := stagedRun(t, h)
	round := r.openTestsRound(context.Background())
	dir := filepath.Dir(h.o.testLog(r.lease.ID, round.n).path)
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	recorded := startedHeld(t, h)
	r.prog.GatePhase, r.prog.TestRun = 1, recorded

	// Act
	_, err := r.gatePhases(context.Background(), round, "tip", "head", noCheckpointWanted(t))

	// Assert
	if err == nil || len(h.tests.started()) != 1 {
		t.Fatalf("gate = %v with %d runs started, want the error and the recorded run alone", err, len(h.tests.started()))
	}
	if stops := h.tests.stopped(); !slices.Equal(stops, []string{recorded}) {
		t.Fatalf("stopped %v, want the recorded run %s, which nothing watches again", stops, recorded)
	}
}

// TestABatchsGateStartsItsScriptOnceOverEveryMergeOfIt covers a queue that
// lands its merges in batches: the last merge's worktree holds them all, so
// its one start answers for every path the batch changes.
func TestABatchsGateStartsItsScriptOnceOverEveryMergeOfIt(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta")
	b.h.ruleSuites = ruleSuitesOfTest
	b.git.changed = shimChange
	scriptStages(t, b.h)
	b.runner.script(b.dirs["ws-beta"], stagedPass)
	b.chooses(t, "alpha beta")

	// Act
	b.settle(t)

	// Assert
	if got := b.landed(t); !slices.Equal(got, []string{"alpha", "beta"}) || b.gates() != 1 || b.runner.ran(b.dirs["ws-beta"]) != 1 {
		t.Fatalf("landed %v after %d runs, want both after one, in the last merge's worktree", got, b.gates())
	}
	if !slices.ContainsFunc(b.git.rangesAsked, func(asked string) bool { return strings.HasPrefix(asked, "c001-base..") }) {
		t.Fatalf("the gate selected by the paths of %v, want those since the main branch's tip", b.git.rangesAsked)
	}
	rec := gateRecord(t, b.h, "the merge's test gate started")
	if rec["suites"] != strings.Join(shimSelection().Suites, ",") || rec["first"] != strings.Join(ruleSuitesOfTest, ",") {
		t.Fatalf("the gate started %v, first %v; want the batch's suites in one start with the rule suites first", rec["suites"], rec["first"])
	}
}
