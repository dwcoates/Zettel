package gatesuites

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"

	"google.golang.org/protobuf/proto"

	testrunv1 "zettel/proto/testrun/v1"

	"zettel/testrun/internal/protofile"
	"zettel/testrun/roster"
)

// This file is the selection as the gate asks for it (testrun.v1,
// suite_selection.proto): the daemon that gates a tree runs the tree's own
// `testrun select`, so the suites and every fact the daemon holds about them
// come from the roster of the tree under test.

// daemonSuite is the suite whose selection means a change tests the daemon.
const daemonSuite = "daemon"

// Answer answers one selection request from this tree's roster and rules.
func Answer(req *testrunv1.SuiteSelectionRequest) (*testrunv1.SuiteSelection, error) {
	var selection Selection
	switch scope := req.GetScope().(type) {
	case *testrunv1.SuiteSelectionRequest_ChangedPaths:
		selection = Select(scope.ChangedPaths.GetPaths())
	case *testrunv1.SuiteSelectionRequest_EverySuite:
		if scope.EverySuite.GetReason() == "" {
			return nil, errors.New("gatesuites: a request for every suite names no reason")
		}
		selection = Full(scope.EverySuite.GetReason())
	default:
		return nil, fmt.Errorf("gatesuites: the request names no scope this runner knows (%T)", scope)
	}
	if err := validateSuites(selection.Suites); err != nil {
		return nil, err
	}
	facts, err := rosterFacts(roster.Suites)
	if err != nil {
		return nil, err
	}
	return &testrunv1.SuiteSelection{
		Suites: selection.Suites, Full: selection.Full, Reason: selection.Reason,
		TestsDaemon: selection.Full || slices.Contains(selection.Suites, daemonSuite),
		Roster:      facts,
	}, nil
}

// rosterFacts is what a caller is told of each suite, in roster order.
func rosterFacts(suites []roster.Suite) ([]*testrunv1.SuiteSelectionSuite, error) {
	out := make([]*testrunv1.SuiteSelectionSuite, 0, len(suites))
	for _, s := range suites {
		var kind testrunv1.SuiteSelectionKind
		switch s.Kind {
		case roster.GoModule, roster.E2E:
			kind = testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_GO
		case roster.ERT:
			kind = testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_ERT
		case roster.Vitest:
			kind = testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_VITEST
		case roster.Script, roster.SplitScript:
			kind = testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_SCRIPT
		case roster.ElispCompile:
			kind = testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_ELISP_COMPILE
		default:
			return nil, fmt.Errorf("gatesuites: suite %s has a kind %d the selection cannot state", s.Name, s.Kind)
		}
		out = append(out, &testrunv1.SuiteSelectionSuite{Name: s.Name, Path: s.Path, Kind: kind, Rules: s.Rules})
	}
	return out, nil
}

// Command is `testrun select --request FILE --answer FILE`: it reads a binary
// testrun.v1.SuiteSelectionRequest and writes the binary SuiteSelection that
// answers it.
func Command(argv []string) error {
	fs := flag.NewFlagSet("select", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	request := fs.String("request", "", "the SuiteSelectionRequest file")
	answer := fs.String("answer", "", "where to write the SuiteSelection")
	if err := fs.Parse(argv); err != nil {
		return fmt.Errorf("select: %w", err)
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("select: unexpected arguments %v", fs.Args())
	}
	if *request == "" || *answer == "" {
		return errors.New("select needs --request and --answer")
	}
	req := &testrunv1.SuiteSelectionRequest{}
	if err := protofile.Read(*request, req); err != nil {
		return fmt.Errorf("select: %w", err)
	}
	selection, err := Answer(req)
	if err != nil {
		return fmt.Errorf("select: %w", err)
	}
	data, err := proto.Marshal(selection)
	if err != nil {
		return fmt.Errorf("select: encode the answer: %w", err)
	}
	if err := os.WriteFile(*answer, data, 0o644); err != nil {
		return fmt.Errorf("select: write the answer: %w", err)
	}
	return nil
}
