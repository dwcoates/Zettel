package merge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	testrunv1 "zettel/proto/testrun/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/scriptrunner"
	"zettel/daemon/internal/standdown"
)

// This file asks THE TREE UNDER TEST which suites its gate runs (its test
// script's --select, testrun/gatesuites). The daemon holds no list of its own:
// the gate runs the tree's runner, which refuses a suite name its roster lacks,
// so every name handed to it must come from that same tree. With the running
// daemon's compiled roster, a branch that removed or renamed a suite could
// never pass its gate, and one that added a suite did not run it.
//
// WHAT A CHANGE SELECTS is owner-ruled (AGENTS.md, "The merge queue's test
// gate and remediation contract") and lives in testrun/gatesuites.

const opSuiteSelection = "daemon.merge.suite_selection"

// selectionTimeout bounds one selection query: the tree's runner built and
// asked. Measured 2026-12-25 on 16 cores at load 18: 1.1-1.6s with a warm Go
// build cache, 4.5s with an empty one. The bound is three times the latter.
const selectionTimeout = 14 * time.Second

// SuiteSelection is one tree's answer for one gate.
type SuiteSelection struct {
	// Suites are the selected suite names, in the tree's roster order; EMPTY
	// when nothing the change touches is something a suite tests.
	Suites []string
	// Full reports that the complete set was chosen.
	Full bool
	// Reason names what drove the decision.
	Reason string
	// TestsDaemon reports that the selection tests the daemon, so a landing of
	// the change runs the handover check.
	TestsDaemon bool
	// Roster is the tree's whole roster.
	Roster treeRoster
}

// Empty reports that the selection runs no suite at all.
func (s SuiteSelection) Empty() bool { return !s.Full && len(s.Suites) == 0 }

// treeRoster is the suites of one tree's roster, in its order.
type treeRoster []*testrunv1.SuiteSelectionSuite

// rules are the names of the roster's rule suites.
func (t treeRoster) rules() []string {
	var out []string
	for _, s := range t {
		if s.GetRules() {
			out = append(out, s.GetName())
		}
	}
	return out
}

// index is name's place in the roster, -1 when the roster lacks it.
func (t treeRoster) index(name string) int {
	return slices.IndexFunc(t, func(s *testrunv1.SuiteSelectionSuite) bool { return s.GetName() == name })
}

// lookup finds a suite by name.
func (t treeRoster) lookup(name string) (*testrunv1.SuiteSelectionSuite, bool) {
	i := t.index(name)
	if i < 0 {
		return nil, false
	}
	return t[i], true
}

// changedPathsRequest asks what a change to paths selects.
func changedPathsRequest(paths []string) *testrunv1.SuiteSelectionRequest {
	return &testrunv1.SuiteSelectionRequest{Scope: &testrunv1.SuiteSelectionRequest_ChangedPaths{
		ChangedPaths: &testrunv1.SuiteSelectionChangedPaths{Paths: paths}}}
}

// everySuiteRequest asks for every suite a full run runs, saying why.
func everySuiteRequest(reason string) *testrunv1.SuiteSelectionRequest {
	return &testrunv1.SuiteSelectionRequest{Scope: &testrunv1.SuiteSelectionRequest_EverySuite{
		EverySuite: &testrunv1.SuiteSelectionEverySuite{Reason: reason}}}
}

