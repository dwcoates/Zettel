package merge

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protodelim"

	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/mergestate"
	"zettel/logging/logsite"
	testrunv1 "zettel/proto/testrun/v1"

	"zettel/shared/dlog"
	"zettel/shared/ids"
)

// THE QUEUE'S RACES ARE FOUND BY THE DAEMON (owner ruling, 2026-11-25). A
// repair reran a gate's failing tests until they passed and ended its turn,
// so a race that failed only under the gate's load passed on its rerun and
// was never fixed: the same race failed merge after merge. A test that
// failed in a gate and then passed on the SAME inputs digest
// (testrun.v1.TestRunTestResult.inputs_digest, the test's own: its file's
// key in a batch, so a targeted rerun of it and a gate's batch agree) failed
// for no change of the code it ran, whichever merge it ran in, so the daemon records it as a race
// finding (wsm racefindings.go), and the merge queue lead is handed every open
// one at its next check (intakeBrief), and dispatches its fix as it does a
// deploy's problem.
//
// Every gate's failures are kept as candidates, and every pass a gate or a
// workspace's own run reports promotes the candidates its digest matches.
// The decision rests on the digest alone: an agent's reading of a failure
// decides nothing.

// opRaceFinding is the operation every race finding record is filed under.
const opRaceFinding = "daemon.merge.race_finding"

// The events CountRaceFinding records.
const (
	// RaceFindingNew is a test the repository held no finding of.
	RaceFindingNew = "new"
	// RaceFindingRecurred is another failure of a test already found.
	RaceFindingRecurred = "recurred"
	// RaceFindingReopened is a failure, in a gate begun after its fix's
	// deploy, of a test whose fix had deployed.
	RaceFindingReopened = "reopened"
)

// raceEvent is how PROMOTION counts.
func raceEvent(p deploystate.Promotion) string {
	switch {
	case p.New:
		return RaceFindingNew
	case p.Reopened:
		return RaceFindingReopened
	}
	return RaceFindingRecurred
}

// failedTest is one test a run failed, under the digest of its inputs.
type failedTest struct {
	ref     deploystate.RaceFindingRef
	digest  string
	failure string
}

// TestOutcomes reads a run's unit verdicts into the tests it failed and the
// tests it passed, each under the digest of the inputs it reads
// (testrun.v1.TestRunTestResult.inputs_digest), never its unit's: a batch's
// digest covers every file it ran, so it differs between runs that batch the
// file differently. A test with no digest was not confined to its inputs, or
// ran under a script older than the field, and proves nothing, so it is left
// out. A Go test is named by its top-level name: a subtest's failure fails
// its test, and a test passed only when none of its subtests failed in the
// run or was cut off. A test cut off (still running when its unit ended) is
// neither failed nor passed: it said no verdict of its own.
//
// A failed test's failure is its own text, the first of its subtests' for a Go
// test; one with no text of its own (and any result of an events file from
// before tests carried one) has its unit's output tail.
func TestOutcomes(units []*testrunv1.TestRunUnitEnded) (failed []failedTest, passed []deploystate.TestPass) {
	type key struct{ suite, test, digest string }
	failures := map[key]string{}
	tails := map[key]string{}
	var failedOrder []key
	passes := map[key]bool{}
	cut := map[key]bool{}
	var passOrder []key
	for _, u := range units {
		for _, t := range u.GetTests() {
			if t.GetInputsDigest() == "" {
				continue
			}
			k := key{suite: u.GetSuite(), test: topLevelTest(t.GetName()), digest: t.GetInputsDigest()}
			switch {
			case t.GetFailed().GetCutOff() != nil:
				cut[k] = true
			case t.GetFailed() != nil:
				if _, seen := tails[k]; !seen {
					failedOrder = append(failedOrder, k)
					tails[k] = u.GetFailed().GetOutputTail()
				}
				if failures[k] == "" {
					failures[k] = t.GetFailed().GetText().GetText()
				}
			case t.GetPassed() != nil:
				if !passes[k] {
					passOrder = append(passOrder, k)
				}
				passes[k] = true
			}
		}
	}
	for _, k := range failedOrder {
		failed = append(failed, failedTest{ref: deploystate.RaceFindingRef{Suite: k.suite, Test: k.test}, digest: k.digest, failure: cmp.Or(failures[k], tails[k])})
	}
	for _, k := range passOrder {
		if _, failedToo := tails[k]; failedToo || cut[k] {
			continue
		}
		passed = append(passed, deploystate.TestPass{Ref: deploystate.RaceFindingRef{Suite: k.suite, Test: k.test}, InputsDigest: k.digest})
	}
	return failed, passed
}

// topLevelTest is NAME's test: a Go subtest's top-level test, any other
// name itself.
func topLevelTest(name string) string {
	if strings.HasPrefix(name, "Test") {
		if top, _, sub := strings.Cut(name, "/"); sub {
			return top
		}
	}
	return name
}

