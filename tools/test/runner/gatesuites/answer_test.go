package gatesuites

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	testrunv1 "zettel/proto/testrun/v1"

	"zettel/testrun/roster"
)

func changed(paths ...string) *testrunv1.SuiteSelectionRequest {
	return &testrunv1.SuiteSelectionRequest{Scope: &testrunv1.SuiteSelectionRequest_ChangedPaths{
		ChangedPaths: &testrunv1.SuiteSelectionChangedPaths{Paths: paths}}}
}

func everySuite(reason string) *testrunv1.SuiteSelectionRequest {
	return &testrunv1.SuiteSelectionRequest{Scope: &testrunv1.SuiteSelectionRequest_EverySuite{
		EverySuite: &testrunv1.SuiteSelectionEverySuite{Reason: reason}}}
}

func TestAnswerStatesTheSelectionOfARequest(t *testing.T) {
	tests := []struct {
		name        string
		request     *testrunv1.SuiteSelectionRequest
		want        Selection
		testsDaemon bool
	}{
		{name: "changed paths", request: changed("src/services/learn/main.go"), want: Select([]string{"src/services/learn/main.go"})},
		{name: "a daemon change tests the daemon", request: changed("daemon/main.go"), want: Select([]string{"daemon/main.go"}), testsDaemon: true},
		{name: "a full selection tests the daemon", request: changed("proto/x.proto"), want: Select([]string{"proto/x.proto"}), testsDaemon: true},
		{name: "a change that selects nothing", request: changed("docs/x.md"), want: Select([]string{"docs/x.md"})},
		{name: "every suite", request: everySuite("the whole gate"), want: Full("the whole gate"), testsDaemon: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got, err := Answer(tt.request)

			// Assert.
			if err != nil {
				t.Fatalf("Answer: %v", err)
			}
			if !slices.Equal(got.GetSuites(), tt.want.Suites) || got.GetFull() != tt.want.Full || got.GetReason() != tt.want.Reason || got.GetTestsDaemon() != tt.testsDaemon {
				t.Fatalf("Answer = %v, want %+v with tests_daemon %v", got, tt.want, tt.testsDaemon)
			}
		})
	}
}

func TestAnswerStatesTheWholeRoster(t *testing.T) {
	// Act.
	got, err := Answer(changed("docs/x.md"))

	// Assert.
	if err != nil {
		t.Fatalf("Answer: %v", err)
	}
	var names, rules []string
	kinds := map[string]testrunv1.SuiteSelectionKind{}
	for _, s := range got.GetRoster() {
		names = append(names, s.GetName())
		kinds[s.GetName()] = s.GetKind()
		if s.GetRules() {
			rules = append(rules, s.GetName())
		}
	}
	if !slices.Equal(names, roster.Names()) || !slices.Equal(rules, roster.RuleSuites()) {
		t.Fatalf("roster = %v with rules %v, want %v with rules %v", names, rules, roster.Names(), roster.RuleSuites())
	}
	for name, want := range map[string]testrunv1.SuiteSelectionKind{
		"daemon":       testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_GO,
		"e2e":          testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_GO,
		"ert":          testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_ERT,
		"webapp":       testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_VITEST,
		"proto":        testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_SCRIPT,
		"shellcheck":   testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_SOURCE_CHECK,
		"byte-compile": testrunv1.SuiteSelectionKind_SUITE_SELECTION_KIND_SOURCE_CHECK,
	} {
		if kinds[name] != want {
			t.Errorf("suite %s is stated as %v, want %v", name, kinds[name], want)
		}
	}
}

func TestAnswerRefusesARequestItCannotRead(t *testing.T) {
	tests := []struct {
		name    string
		request *testrunv1.SuiteSelectionRequest
		want    string
	}{
		{name: "no scope", request: &testrunv1.SuiteSelectionRequest{}, want: "no scope"},
		{name: "every suite with no reason", request: everySuite(""), want: "no reason"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got, err := Answer(tt.request)

			// Assert.
			if got != nil || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Answer = %v, %v; want a refusal naming %q", got, err, tt.want)
			}
		})
	}
}

// TestTheDaemonSuiteIsInTheRoster pins the one suite name the answer reads.
func TestTheDaemonSuiteIsInTheRoster(t *testing.T) {
	if _, ok := roster.Lookup(daemonSuite); !ok {
		t.Fatalf("the roster has no suite %q", daemonSuite)
	}
}

func TestCommandAnswersTheRequestFile(t *testing.T) {
	// Arrange.
	dir := t.TempDir()
	request, answer := filepath.Join(dir, "request.pb"), filepath.Join(dir, "answer.pb")
	data, err := proto.Marshal(changed("daemon/main.go"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(request, data, 0o644); err != nil {
		t.Fatal(err)
	}

	// Act.
	err = Command([]string{"--request", request, "--answer", answer})

	// Assert.
	if err != nil {
		t.Fatalf("Command: %v", err)
	}
	written, err := os.ReadFile(answer)
	if err != nil {
		t.Fatal(err)
	}
	got := &testrunv1.SuiteSelection{}
	if err := proto.Unmarshal(written, got); err != nil {
		t.Fatal(err)
	}
	want, err := Answer(changed("daemon/main.go"))
	if err != nil || !proto.Equal(got, want) {
		t.Fatalf("the answer file holds %v, want %v (%v)", got, want, err)
	}
}

func TestCommandRefusesABadCommandLine(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "request.pb")
	answer := filepath.Join(t.TempDir(), "answer.pb")
	tests := []struct {
		name string
		argv []string
		want string
	}{
		{name: "no flags", argv: nil, want: "needs --request and --answer"},
		{name: "an unknown flag", argv: []string{"--nope"}, want: "nope"},
		{name: "an extra argument", argv: []string{"--request", missing, "--answer", answer, "x"}, want: "unexpected arguments"},
		{name: "no request file", argv: []string{"--request", missing, "--answer", answer}, want: missing},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			err := Command(tt.argv)

			// Assert.
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Command(%v) = %v, want an error naming %q", tt.argv, err, tt.want)
			}
			if _, statErr := os.Stat(answer); !os.IsNotExist(statErr) {
				t.Fatalf("a refused command wrote an answer: %v", statErr)
			}
		})
	}
}
