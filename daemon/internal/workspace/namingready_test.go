package workspace

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/headless"
	"zettel/daemon/internal/netstate"
)

// openPrompt reports the create prompt PROMPT open in the fixture's
// repository, and fails the test when the verb refuses it.
func openPrompt(t *testing.T, f *fixture, spec CreateSpec, prompt string) {
	t.Helper()
	if err := f.verbs.ReadyNaming(spec.RepoDir, prompt); err != nil {
		t.Fatalf("ReadyNaming: %v", err)
	}
}

// TestACreateIsNamedByTheProcessItsPromptOpened walks who asks the process an
// opened create prompt started, and what every other create does.
func TestACreateIsNamedByTheProcessItsPromptOpened(t *testing.T) {
	tests := []struct {
		name string
		// opened are the prompts reported open, in order; closed is one then
		// reported closed.
		opened []string
		closed string
		// arrange changes the fixture between the report and the create.
		arrange func(*fixture)
		// spec shapes the create.
		spec    func(*CreateSpec)
		answers []headlessAnswer
		// wantAsked is how many started processes are asked, wantRuns how many
		// calls start their own, wantDiscarded how many processes end unasked.
		wantAsked, wantRuns, wantDiscarded int
		wantProcess                        string
	}{
		{name: "the create that names the prompt asks its process", opened: []string{"p1"},
			spec: func(s *CreateSpec) { s.CreatePrompt = "p1" }, wantAsked: 1, wantProcess: "ready"},
		{name: "an agent's create names no prompt and leaves the user's process alone", opened: []string{"p1"},
			spec: func(*CreateSpec) {}, wantRuns: 1, wantProcess: "cold"},
		{name: "a create naming another prompt starts its own", opened: []string{"p1"},
			spec: func(s *CreateSpec) { s.CreatePrompt = "p2" }, wantRuns: 1, wantProcess: "cold"},
		{name: "a create whose prompt was never reported starts its own",
			spec: func(s *CreateSpec) { s.CreatePrompt = "p1" }, wantRuns: 1, wantProcess: "cold"},
		{name: "the prompt opened last keeps the process", opened: []string{"p1", "p2"},
			spec: func(s *CreateSpec) { s.CreatePrompt = "p2" }, wantAsked: 1, wantProcess: "ready"},
		{name: "a closed prompt's process is ended", opened: []string{"p1"}, closed: "p1",
			spec: func(s *CreateSpec) { s.CreatePrompt = "p1" }, wantRuns: 1, wantDiscarded: 1, wantProcess: "cold"},
		{name: "a prompt open past the bound has no process left", opened: []string{"p1"},
			arrange: func(f *fixture) { f.timers.Advance(namingReadyBound) },
			spec:    func(s *CreateSpec) { s.CreatePrompt = "p1" }, wantRuns: 1, wantDiscarded: 1, wantProcess: "cold"},
		{name: "a process that ended before its question is asked again on a new one", opened: []string{"p1"},
			arrange: func(f *fixture) { f.headless.prepared[0].endedUnasked = true },
			spec:    func(s *CreateSpec) { s.CreatePrompt = "p1" }, wantAsked: 1, wantRuns: 1, wantProcess: "cold"},
		{name: "an account changed since the opening is never billed on the old one", opened: []string{"p1"},
			arrange: func(f *fixture) { f.account.configDir = "/home/someone/.claude" },
			spec:    func(s *CreateSpec) { s.CreatePrompt = "p1" }, wantRuns: 1, wantDiscarded: 1, wantProcess: "cold"},
		{name: "the retry of a refused answer starts its own", opened: []string{"p1"},
			answers: []headlessAnswer{{text: "one-two-three-four-five"}, {text: "one-two"}},
			spec:    func(s *CreateSpec) { s.CreatePrompt = "p1" }, wantAsked: 1, wantRuns: 1, wantProcess: "cold"},
		{name: "a create that supplies its name asks nothing and leaves no process", opened: []string{"p1"},
			spec: func(s *CreateSpec) { s.CreatePrompt, s.Name = "p1", "chosen" }, wantDiscarded: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			if tt.answers != nil {
				script(f, tt.answers...)
			}
			spec := standardSpec(t, f)
			for _, prompt := range tt.opened {
				openPrompt(t, f, spec, prompt)
			}
			if tt.closed != "" {
				f.verbs.UnreadyNaming(tt.closed)
			}
			if tt.arrange != nil {
				tt.arrange(f)
			}
			tt.spec(&spec)

			// Act.
			_, err := f.verbs.Create(context.Background(), spec)

			// Assert.
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			asked, discarded := 0, 0
			for _, p := range f.headless.prepared {
				asked += len(p.asked)
				if p.discarded {
					discarded++
				}
			}
			if asked != tt.wantAsked || len(f.headless.calls) != tt.wantRuns || discarded != tt.wantDiscarded {
				t.Fatalf("asked %d ready processes, ran %d calls, ended %d unasked; want %d, %d, %d",
					asked, len(f.headless.calls), discarded, tt.wantAsked, tt.wantRuns, tt.wantDiscarded)
			}
			answered, found := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Operation: opNaming, Message: "the workspace naming call answered"})
			if found != (tt.wantProcess != "") || (found && answered.Context["process"] != tt.wantProcess) {
				t.Fatalf("answer record = %+v, want process %q", answered, tt.wantProcess)
			}
		})
	}
}

