package merge

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"zettel/daemon/internal/dlog"

	"zettel/testrun/gatephases"
)

// THE TWO PHASES ARE ONE START OF THE SCRIPT wherever the tree's script takes
// one: the runner holds the rest back until every rule suite has passed, and
// plans it meanwhile, so nothing sits idle between the two. A script from
// before that (a merge into a parent's branch may gate an older tree) is
// started once for each phase. Which form a tree has is read from the tree
// before anything starts (gatephases.Accepts), and never found out by trying.
//
// docs/investigations/2026-12-24-one-runner-for-both-gate-phases.md.

// gateStart is one start of the gate's script: the suites it runs, and those
// of them it runs First, holding the others back until they pass. A start
// with no First runs its suites as one phase.
type gateStart struct {
	SuiteSelection
	First []string
}

// flags are the start's arguments to the script.
func (s gateStart) flags() []string {
	var flags []string
	// The FULL selection of one phase passes no narrowing: running everything
	// is the script's own default, and a repository whose script knows no
	// --suites flag is never handed one. A start of both phases names its
	// suites even so (a script that takes --first takes --suites), so a tree
	// whose roster lacks one refuses the run, never passing it unrun.
	if !s.Full || len(s.First) > 0 {
		flags = append(flags, "--suites", strings.Join(s.Suites, ","))
	}
	if len(s.First) > 0 {
		flags = append(flags, gatephases.Flag, strings.Join(s.First, ","))
	}
	return flags
}

// rest are the suites the start holds back until its First ones pass.
func (s gateStart) rest() []string {
	var rest []string
	for _, suite := range s.Suites {
		if !slices.Contains(s.First, suite) {
			rest = append(rest, suite)
		}
	}
	return rest
}

// gateStarts answers the starts of SCRIPT the gate of SELECTION takes: one,
// unless it has two phases and SCRIPT cannot hold the second back itself.
func gateStarts(selection SuiteSelection, rules []string, script string) ([]gateStart, error) {
	phases := rulesFirst(selection, rules)
	if len(phases) == 1 {
		return []gateStart{{SuiteSelection: phases[0]}}, nil
	}
	stages, err := gatephases.Accepts(script, gatephases.Flag)
	if err != nil {
		return nil, fmt.Errorf("merge: which form of the gate %s takes: %w", script, err)
	}
	if stages {
		return []gateStart{{SuiteSelection: selection, First: phases[0].Suites}}, nil
	}
	return []gateStart{{SuiteSelection: phases[0]}, {SuiteSelection: phases[1]}}, nil
}

// gateScript is the script ARGV, a tree's test command, runs: its last
// element (TestCommandFor).
func gateScript(argv []string) string { return argv[len(argv)-1] }

// staleGate answers why the gate this record holds cannot be gone on with as
// STARTS, the gate that would run now, and nothing when it can.
//
// A RECORDED RUN COUNTS FOR THE SUITES IT WAS STARTED WITH, AND NO OTHERS. The
// daemon that resumes a gate may select suites by other rules, know another
// roster, or start another form than the one that recorded it; a pass taken by
// phase number alone could then count for a suite that never ran. A record
// that does not say what its run was started with (a daemon's from before
// these fields) counts for none.
func (d *progressDoc) staleGate(starts []gateStart) string {
	if d.GatePhase >= len(starts) {
		return fmt.Sprintf("its record stands at phase %d, and the gate now has %d", d.GatePhase, len(starts))
	}
	if d.GatePhase > 0 && !slices.Equal(d.GatePassed, starts[d.GatePhase-1].Suites) {
		return fmt.Sprintf("the suites recorded as passed (%s) are not those the gate runs first now (%s)",
			strings.Join(d.GatePassed, ","), strings.Join(starts[d.GatePhase-1].Suites, ","))
	}
	start := starts[d.GatePhase]
	if d.TestRun != "" && (!slices.Equal(d.TestRunSuites, start.Suites) || !slices.Equal(d.TestRunFirst, start.First)) {
		return fmt.Sprintf("its run was started with suites (%s), first (%s), and the gate now starts one with (%s), first (%s)",
			strings.Join(d.TestRunSuites, ","), strings.Join(d.TestRunFirst, ","), strings.Join(start.Suites, ","), strings.Join(start.First, ","))
	}
	return ""
}

// resumedStart answers which of STARTS the gate goes on from: the one its
// record names while that record still stands for STARTS and the run's log
// still holds what the earlier start wrote, and the first otherwise. A gate
// just opened stands at its first and records no run, so it goes on from
// there.
func (r *run) resumedStart(ctx context.Context, round tabRound, log testLog, starts []gateStart, checkpoint func(phase int) error) (int, error) {
	r.mu.Lock()
	doc := r.prog
	r.mu.Unlock()
	why := doc.staleGate(starts)
	if why == "" && doc.GatePhase == 0 {
		return 0, nil
	}
	size, err := logSize(log.path)
	if err != nil {
		return 0, err
	}
	if why == "" {
		if doc.GateLog != nil && size >= doc.GateLog.Phase {
			return doc.GatePhase, nil
		}
		why = "the run's log no longer holds the gate's earlier phase"
	}
	r.o.log(ctx, r.ws).Info("daemon.merge.tests", "the gate's record does not stand for the gate that would run now; the gate runs again from its start in the same run", dlog.Context{
		dlog.KeyWorkspaceID: string(r.ws), "round": round.n, "phase": doc.GatePhase, "why": why, "archive": log.path, "log_bytes": size})
	r.retireTestRun(ctx, "the gate runs again from its start")
	r.setGateLog(size, size)
	r.setGatePhase(0, nil)
	return 0, checkpoint(0)
}

// setGatePhase records the start the live gate runs and the suites that
// PASSED before it; the next checkpoint persists both.
func (r *run) setGatePhase(phase int, passed []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prog.GatePhase, r.prog.GatePassed = phase, passed
}

// rulesEdge follows LINE for the runner's own word that every suite the start
// runs first has passed, and records that edge once.
func (g *gateRun) rulesEdge(line string) {
	if len(g.start.First) == 0 || !gatephases.Passed(line) {
		return
	}
	g.mu.Lock()
	seen := g.rulesPassed
	g.rulesPassed = true
	g.mu.Unlock()
	if seen {
		return
	}
	g.recordRulesPassed(context.Background())
}

// sawRulesPass reports whether the run said the suites it runs first passed.
func (g *gateRun) sawRulesPass() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.rulesPassed
}

// recordRulesPassed records the edge between the gate's phases.
func (g *gateRun) recordRulesPassed(ctx context.Context) {
	g.r.o.log(ctx, g.r.ws).Info("daemon.merge.tests", "the merge's rule suites passed; the rest of its suites run in the same run", dlog.Context{
		dlog.KeyWorkspaceID: string(g.r.ws), "round": g.round.n, "archive": g.log.path, "total_seconds": g.since()})
}

// recordRestNotRun records that RULES did not pass, so REST does not run.
func (g *gateRun) recordRestNotRun(ctx context.Context, rules, rest []string) {
	g.r.o.log(ctx, g.r.ws).Info("daemon.merge.tests", "the merge's rule suites did not pass, so the rest of its suites do not run", dlog.Context{
		dlog.KeyWorkspaceID: string(g.r.ws), "round": g.round.n, "rule_suites": strings.Join(rules, ","),
		"not_run": strings.Join(rest, ","), "archive": g.log.path})
}