// ReadRunEvents reads the unit verdicts of the testrun.v1.TestRunEvent stream
// a run wrote to PATH (tools/test/test-all.sh --events-file).
func ReadRunEvents(path string) ([]*testrunv1.TestRunUnitEnded, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("merge: open the run's events: %w", err)
	}
	defer file.Close()
	in := bufio.NewReader(file)
	var out []*testrunv1.TestRunUnitEnded
	for {
		ev := &testrunv1.TestRunEvent{}
		err := protodelim.UnmarshalFrom(in, ev)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("merge: read the run's events at %s: %w", path, err)
		}
		if u := ev.GetUnitEnded(); u != nil {
			out = append(out, u)
		}
	}
}

// observeGateRaces reads the gate run's events at EVENTS, keeps every test it
// failed as a candidate of REPO's race findings, failed in MERGE's gate begun
// at BEGUN with the run archived at ARCHIVE, and promotes every candidate a test it passed
// matches. A failure is recorded at ERROR and passed over: the gate's verdict
// stands, and only this run's evidence is lost.
func (o *orchestrator) observeGateRaces(ctx context.Context, repo mergestate.RepoKey, merge, events, archive string, begun time.Time) {
	fields := dlog.Context{"repo": string(repo), "merge": merge, "events": events}
	units, err := ReadRunEvents(events)
	// A GATE WHOSE SCRIPT WROTE NO RESULTS PROVES NOTHING: its script is one
	// from before the results file (tools/test/test-all.sh opens it before its
	// runner starts), as a merge into a parent's branch may still run.
	if errors.Is(err, fs.ErrNotExist) {
		o.deps.Log.Global().Info(opRaceFinding, "the gate's script wrote no test results; its failures are no race candidates and its passes promote none", fields)
		return
	}
	if err != nil {
		o.deps.Log.Global().Error(opRaceFinding, "could not read the gate's test results; its failures are no race candidates and its passes promote none", withField(fields, "error", err.Error()))
		return
	}
	failed, passed := TestOutcomes(units)
	if len(failed) > 0 {
		failures := make([]deploystate.GateTestFailure, 0, len(failed))
		for _, f := range failed {
			failures = append(failures, deploystate.GateTestFailure{Ref: f.ref, InputsDigest: f.digest, Merge: merge, GateBegunAt: begun, Failure: f.failure, Artifacts: archive})
		}
		if err := o.deps.DB.RecordGateFailures(ctx, repo, failures); err != nil {
			o.deps.Log.Global().Error(opRaceFinding, "could not keep the gate's failed tests as race candidates; a later pass of them finds no race", withField(withField(fields, "failed", len(failed)), "error", err.Error()))
		} else {
			o.deps.Log.Global().Info(opRaceFinding, "kept the gate's failed tests as race candidates until a pass on their inputs", withField(fields, "failed", len(failed)))
		}
	}
	// A GATE'S PASS ON OTHER INPUTS IS THE COURSE OF A FIX: the branch it
	// ran changed what the test reads, so its mismatches are not recorded.
	_ = o.promoteRaces(ctx, repo, passed, fields)
}

// eventsOf is the events file beside the tests log ARCHIVE (testsLogOf).
func eventsOf(archive string) string {
	return strings.TrimSuffix(archive, ".log") + "-events.log"
}

// racesOnly reports whether every test the run's last failed gate failed
// is a race finding its failure was promoted to: the gate's events name each
// failed test, each under its digest, and none is still a candidate. A gate
// with a failed unit that names no failed test, or a failed test that carries
// no digest, failed for something no race explains. So did a gate with a unit
// cut short (cutShort): the events name only the tests that ended, never the
// one that hung, so the gate's archive is read for it. Reading the events, the
// archive or the store failing is an error the merge fails on.
func (r *run) racesOnly(ctx context.Context) (bool, error) {
	if r.failedArchive == "" {
		return false, nil
	}
	units, err := ReadRunEvents(eventsOf(r.failedArchive))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, u := range units {
		if u.GetFailed() == nil {
			continue
		}
		named := false
		for _, t := range u.GetTests() {
			if t.GetFailed() == nil || t.GetFailed().GetCutOff() != nil {
				continue
			}
			if t.GetInputsDigest() == "" {
				return false, nil
			}
			named = true
		}
		if !named {
			return false, nil
		}
	}
	failed, _ := TestOutcomes(units)
	if len(failed) == 0 {
		return false, nil
	}
	cut, err := cutShortUnits(r.failedArchive, units)
	if err != nil {
		return false, err
	}
	if len(cut) > 0 {
		r.o.log(ctx, r.ws).Info(opRaceFinding, "the failed gate had units cut short before their tests ended, which no race explains", dlog.Context{
			dlog.KeyWorkspaceID: string(r.ws), "archive": r.failedArchive, "cut_short_units": cut})
		return false, nil
	}
	name, err := r.o.workspaceName(ctx, opRaceFinding, r.ws)
	if err != nil {
		return false, err
	}
	asked := make([]deploystate.TestPass, 0, len(failed))
	for _, f := range failed {
		asked = append(asked, deploystate.TestPass{Ref: f.ref, InputsDigest: f.digest})
	}
	pending, err := r.o.deps.DB.UnpromotedGateFailures(ctx, r.repo, name, asked)
	if err != nil {
		return false, err
	}
	return len(pending) == 0, nil
}