// selectSuites asks the tree in dir, through its own test script, what request
// selects. It answers one of three things: the selection; unanswered, the run
// of a script that exited non-zero (its statuses are a gate run's, which the
// caller classifies as one); or an error for a query that could not be run or
// read -- past its bound, never started (a gateUnstartedError), or answered
// with no readable selection. There is no other source to take the list from.
// Every failure is recorded here, once, at ERROR.
func (o *orchestrator) selectSuites(ctx context.Context, log dlog.Logger, dir, script, workspace string, request *testrunv1.SuiteSelectionRequest) (selection SuiteSelection, unanswered *scriptrunner.Run, err error) {
	fields := dlog.Context{"dir": dir, "script": script, dlog.KeyWorkspaceID: workspace}
	fail := func(cause error) (SuiteSelection, *scriptrunner.Run, error) {
		err := fmt.Errorf("merge: the suite selection of %s could not be read: %w", dir, cause)
		log.Error(opSuiteSelection, "the tree's suite selection could not be read", withField(fields, "error", err.Error()))
		return SuiteSelection{}, nil, err
	}
	argv := o.deps.TestCommand(dir, script, workspace)
	if len(argv) == 0 {
		return fail(errors.New("no test command is configured"))
	}
	scratch, err := os.MkdirTemp("", "zettel-suite-selection-")
	if err != nil {
		return fail(fmt.Errorf("make its scratch directory: %w", err))
	}
	defer func() {
		if rm := os.RemoveAll(scratch); rm != nil {
			log.Error(opSuiteSelection, "the suite selection's scratch directory could not be removed", withField(withField(fields, "scratch", scratch), "error", rm.Error()))
		}
	}()
	requestPath, answerPath := filepath.Join(scratch, "request.pb"), filepath.Join(scratch, "answer.pb")
	data, err := proto.Marshal(request)
	if err != nil {
		return fail(fmt.Errorf("encode the request: %w", err))
	}
	if err := os.WriteFile(requestPath, data, 0o600); err != nil {
		return fail(fmt.Errorf("write the request: %w", err))
	}
	argv = append(append([]string(nil), argv...), "--select", requestPath, answerPath)
	run, err := o.deps.SelectRunner.RunLinesWith(ctx, dir, argv, scriptrunner.Options{Env: o.deps.GateEnv, Timeout: selectionTimeout}, nil)
	switch {
	case standdown.CutShort(ctx, err):
		// Cut by the gate's own end: nothing failed.
		return SuiteSelection{}, nil, err
	case err != nil:
		_, _, failed := fail(&gateUnstartedError{err: err})
		return SuiteSelection{}, nil, failed
	case run.TimedOut:
		return fail(fmt.Errorf("the query ran past its %s bound; its output ends: %s", selectionTimeout, clampTail(run.Output, tailBytes)))
	case run.ExitCode != 0:
		log.Error(opSuiteSelection, "the tree's test script could not answer the suite selection", withField(withField(fields, "exit_code", run.ExitCode), "output", clampTail(run.Output, tailBytes)))
		return SuiteSelection{}, &run, nil
	}
	written, err := os.ReadFile(answerPath)
	if err != nil {
		return fail(fmt.Errorf("the script exited 0 with no answer: %w", err))
	}
	answer := &testrunv1.SuiteSelection{}
	if err := proto.Unmarshal(written, answer); err != nil {
		return fail(fmt.Errorf("decode the answer: %w", err))
	}
	selection = SuiteSelection{Suites: answer.GetSuites(), Full: answer.GetFull(), Reason: answer.GetReason(),
		TestsDaemon: answer.GetTestsDaemon(), Roster: answer.GetRoster()}
	if selection.Reason == "" || len(selection.Roster) == 0 {
		return fail(errors.New("the answer states no reason or no roster"))
	}
	for _, suite := range selection.Suites {
		if selection.Roster.index(suite) < 0 {
			return fail(fmt.Errorf("the answer selects %q, which its roster lacks", suite))
		}
	}
	log.Debug(opSuiteSelection, "the tree answered its suite selection", withField(withField(withField(fields,
		"suites", strings.Join(selection.Suites, ",")), "full", selection.Full), "reason", selection.Reason))
	return selection, nil, nil
}

// answeredSelection is selectSuites for a caller that runs no gate of its own,
// to which a script that exited non-zero is just a selection it could not read.
func (o *orchestrator) answeredSelection(ctx context.Context, log dlog.Logger, dir, script, workspace string, request *testrunv1.SuiteSelectionRequest) (SuiteSelection, error) {
	selection, unanswered, err := o.selectSuites(ctx, log, dir, script, workspace, request)
	if err == nil && unanswered != nil {
		err = fmt.Errorf("merge: the suite selection of %s exited %d: %s", dir, unanswered.ExitCode, clampTail(unanswered.Output, tailBytes))
	}
	if err != nil {
		return SuiteSelection{}, err
	}
	return selection, nil
}