// TestAReadyNamingProcessIsAskedTheSameQuestionACallIs pins the one request
// both take: the site, the model, the account and the limit, and the question
// with the prompt in it.
func TestAReadyNamingProcessIsAskedTheSameQuestionACallIs(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.account.configDir = "/home/user/.claude"
	spec := standardSpec(t, f)
	openPrompt(t, f, spec, "p1")
	spec.CreatePrompt = "p1"

	// Act.
	if _, err := f.verbs.Create(context.Background(), spec); err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Assert.
	ready := f.headless.prepared[0]
	if !reflect.DeepEqual(ready.req, namingRequest("/home/user/.claude", "")) {
		t.Fatalf("prepared %+v, want the naming request with no question yet", ready.req)
	}
	if len(ready.asked) != 1 || !strings.Contains(ready.asked[0], spec.InitialPrompt) {
		t.Fatalf("asked %q, want one question carrying the prompt", ready.asked)
	}
}

// TestARefusedCreateLeavesNoNamingProcess pins that a create refused before
// its naming call ends the process its prompt started, at once.
func TestARefusedCreateLeavesNoNamingProcess(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	spec := standardSpec(t, f)
	openPrompt(t, f, spec, "p1")
	spec.CreatePrompt = "p1"
	spec.RepoDir = t.TempDir()

	// Act.
	_, err := f.verbs.Create(context.Background(), spec)

	// Assert.
	if err == nil {
		t.Fatal("Create in an unregistered repository succeeded, want a refusal")
	}
	if !f.headless.prepared[0].discarded {
		t.Fatal("the refused create left its naming process waiting")
	}
}

// TestReadyNamingThatCannotStartIsRecorded pins that a process that would not
// start is an ERROR record, and no failure of the report or the create.
func TestReadyNamingThatCannotStartIsRecorded(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.headless.prepareErr = errors.New("no such binary")
	spec := standardSpec(t, f)
	spec.CreatePrompt = "p1"

	// Act.
	openPrompt(t, f, spec, "p1")
	_, err := f.verbs.Create(context.Background(), spec)

	// Assert.
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	r, found := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opNamingReady})
	if !found || r.Context["create_prompt"] != "p1" || r.Context["cause"] != "no such binary" {
		t.Fatalf("record = %+v, want the prompt and the cause at ERROR", r)
	}
}

// TestReadyNamingRefusesABlankRepository pins the one input the verb itself
// refuses, starting nothing.
func TestReadyNamingRefusesABlankRepository(t *testing.T) {
	// Arrange.
	f := newFixture(t)

	// Act.
	err := f.verbs.ReadyNaming("", "p1")

	// Assert.
	if err == nil || len(f.headless.prepared) != 0 {
		t.Fatalf("ReadyNaming = %v with %d processes, want an error and none", err, len(f.headless.prepared))
	}
}

// TestABuildWithNoHeadlessCallsReadiesNothing pins that the reports are taken
// where no naming call can be made at all.
func TestABuildWithNoHeadlessCallsReadiesNothing(t *testing.T) {
	// Arrange.
	v := &verbs{naming: newNamingStandby(nil, nil, nil)}

	// Act.
	err := v.ReadyNaming("/repo", "p1")
	v.UnreadyNaming("p1")

	// Assert.
	if err != nil || v.naming != nil {
		t.Fatalf("ReadyNaming = %v with slot %v, want no error and no slot", err, v.naming)
	}
}

// The fake process is held to the client's own interface.
var _ headless.Prepared = (*fakePrepared)(nil)