// cutShortUnits answers the ids of the units UNITS says failed that ended
// before their tests did, read off the gate's run in ARCHIVE. The archive may
// hold an earlier gate of the same run first, so each unit is judged by its
// last block.
func cutShortUnits(archive string, units []*testrunv1.TestRunUnitEnded) ([]string, error) {
	output, err := readLogFrom(archive, 0, -1)
	if err != nil {
		return nil, err
	}
	blocks, _ := failedUnits(output)
	last := map[string][]string{}
	for _, b := range blocks {
		last[b.unit] = b.lines
	}
	var cut []string
	for _, u := range units {
		if u.GetFailed() != nil && cutShort(u.GetUnitId(), last[u.GetUnitId()]) {
			cut = append(cut, u.GetUnitId())
		}
	}
	return cut, nil
}

// ObserveTestRun implements Orchestrator: a workspace's own run in the
// worktree DIR reported UNITS, and every test it passed promotes the gate
// failures of DIR's repository its digest matches. Only a gate's failures are
// candidates: a workspace's own failure is work in progress. A pass that
// matched none while candidates of its test stand under other digests is
// recorded, so a rerun a remediation took for a race's proof that proved
// nothing says why. A repository that cannot be resolved is recorded at
// ERROR and its passes promote none, unless CTX ended under the lookup (the
// daemon's exit), which records at INFO.
func (o *orchestrator) ObserveTestRun(ctx context.Context, dir string, workspace ids.WorkspaceID, units []*testrunv1.TestRunUnitEnded) {
	_, passed := TestOutcomes(units)
	if len(passed) == 0 {
		return
	}
	fields := dlog.Context{"dir": dir, "run_workspace": string(workspace)}
	repo, err := o.repoKeyFor(ctx, dir)
	if err != nil {
		recordFailedUnder(ctx, o.deps.Log.Global(), opRaceFinding,
			logsite.Msg("could not resolve the repository of a workspace's test run; its passes promote no race candidate"),
			logsite.Msg("a workspace's test run was read for races as the daemon exited; its passes promote no race candidate"), fields, err)
		return
	}
	for _, u := range o.promoteRaces(ctx, repo, passed, withField(fields, "repo", string(repo))) {
		o.deps.Log.Global().Info(opRaceFinding, "a workspace's run passed a test that failed in a merge gate, but on other inputs than every failure of it: no race is proven", dlog.Context{
			"dir": dir, "run_workspace": string(workspace), "repo": string(repo),
			"test": u.Pass.Ref.String(), "inputs_digest": u.Pass.InputsDigest,
			"candidate_digests": strings.Join(u.CandidateDigests, ","), "merges": strings.Join(u.Merges, ",")})
	}
}

// promoteRaces promotes REPO's candidates PASSED matches, records each
// finding made or updated, and counts it, answering the passes that matched
// no candidate of their test. A failure is recorded at ERROR, or at INFO
// when CTX ended under it (the daemon's exit): the candidates stay for the
// next pass.
func (o *orchestrator) promoteRaces(ctx context.Context, repo mergestate.RepoKey, passed []deploystate.TestPass, fields dlog.Context) []deploystate.UnmatchedPass {
	if len(passed) == 0 {
		return nil
	}
	result, err := o.deps.DB.PromoteRaces(ctx, repo, passed)
	if err != nil {
		recordFailedUnder(ctx, o.deps.Log.Global(), opRaceFinding,
			logsite.Msg("could not promote the gate failures the run's passes match; they wait for the next pass"),
			logsite.Msg("the daemon exited while the run's passes promoted the gate failures they match; they wait for the next pass"),
			withField(fields, "passed", len(passed)), err)
		return nil
	}
	for _, p := range result.Promoted {
		event := raceEvent(p)
		o.deps.Meter.CountRaceFinding(o.repositoryName(ctx, repo), event)
		found := dlog.Context{
			"repo": string(repo), "finding": p.Finding.Ref.String(), "event": event,
			"recurrences": p.Finding.Recurrences, "merges": strings.Join(p.Finding.Merges, ","),
			"artifacts": p.Finding.Artifacts, "taken_on": !p.Finding.Open()}
		if p.Finding.FixedAt != nil {
			o.deps.Log.Global().Info(opRaceFinding, "a test that failed in a merge gate begun before its race's fix deployed passed on the same inputs: the race stays fixed", withField(found, "fixed_at", p.Finding.FixedAt.UTC().Format(time.RFC3339Nano)))
			continue
		}
		o.deps.Log.Global().Info(opRaceFinding, "a test that failed in a merge gate passed on the same inputs: its failure is a race, handed to the merge queue lead's next check", found)
	}
	return result.Unmatched
}