// TestTheCreatePromptIsNoPartOfACreatesKey pins that two identical creates
// typed in two prompts are one create, and that a held one stores no prompt.
func TestTheCreatePromptIsNoPartOfACreatesKey(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	first := standardSpec(t, f)
	second := first
	first.CreatePrompt, second.CreatePrompt = "p1", "p2"

	// Act.
	encoded, err := encodeHeldSpec(first)
	if err != nil {
		t.Fatalf("encodeHeldSpec: %v", err)
	}
	held, err := decodeHeldSpec(encoded)

	// Assert.
	if createKey(first) != createKey(second) {
		t.Fatal("two prompts gave one create two keys")
	}
	if err != nil || held.CreatePrompt != "" || held.InitialPrompt != first.InitialPrompt {
		t.Fatalf("held create = %+v, %v; want the request with no prompt id", held, err)
	}
}

// TestAPromptOpenedDuringAnotherCreateGetsItsOwnProcess pins that a create
// holds its process from its start: a second prompt opened before the first
// create reaches its naming call starts one, and the first asks its own.
func TestAPromptOpenedDuringAnotherCreateGetsItsOwnProcess(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	spec := standardSpec(t, f)
	openPrompt(t, f, spec, "p1")
	spec.CreatePrompt = "p1"
	spec.Progress = &promptOpener{open: func() { openPrompt(t, f, spec, "p2") }}

	// Act.
	_, err := f.verbs.Create(context.Background(), spec)

	// Assert.
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if len(f.headless.prepared) != 2 || len(f.headless.calls) != 0 {
		t.Fatalf("started %d processes and ran %d calls, want one process a prompt and no call", len(f.headless.prepared), len(f.headless.calls))
	}
	first, second := f.headless.prepared[0], f.headless.prepared[1]
	if len(first.asked) != 1 || len(second.asked) != 0 || second.discarded {
		t.Fatalf("first asked %q, second asked %q and discarded %v; want the first's question and the second still waiting", first.asked, second.asked, second.discarded)
	}
}

// promptOpener is a create's reporter that calls open as the create comes to
// its naming call.
type promptOpener struct {
	recordingProgress
	open func()
}

func (p *promptOpener) Stage(stage CreateStage) {
	if stage == CreateStageDerivingName {
		p.open()
	}
	p.recordingProgress.Stage(stage)
}

// TestACreateThatJoinsAnotherLeavesNoNamingProcess pins that the process of a
// prompt whose create joined an identical one is ended at once, and that the
// held create it joined is still made when it resumes.
func TestACreateThatJoinsAnotherLeavesNoNamingProcess(t *testing.T) {
	// Arrange.
	f, spec := heldCreateFixture(t)
	openPrompt(t, f, spec, "p1")
	spec.CreatePrompt = "p1"
	_, rec := holdCreate(t, f, spec, "op-1")
	openPrompt(t, f, spec, "p2")
	again := spec
	again.CreatePrompt, again.Progress = "p2", &recordingProgress{op: "op-2"}

	// Act.
	ticket := f.verbs.EnterCreate(again)
	_, err := f.verbs.RunCreate(context.Background(), ticket)
	discarded := f.headless.prepared[1].discarded
	f.network.restore()
	<-rec.ended

	// Assert.
	var wait *NetworkWaitError
	if !ticket.Joined() || !errors.As(err, &wait) {
		t.Fatalf("joined = %v with %v, want the held create", ticket.Joined(), err)
	}
	if !discarded {
		t.Fatal("the joined create left its naming process waiting")
	}
	_, created, failed := rec.snapshot()
	if len(created) != 1 || len(failed) != 0 || len(f.headless.prepared[0].asked) != 1 || len(f.headless.calls) != 1 {
		t.Fatalf("created %+v, failed %v, asked %q then ran %d calls; want one workspace, one question each",
			created, failed, f.headless.prepared[0].asked, len(f.headless.calls))
	}
}

// TestACreateHeldBeforeItsNamingCallEndsItsProcess pins that no process waits
// out an outage with the create it was started for.
func TestACreateHeldBeforeItsNamingCallEndsItsProcess(t *testing.T) {
	// Arrange.
	f, spec := heldCreateFixture(t)
	f.network.outage(netstate.EvidenceOutageStanding)
	openPrompt(t, f, spec, "p1")
	spec.CreatePrompt = "p1"

	// Act.
	holdCreate(t, f, spec, "op-1")

	// Assert.
	if ready := f.headless.prepared[0]; !ready.discarded || len(ready.asked) != 0 {
		t.Fatalf("discarded = %v after %q, want it ended unasked", ready.discarded, ready.asked)
	}
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{
		Level: dlog.LevelInfo, Operation: opNamingReady, Message: "ended the naming process its create never asked",
	}); !ok {
		t.Fatal("no record of the ended process")
	}
}
