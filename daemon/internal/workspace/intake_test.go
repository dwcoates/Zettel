package workspace

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/workspacestate"
	conversationv1 "zettel/proto/conversation/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/ctxend"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lifecycleconfig"
	"zettel/daemon/internal/prompts"
)

// intakeBrief is the brief every arranged intake workspace is handed.
const intakeBrief = "an-intake-brief"

// intakeFixture arranges a repository an intake workspace can be cut from and
// the brief it is handed, answering the repository's main worktree.
func intakeFixture(t *testing.T) (*fixture, string) {
	t.Helper()
	f := newFixture(t)
	repo := mainWorktree(t, f)
	f.db.modelCatalogs = map[string]*conversationv1.ModelCatalog{"/config": catalogOf("opus")}
	f.briefs[intakeBrief] = prompts.Prompt{
		Name:         intakeBrief,
		Body:         "work out what {{who}} asked: {{what}}",
		Placeholders: []string{"who", "what"},
	}
	return f, repo
}

// intakeSpec is an intake workspace in REPO, named NAME.
func intakeSpec(repo, name string) IntakeSpec {
	return IntakeSpec{
		RepoDir: repo, Name: name, Model: "opus", Brief: intakeBrief,
		Values: map[string]string{"who": "the-asker", "what": "why is the sky blue"},
	}
}

func TestCreateIntakeCreatesABackloggedMarkedWorkspaceHandedItsBrief(t *testing.T) {
	// Arrange
	f, repo := intakeFixture(t)

	// Act
	created, err := f.verbs.CreateIntake(context.Background(), intakeSpec(repo, "an-intake"))

	// Assert
	if err != nil {
		t.Fatalf("CreateIntake: %v", err)
	}
	if len(f.git.created) != 1 || f.git.created[0].RepoDir != repo {
		t.Fatalf("created worktrees = %+v, want one in %q", f.git.created, repo)
	}
	if !f.db.intakes[created.ID] || !f.db.workspaces[created.ID].Backlogged {
		t.Errorf("intake mark %v, backlogged %v; want the workspace marked and backlogged", f.db.intakes[created.ID], f.db.workspaces[created.ID].Backlogged)
	}
	if got := f.db.putSessions[0].Model; got != "opus" {
		t.Errorf("session model = %q, want the spec's", got)
	}
	sent := f.queue.submissions[0].Said.GetContent().GetBlocks()[0].GetText().GetText()
	if !strings.Contains(sent, "work out what the-asker asked: why is the sky blue") {
		t.Errorf("initial prompt = %q, want the brief with its values spliced in", sent)
	}
	if len(operationRecords(f, dlog.LevelInfo, opIntake)) != 1 {
		t.Errorf("want one INFO %s record, got %+v", opIntake, f.log.logger.Records())
	}
}

func TestCreateIntakeCreatesNothingWhenItsBriefWillNotCompose(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(spec *IntakeSpec)
	}{
		{name: "the brief is missing", arrange: func(spec *IntakeSpec) { spec.Brief = "no-such-brief" }},
		{name: "a placeholder has no value", arrange: func(spec *IntakeSpec) { delete(spec.Values, "what") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f, repo := intakeFixture(t)
			spec := intakeSpec(repo, "an-intake")
			tt.arrange(&spec)

			// Act
			_, err := f.verbs.CreateIntake(context.Background(), spec)

			// Assert
			if err == nil {
				t.Fatal("CreateIntake succeeded without its brief")
			}
			if len(f.git.created) != 0 || len(f.queue.submissions) != 0 {
				t.Fatalf("created %+v, submitted %d; want nothing made", f.git.created, len(f.queue.submissions))
			}
			if len(operationRecords(f, dlog.LevelError, opIntake)) != 1 {
				t.Fatalf("want one ERROR %s record, got %+v", opIntake, f.log.logger.Records())
			}
		})
	}
}

func TestAnIntakeWorkspaceIsRegisteredBornMarkedAndBacklogged(t *testing.T) {
	// Arrange
	f, repo := intakeFixture(t)

	// Act
	created, err := f.verbs.CreateIntake(context.Background(), intakeSpec(repo, "an-intake"))

	// Assert
	if err != nil {
		t.Fatalf("CreateIntake: %v", err)
	}
	facts := registeredFactsOf(f, created.ID)
	if facts == nil || !facts.Intake || !facts.Backlogged {
		t.Fatalf("registered facts = %+v, want the insert itself to carry Intake and Backlogged", facts)
	}
}

func TestNoRosterPublishedDuringAnIntakeCreateDrawsItVisible(t *testing.T) {
	// Arrange
	f, repo := intakeFixture(t)

	// Act
	created, err := f.verbs.CreateIntake(context.Background(), intakeSpec(repo, "an-intake"))

	// Assert
	if err != nil {
		t.Fatalf("CreateIntake: %v", err)
	}
	seen := 0
	for i, reg := range f.sidebar.registries {
		for _, ws := range reg.Workspaces {
			if ws.ID != created.ID {
				continue
			}
			seen++
			if !ws.Backlogged {
				t.Fatalf("roster publication %d carried the intake workspace visible", i)
			}
		}
	}
	if seen == 0 {
		t.Fatal("no roster publication carried the intake workspace, so the test saw nothing")
	}
}

func TestAnIntakeCreateSpecThatContradictsItselfIsRefused(t *testing.T) {
	parent := ids.WorkspaceID("w-parent")
	tests := []struct {
		name    string
		arrange func(spec *CreateSpec)
	}{
		{name: "no name", arrange: func(spec *CreateSpec) { spec.Name = "" }},
		{name: "no initial prompt", arrange: func(spec *CreateSpec) { spec.InitialPrompt = " " }},
		{name: "a one-shot", arrange: func(spec *CreateSpec) { spec.OneShot = true }},
		{name: "a child", arrange: func(spec *CreateSpec) { spec.Parent = &parent }},
		{name: "a fork", arrange: func(spec *CreateSpec) { spec.ForkFrom = &parent }},
		{name: "an intake card on no intake", arrange: func(spec *CreateSpec) {
			spec.Intake, spec.IntakeCard = false, &workspacestate.IntakeCard{Asker: "w1", Row: "row-1"}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f, repo := intakeFixture(t)
			spec := madeBy(lifecycleconfig.OriginatorUserOrWorkspace, CreateSpec{
				RepoDir:       repo,
				InitialPrompt: "work it out", Name: "an-intake", Intake: true,
			})
			tt.arrange(&spec)

			// Act
			_, err := f.verbs.Create(context.Background(), spec)

			// Assert
			if err == nil {
				t.Fatal("Create accepted a contradictory intake spec")
			}
			if len(f.git.created) != 0 {
				t.Fatalf("created %+v, want nothing made", f.git.created)
			}
			if !hasRecord(f, dlog.LevelError, opCreate) {
				t.Fatalf("want an ERROR %s record, got %+v", opCreate, f.log.logger.Records())
			}
		})
	}
}

// intakeWorkspace arranges a quiet intake workspace in a real directory.
func intakeWorkspace(t *testing.T, f *fixture) workspacestate.Workspace {
	t.Helper()
	ws := f.workspace("w1", t.TempDir())
	f.db.intakes[ws.ID] = true
	return ws
}

func TestATurnEndRetiresAQuietIntakeWorkspace(t *testing.T) {
	// Arrange
	f := newFixture(t)
	ws := intakeWorkspace(t, f)

	// Act
	err := f.verbs.RetireIntakeAtTurnEnd(context.Background(), ws.ID)

	// Assert
	if err != nil {
		t.Fatalf("RetireIntakeAtTurnEnd: %v", err)
	}
	if len(f.fleet.stopped) != 1 {
		t.Errorf("stopped %+v, want the session stopped once", f.fleet.stopped)
	}
	if len(f.git.nuked) != 1 || f.git.nuked[0].WorktreeDir != ws.Dir || f.git.nuked[0].Branch != ws.Branch {
		t.Errorf("nuked %+v, want the intake workspace's worktree and branch", f.git.nuked)
	}
	closures := f.db.closures[ws.ID]
	if len(closures) == 0 {
		t.Fatal("the retired intake workspace was not closed")
	}
	for _, closure := range closures {
		if closure.By != workspacestate.FinishByDaemon {
			t.Errorf("closure by %q, want every close of the retirement recorded as the daemon's", closure.By)
		}
	}
	if len(operationRecords(f, dlog.LevelInfo, opIntakeRetire)) != 1 {
		t.Errorf("want one INFO %s record, got %+v", opIntakeRetire, f.log.logger.Records())
	}
}

func TestATurnEndRetiresAnIntakeWorkspaceThatAlsoAskedToCloseItself(t *testing.T) {
	// Arrange
	f := newFixture(t)
	ws := intakeWorkspace(t, f)
	if err := f.db.RequestFinish(context.Background(), ws.ID, workspacestate.FinishRequest{At: f.verbs.(*verbs).now(), By: workspacestate.FinishByAgent}); err != nil {
		t.Fatalf("RequestFinish: %v", err)
	}

	// Act
	err := f.verbs.RetireIntakeAtTurnEnd(context.Background(), ws.ID)

	// Assert
	if err != nil || len(f.git.nuked) != 1 {
		t.Fatalf("RetireIntakeAtTurnEnd = %v, nuked %+v; want the worktree destroyed", err, f.git.nuked)
	}
}

func TestAnIntakeWorkspaceWithSomethingStandingIsRetiredAtALaterTurnEnd(t *testing.T) {
	// Arrange: a held prompt blocks the first turn end's retirement.
	f := newFixture(t)
	ws := intakeWorkspace(t, f)
	f.db.held[ws.ID] = []promptstate.HeldPrompt{{Turn: "held-1"}}

	// Act
	first := f.verbs.RetireIntakeAtTurnEnd(context.Background(), ws.ID)
	keptClosed, keptNuked := f.db.closedFlags[ws.ID], len(f.git.nuked)
	delete(f.db.held, ws.ID)
	second := f.verbs.RetireIntakeAtTurnEnd(context.Background(), ws.ID)

	// Assert
	if first != nil || second != nil {
		t.Fatalf("RetireIntakeAtTurnEnd = %v, then %v", first, second)
	}
	if keptClosed || keptNuked != 0 {
		t.Errorf("after the blocked turn end: closed %v, nuked %d; want it kept whole", keptClosed, keptNuked)
	}
	if !f.db.closedFlags[ws.ID] || len(f.git.nuked) != 1 {
		t.Errorf("after the quiet turn end: closed %v, nuked %+v; want it retired", f.db.closedFlags[ws.ID], f.git.nuked)
	}
}

func TestAnIntakeWorkspaceWhoseWorktreeIsGoneIsLeftAlone(t *testing.T) {
	// Arrange
	f := newFixture(t)
	ws := intakeWorkspace(t, f)
	if err := os.RemoveAll(ws.Dir); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}

	// Act
	err := f.verbs.RetireIntakeAtTurnEnd(context.Background(), ws.ID)

	// Assert
	if err != nil {
		t.Fatalf("RetireIntakeAtTurnEnd: %v", err)
	}
	if len(f.fleet.stopped) != 0 || len(f.git.nuked) != 0 || f.db.closedFlags[ws.ID] {
		t.Fatalf("stopped %+v, nuked %+v, closed %v; want nothing done twice", f.fleet.stopped, f.git.nuked, f.db.closedFlags[ws.ID])
	}
}

func TestRetiringAnIntakeWorkspaceFailsLoudly(t *testing.T) {
	tests := []struct {
		name      string
		arrange   func(f *fixture)
		operation string
		wantNuked int
	}{
		{name: "the intake mark cannot be read", arrange: func(f *fixture) { f.db.isIntakeErr = errors.New("disk I/O error") }, operation: opIntakeRetirement},
		{name: "the close cannot be recorded", arrange: func(f *fixture) { f.db.setClosedErr = errors.New("disk I/O error") }, operation: opIntakeRetire},
		{name: "git will not destroy the worktree", arrange: func(f *fixture) { f.git.nukeErr = errors.New("fatal: worktree is locked") }, operation: opIntakeRetire},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			ws := intakeWorkspace(t, f)
			tt.arrange(f)

			// Act
			err := f.verbs.RetireIntakeAtTurnEnd(context.Background(), ws.ID)

			// Assert
			if err == nil {
				t.Fatal("RetireIntakeAtTurnEnd succeeded")
			}
			if len(f.git.nuked) != 0 {
				t.Fatalf("nuked %+v, want the worktree kept", f.git.nuked)
			}
			if len(operationRecords(f, dlog.LevelError, tt.operation)) == 0 {
				t.Fatalf("want an ERROR %s record, got %+v", tt.operation, f.log.logger.Records())
			}
		})
	}
}

// questionFixture arranges an asking workspace, the home repository Zettel's
// own checkout is in, and the question brief.
func questionFixture(t *testing.T) (*fixture, string) {
	t.Helper()
	f := newFixture(t)
	home := mainWorktree(t, f)
	f.ownRepository(t, home)
	f.git.mainOf = map[string]string{f.mutable(t).deps.CheckoutRoot: home}
	f.db.modelCatalogs = map[string]*conversationv1.ModelCatalog{"/config": catalogOf(DefaultLaunchModel)}
	asker := f.workspace("w1", t.TempDir())
	asker.Name = "the asker (doom)"
	f.db.with(asker)
	f.briefs[BriefQuestionIntake] = prompts.Prompt{
		Name:         BriefQuestionIntake,
		Body:         "{{asker}} asked: {{question}}",
		Placeholders: []string{"asker", "question"},
	}
	return f, home
}

// questionCard is the card every arranged question is asked about.
var questionCard = workspacestate.IntakeCard{Asker: "w1", Row: "row-1"}

// cardSend records every workspace a card's question is sent to, answering
// REFUSED and ERR.
type cardSend struct {
	to      []workspacestate.Workspace
	refused *zettelv1.SubmitPromptError
	err     error
}

func (c *cardSend) send(_ context.Context, to workspacestate.Workspace) (*zettelv1.SubmitPromptError, error) {
	c.to = append(c.to, to)
	return c.refused, c.err
}

// addressee registers an open workspace named NAME in the fixture's registry.
func addressee(t *testing.T, f *fixture, id ids.WorkspaceID, name string) workspacestate.Workspace {
	t.Helper()
	ws := f.workspace(id, t.TempDir())
	ws.Name = name
	f.db.with(ws)
	return ws
}

func TestAskAboutCardCreatesAnOpusIntakeWorkspaceInTheHomeRepositoryForAnUnaddressedCard(t *testing.T) {
	// Arrange
	f, home := questionFixture(t)
	sent := &cardSend{}

	// Act
	answer, err := f.verbs.AskAboutCard(context.Background(), questionCard, "k1", "why did the merge stall", sent.send)

	// Assert
	if err != nil {
		t.Fatalf("AskAboutCard: %v", err)
	}
	created := answer.Recipient
	if len(f.git.created) != 1 || f.git.created[0].RepoDir != home {
		t.Fatalf("created worktrees = %+v, want one in the home repository %q", f.git.created, home)
	}
	if !f.db.intakes[created.ID] {
		t.Error("the question's workspace is no intake workspace")
	}
	if !strings.HasPrefix(created.Name, "question-intake-") {
		t.Errorf("name = %q, want a question-intake name", created.Name)
	}
	if got := f.db.putSessions[0].Model; got != DefaultLaunchModel {
		t.Errorf("session model = %q, want %q", got, DefaultLaunchModel)
	}
	text := f.queue.submissions[0].Said.GetContent().GetBlocks()[0].GetText().GetText()
	if !strings.Contains(text, "the asker (doom) asked: why did the merge stall") {
		t.Errorf("initial prompt = %q, want the asker's name and the question", text)
	}
	if len(sent.to) != 0 || answer.Refused != nil {
		t.Errorf("sent to %+v, refused %v; want the question in the intake's brief alone", sent.to, answer.Refused)
	}
}

func TestAskAboutCardRecordsTheCardWithItsIntakeWorkspace(t *testing.T) {
	// Arrange
	f, _ := questionFixture(t)

	// Act
	answer, err := f.verbs.AskAboutCard(context.Background(), questionCard, "k1", "why", (&cardSend{}).send)

	// Assert
	if err != nil {
		t.Fatalf("AskAboutCard: %v", err)
	}
	if got, ok := f.db.intakeCards[answer.Recipient.ID]; !ok || got != questionCard {
		t.Fatalf("intake card = %+v, %v; want %+v registered with the intake", got, ok, questionCard)
	}
}

func TestAskAboutCardSendsToTheWorkspaceAlreadyAddressingTheCard(t *testing.T) {
	tests := []struct {
		name       string
		addressees func(work, intake ids.WorkspaceID) workspacestate.CardAddressees
		want       string
	}{
		{name: "the workspace the intake created", addressees: func(work, _ ids.WorkspaceID) workspacestate.CardAddressees {
			return workspacestate.CardAddressees{Work: &work}
		}, want: "card-work"},
		{name: "the intake still taking the first question in", addressees: func(_, intake ids.WorkspaceID) workspacestate.CardAddressees {
			return workspacestate.CardAddressees{OpenIntake: &intake}
		}, want: "question-intake-1"},
		{name: "the created workspace over the intake still open", addressees: func(work, intake ids.WorkspaceID) workspacestate.CardAddressees {
			return workspacestate.CardAddressees{Work: &work, OpenIntake: &intake}
		}, want: "card-work"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f, _ := questionFixture(t)
			work := addressee(t, f, "w-work", "card-work")
			intake := addressee(t, f, "w-intake", "question-intake-1")
			f.db.cardAddressees = tt.addressees(work.ID, intake.ID)
			sent := &cardSend{}

			// Act
			answer, err := f.verbs.AskAboutCard(context.Background(), questionCard, "k1", "and the footer?", sent.send)

			// Assert
			if err != nil {
				t.Fatalf("AskAboutCard: %v", err)
			}
			if len(sent.to) != 1 || sent.to[0].Name != tt.want || answer.Recipient.Name != tt.want {
				t.Fatalf("sent to %+v, answered %q; want the question sent to %q", sent.to, answer.Recipient.Name, tt.want)
			}
			if len(f.git.created) != 0 {
				t.Fatalf("created %+v, want no intake workspace", f.git.created)
			}
			if len(operationRecords(f, dlog.LevelInfo, opIntake)) != 1 {
				t.Fatalf("want one INFO %s record, got %+v", opIntake, f.log.logger.Records())
			}
		})
	}
}

func TestAskAboutCardAnswersTheAddresseesRefusal(t *testing.T) {
	// Arrange
	f, _ := questionFixture(t)
	work := addressee(t, f, "w-work", "card-work")
	f.db.cardAddressees = workspacestate.CardAddressees{Work: &work.ID}
	refusal := &zettelv1.SubmitPromptError{Reason: &zettelv1.SubmitPromptError_NoSession{NoSession: &zettelv1.SubmitPromptNoSession{}}}
	sent := &cardSend{refused: refusal}

	// Act
	answer, err := f.verbs.AskAboutCard(context.Background(), questionCard, "k1", "why", sent.send)

	// Assert
	if err != nil {
		t.Fatalf("AskAboutCard: %v", err)
	}
	if answer.Refused != refusal || answer.Recipient.ID != work.ID {
		t.Fatalf("answered %+v, want the addressee's refusal", answer)
	}
	if len(f.git.created) != 0 {
		t.Fatalf("created %+v, want no intake workspace in the refusal's place", f.git.created)
	}
}

func TestAQuestionHandedToAnOpenIntakeHoldsOffItsRetirement(t *testing.T) {
	// Arrange
	f, _ := questionFixture(t)
	intake := addressee(t, f, "w-intake", "question-intake-1")
	f.db.cardAddressees = workspacestate.CardAddressees{OpenIntake: &intake.ID}
	v := f.mutable(t)
	heldDuringSend := false
	send := func(context.Context, workspacestate.Workspace) (*zettelv1.SubmitPromptError, error) {
		heldDuringSend = !v.intakeHandoffs.TryLock()
		if !heldDuringSend {
			v.intakeHandoffs.Unlock()
		}
		return nil, nil
	}

	// Act
	_, err := f.verbs.AskAboutCard(context.Background(), questionCard, "k1", "why", send)

	// Assert
	if err != nil {
		t.Fatalf("AskAboutCard: %v", err)
	}
	if !heldDuringSend {
		t.Fatal("the question was sent without the handoff lock retirement takes")
	}
}

func TestARetirementJudgesQuietnessUnderTheHandoffLock(t *testing.T) {
	// Arrange
	f := newFixture(t)
	ws := intakeWorkspace(t, f)
	v := f.mutable(t)
	heldDuringCheck := false
	v.deps.Freeness = func(ids.WorkspaceID) (Running, bool) {
		heldDuringCheck = !v.intakeHandoffs.TryLock()
		if !heldDuringCheck {
			v.intakeHandoffs.Unlock()
		}
		return Running{}, false
	}

	// Act
	err := f.verbs.RetireIntakeAtTurnEnd(context.Background(), ws.ID)

	// Assert
	if err != nil {
		t.Fatalf("RetireIntakeAtTurnEnd: %v", err)
	}
	if !heldDuringCheck {
		t.Fatal("the intake's quietness was judged without the handoff lock a card's question takes")
	}
	if v.intakeHandoffs.TryLock() {
		v.intakeHandoffs.Unlock()
	} else {
		t.Fatal("the retirement kept the handoff lock after it returned")
	}
}

func TestAskAboutCardFails(t *testing.T) {
	tests := []struct {
		name      string
		asker     ids.WorkspaceID
		arrange   func(t *testing.T, f *fixture, sent *cardSend)
		operation string
	}{
		{name: "an unknown asker", asker: "w-nobody", arrange: func(*testing.T, *fixture, *cardSend) {}, operation: "daemon.refusal.typed"},
		{name: "git cannot name the home repository", asker: "w1", arrange: func(_ *testing.T, f *fixture, _ *cardSend) {
			f.git.commonDirErr = errors.New("fatal: not a git repository")
		}, operation: opIntake},
		{name: "the card's addressees cannot be read", asker: "w1", arrange: func(_ *testing.T, f *fixture, _ *cardSend) {
			f.db.cardAddresseesErr = errors.New("disk I/O error")
		}, operation: opIntake},
		{name: "the addressee's record cannot be read", asker: "w1", arrange: func(_ *testing.T, f *fixture, _ *cardSend) {
			gone := ids.WorkspaceID("w-gone")
			f.db.cardAddressees = workspacestate.CardAddressees{Work: &gone}
		}, operation: opIntake},
		{name: "the send to the addressee fails", asker: "w1", arrange: func(t *testing.T, f *fixture, sent *cardSend) {
			work := addressee(t, f, "w-work", "card-work")
			f.db.cardAddressees = workspacestate.CardAddressees{Work: &work.ID}
			sent.err = errors.New("the daemon is shutting down")
		}, operation: opIntake},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f, _ := questionFixture(t)
			sent := &cardSend{}
			tt.arrange(t, f, sent)
			card := questionCard
			card.Asker = tt.asker

			// Act
			_, err := f.verbs.AskAboutCard(context.Background(), card, "k1", "why", sent.send)

			// Assert
			if err == nil {
				t.Fatal("AskAboutCard succeeded")
			}
			if len(f.git.created) != 0 {
				t.Fatalf("created %+v, want no intake workspace", f.git.created)
			}
			if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Operation: tt.operation}); !ok {
				t.Fatalf("want a %s record, got %+v", tt.operation, f.log.logger.Records())
			}
		})
	}
}

// TestTheShippedQuestionIntakeBriefSendsReworkToTheWorkspaceThatMadeIt pins
// that a card question asking to rework a change goes to the workspace whose
// work made it, per the metaprompt's "Rework" section, and creates no
// workspace for it.
func TestTheShippedQuestionIntakeBriefSendsReworkToTheWorkspaceThatMadeIt(t *testing.T) {
	// Arrange.
	brief := loadShippedBrief(t, BriefQuestionIntake)

	// Act.
	body := brief.Body

	// Assert.
	assertCarries(t, "brief", body,
		`send the rework to the workspace that made it, as the metaprompt's "Rework" section says`,
		"Create no workspace for it.",
		"If it asks for any other change, create one async one-shot workspace",
	)
}

// intakeRequest and intakePromptKey name the arranged question's create and
// its intake's first prompt, sent by w1 under "k1".
var (
	intakeRequest   = linkstate.ServiceRequest{Service: linkstate.ServiceCardIntake, ID: cardQuestionRequest("w1", "k1")}
	intakePromptKey = initialPromptKey(intakeRequest)
)

// askOnce hands the arranged question over once, answering the intake
// workspace it made.
func askOnce(t *testing.T, f *fixture) workspacestate.Workspace {
	t.Helper()
	answer, err := f.verbs.AskAboutCard(context.Background(), questionCard, "k1", "why", (&cardSend{}).send)
	if err != nil {
		t.Fatalf("arrange AskAboutCard: %v", err)
	}
	return answer.Recipient
}

// recordFirstTurn records the turn the intake's first prompt is claimed for,
// as the queue does when it delivers it, and leaves the claim unaccepted.
func recordFirstTurn(t *testing.T, f *fixture, intake ids.WorkspaceID) ids.TurnID {
	t.Helper()
	claim := f.db.keyClaims[claimKey{intake, intakePromptKey}]
	claim.accepted = false
	f.db.putTurns = append(f.db.putTurns, promptstate.Turn{ID: claim.turn, Workspace: intake, Text: "why"})
	return claim.turn
}

// finishedIntake marks the intake finished.
func finishedIntake(f *fixture, intake ids.WorkspaceID) {
	record := f.db.workspaces[intake]
	record.Finished = true
	f.db.with(record)
}

func TestAskAboutCardTriedAgainFindsTheIntakeThatHasItsQuestion(t *testing.T) {
	tests := []struct {
		name string
		// since is what happened after the first try made the intake.
		since func(t *testing.T, f *fixture, intake ids.WorkspaceID)
		// wantPrompts is how many times the intake was handed the question.
		wantPrompts int
	}{
		{name: "the first try finished", since: func(*testing.T, *fixture, ids.WorkspaceID) {}, wantPrompts: 1},
		{name: "the intake has finished since", since: func(_ *testing.T, f *fixture, intake ids.WorkspaceID) {
			finishedIntake(f, intake)
		}, wantPrompts: 1},
		{name: "the first try ended before the acceptance was recorded", since: func(t *testing.T, f *fixture, intake ids.WorkspaceID) {
			recordFirstTurn(t, f, intake)
		}, wantPrompts: 2},
		{name: "a daemon from before first prompts were claimed made it", since: func(_ *testing.T, f *fixture, intake ids.WorkspaceID) {
			delete(f.db.keyClaims, claimKey{intake, intakePromptKey})
			f.db.putTurns = append(f.db.putTurns, promptstate.Turn{
				ID: "turn-old", Workspace: intake, Text: "why",
				Origin: conversationv1.PromptOrigin_PROMPT_ORIGIN_WORKSPACE_CREATED.String(),
			})
		}, wantPrompts: 1},
		{name: "the acceptance was never recorded and the intake has finished", since: func(t *testing.T, f *fixture, intake ids.WorkspaceID) {
			recordFirstTurn(t, f, intake)
			finishedIntake(f, intake)
		}, wantPrompts: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the intake is the card's addressee from now on.
			f, _ := questionFixture(t)
			made := askOnce(t, f)
			f.db.cardAddressees = workspacestate.CardAddressees{OpenIntake: &made.ID}
			tt.since(t, f, made.ID)
			sent := &cardSend{}

			// Act
			answer, err := f.verbs.AskAboutCard(context.Background(), questionCard, "k1", "why", sent.send)

			// Assert
			if err != nil {
				t.Fatalf("AskAboutCard: %v", err)
			}
			if answer.Recipient.ID != made.ID || len(f.git.created) != 1 || len(sent.to) != 0 {
				t.Fatalf("answered %s, created %d, sent to %+v; want the first try's intake %s and nothing more", answer.Recipient.ID, len(f.git.created), sent.to, made.ID)
			}
			if len(f.queue.submissions) != tt.wantPrompts {
				t.Fatalf("submissions = %d, want %d", len(f.queue.submissions), tt.wantPrompts)
			}
			if first, last := f.queue.submissions[0].Turn, f.queue.submissions[tt.wantPrompts-1].Turn; first != last {
				t.Fatalf("handed over again as turn %s, want the first try's %s", last, first)
			}
			if tt.wantPrompts == 2 && !f.db.keyClaims[claimKey{made.ID, intakePromptKey}].accepted {
				t.Fatal("the question handed over again was not recorded accepted")
			}
		})
	}
}

func TestAskAboutCardTriedAgainReplacesAnIntakeNeverHandedItsQuestion(t *testing.T) {
	tests := []struct {
		name  string
		since func(f *fixture, intake ids.WorkspaceID)
	}{
		{name: "the first try died before the prompt's claim", since: func(f *fixture, intake ids.WorkspaceID) {
			delete(f.db.keyClaims, claimKey{intake, intakePromptKey})
		}},
		{name: "the first try died before the prompt's claim, and somebody else prompted the intake since", since: func(f *fixture, intake ids.WorkspaceID) {
			delete(f.db.keyClaims, claimKey{intake, intakePromptKey})
			f.db.putTurns = append(f.db.putTurns, promptstate.Turn{
				ID: "turn-other", Workspace: intake, Text: "what are you doing",
				Origin: conversationv1.PromptOrigin_PROMPT_ORIGIN_USER_SENT.String(),
			})
		}},
		{name: "the first try died between the claim and the queue", since: func(f *fixture, intake ids.WorkspaceID) {
			f.db.keyClaims[claimKey{intake, intakePromptKey}].accepted = false
		}},
		{name: "an undo of it stopped part way", since: func(f *fixture, intake ids.WorkspaceID) {
			delete(f.db.keyClaims, claimKey{intake, intakePromptKey})
			finishedIntake(f, intake)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f, _ := questionFixture(t)
			made := askOnce(t, f)
			tt.since(f, made.ID)

			// Act
			answer, err := f.verbs.AskAboutCard(context.Background(), questionCard, "k1", "why", (&cardSend{}).send)

			// Assert
			if err != nil {
				t.Fatalf("AskAboutCard: %v", err)
			}
			if len(f.db.forgotten) != 1 || f.db.forgotten[0] != made.ID {
				t.Fatalf("forgotten = %v, want the intake never handed its question (%s)", f.db.forgotten, made.ID)
			}
			if answer.Recipient.ID == made.ID || len(f.git.created) != 2 {
				t.Fatalf("answered %s after %d creates, want a second intake", answer.Recipient.ID, len(f.git.created))
			}
			if got := f.db.serviceRequests[[2]string{intakeRequest.Service, intakeRequest.ID}]; got != answer.Recipient.ID {
				t.Fatalf("the question is recorded for %q, want the second intake %q", got, answer.Recipient.ID)
			}
		})
	}
}

func TestAskAboutCardSettlesTheOpenIntakeBeforeItHandsItAnotherQuestion(t *testing.T) {
	tests := []struct {
		name string
		// since is how the first question's intake stands as the second is asked.
		since func(t *testing.T, f *fixture, intake ids.WorkspaceID)
		// wantSame is whether the second question goes to that intake.
		wantSame bool
	}{
		{name: "it has the question it was made for", since: func(*testing.T, *fixture, ids.WorkspaceID) {}, wantSame: true},
		{name: "its question is handed to it again", since: func(t *testing.T, f *fixture, intake ids.WorkspaceID) {
			recordFirstTurn(t, f, intake)
		}, wantSame: true},
		{name: "it was never handed its question", since: func(_ *testing.T, f *fixture, intake ids.WorkspaceID) {
			f.db.keyClaims[claimKey{intake, intakePromptKey}].accepted = false
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f, _ := questionFixture(t)
			first := askOnce(t, f)
			f.db.cardAddressees = workspacestate.CardAddressees{OpenIntake: &first.ID}
			tt.since(t, f, first.ID)
			sent := &cardSend{}

			// Act
			answer, err := f.verbs.AskAboutCard(context.Background(), questionCard, "k2", "and why not", sent.send)

			// Assert
			if err != nil {
				t.Fatalf("AskAboutCard: %v", err)
			}
			if same := answer.Recipient.ID == first.ID; same != tt.wantSame || (len(sent.to) == 1) != tt.wantSame {
				t.Fatalf("answered %s, sent to %+v; want the first intake %s: %v", answer.Recipient.ID, sent.to, first.ID, tt.wantSame)
			}
			if undone := slices.Contains(f.db.forgotten, first.ID); undone == tt.wantSame {
				t.Fatalf("the first intake was undone: %v, want %v", undone, !tt.wantSame)
			}
			if tt.wantSame && !f.db.keyClaims[claimKey{first.ID, intakePromptKey}].accepted {
				t.Fatal("the second question was handed to an intake whose own question is not certain")
			}
		})
	}
}

func TestAskAboutCardNeverHandsAQuestionToAnIntakeItDidNotSettle(t *testing.T) {
	// Arrange: the workspace doing the card's work closes right after the intake
	// was left unsettled for it, and the intake was never handed its question.
	f, _ := questionFixture(t)
	first := askOnce(t, f)
	f.db.keyClaims[claimKey{first.ID, intakePromptKey}].accepted = false
	work := addressee(t, f, "w-work", "card-work")
	f.db.cardAddressees = workspacestate.CardAddressees{Work: &work.ID, OpenIntake: &first.ID}
	f.db.afterCardAddressees = func() { f.db.cardAddressees.Work = nil }
	sent := &cardSend{}

	// Act
	answer, err := f.verbs.AskAboutCard(context.Background(), questionCard, "k2", "and why not", sent.send)

	// Assert
	if err != nil {
		t.Fatalf("AskAboutCard: %v", err)
	}
	if len(sent.to) != 0 || !slices.Contains(f.db.forgotten, first.ID) || answer.Recipient.ID == first.ID {
		t.Fatalf("answered %s, sent to %+v, undone %v; want the unsettled intake %s undone and another made", answer.Recipient.ID, sent.to, f.db.forgotten, first.ID)
	}
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opIntake, Message: "the workspace that was to take the card's question closed as it was handed over; the card's open intake is settled first"}); !ok {
		t.Fatalf("want the late close recorded, got %+v", f.log.logger.Records())
	}
}

func TestAskAboutCardSendsToAnAddresseeWhileTheCreateGateIsShut(t *testing.T) {
	// Arrange
	f, _ := questionFixture(t)
	work := addressee(t, f, "w-work", "card-work")
	f.db.cardAddressees = workspacestate.CardAddressees{Work: &work.ID}
	f.creates.Close("")
	sent := &cardSend{}

	// Act: the gate never opens again.
	answer, err := f.verbs.AskAboutCard(context.Background(), questionCard, "k1", "why", sent.send)

	// Assert
	if err != nil || answer.Recipient.ID != work.ID || len(sent.to) != 1 {
		t.Fatalf("AskAboutCard = (%+v, %v), sent to %+v; want it sent to %s", answer, err, sent.to, work.ID)
	}
}

// gateWait is the record of a question that waits for the create gate.
var gateWait = dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opIntake, Message: "handing the card's question over makes or undoes a workspace, and the daemon is standing down; it waits until creates are admitted again"}

func TestAskAboutCardStartsOverOnceTheCreateGateLetsItIn(t *testing.T) {
	tests := []struct {
		name string
		// meanwhile is what became true while the question waited.
		meanwhile   func(f *fixture, work ids.WorkspaceID)
		wantCreated int
		wantSent    int
	}{
		{name: "and makes the intake", meanwhile: func(*fixture, ids.WorkspaceID) {}, wantCreated: 1},
		{name: "and sends to a workspace that took the card up meanwhile", meanwhile: func(f *fixture, work ids.WorkspaceID) {
			f.db.cardAddressees = workspacestate.CardAddressees{Work: &work}
		}, wantSent: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the first pass finds the gate shut and nobody addressing the
			// card; the stand-down is abandoned as it learns that.
			f, _ := questionFixture(t)
			work := addressee(t, f, "w-work", "card-work")
			f.creates.Close("")
			looks := 0
			f.db.afterCardAddressees = func() {
				// The pass reads them to settle the intake, then to hand over.
				if looks++; looks == 2 {
					f.creates.Reopen()
					tt.meanwhile(f, work.ID)
				}
			}
			sent := &cardSend{}

			// Act
			_, err := f.verbs.AskAboutCard(context.Background(), questionCard, "k1", "why", sent.send)

			// Assert
			if err != nil || len(f.git.created) != tt.wantCreated || len(sent.to) != tt.wantSent {
				t.Fatalf("AskAboutCard = %v with %d creates and %d sends, want %d and %d", err, len(f.git.created), len(sent.to), tt.wantCreated, tt.wantSent)
			}
			if _, ok := dlog.FindRecord(f.log.logger.Records(), gateWait); !ok {
				t.Fatalf("want the wait recorded, got %+v", f.log.logger.Records())
			}
			if got := f.creates.InFlight(); got != 0 {
				t.Fatalf("%d tickets held after the hand-off, want none", got)
			}
		})
	}
}

func TestAskAboutCardLeavesTheQuestionToTheDaemonItsAskerMovedToMeanwhile(t *testing.T) {
	// Arrange: the asker moves away while the question waits for the gate, with
	// an intake the other daemon is still making.
	f, _ := questionFixture(t)
	made := askOnce(t, f)
	delete(f.db.keyClaims, claimKey{made.ID, intakePromptKey})
	f.creates.Close("")
	f.db.onServiceRequestRead = func() {
		f.owner.standing = StandingTransferringAway
		f.creates.Reopen()
	}

	// Act
	_, err := f.verbs.AskAboutCard(context.Background(), questionCard, "k1", "why", (&cardSend{}).send)

	// Assert
	asRefusal(t, err, ArmTransferringAway)
	if len(f.db.forgotten) != 0 || len(f.git.created) != 1 {
		t.Fatalf("undone %v with %d creates, want the other daemon's intake left alone and none made", f.db.forgotten, len(f.git.created))
	}
	if got := f.creates.InFlight(); got != 0 {
		t.Fatalf("%d tickets held after the hand-off, want none", got)
	}
}

func TestAskAboutCardMakesAndUndoesNothingInADaemonThatStoodDown(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, f *fixture)
	}{
		{name: "with no workspace addressing the card", arrange: func(*testing.T, *fixture) {}},
		{name: "with an intake never handed its question", arrange: func(t *testing.T, f *fixture) {
			delete(f.db.keyClaims, claimKey{askOnce(t, f).ID, intakePromptKey})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f, _ := questionFixture(t)
			tt.arrange(t, f)
			created := len(f.git.created)
			f.creates.Close("")
			ctx, end := context.WithCancel(context.Background())
			end()

			// Act
			_, err := f.verbs.AskAboutCard(ctx, questionCard, "k1", "why", (&cardSend{}).send)

			// Assert
			if !errors.Is(err, context.Canceled) || len(f.git.created) != created || len(f.db.forgotten) != 0 {
				t.Fatalf("AskAboutCard = %v with %d creates more and %v undone, want nothing begun", err, len(f.git.created)-created, f.db.forgotten)
			}
			if _, ok := dlog.FindRecord(f.log.logger.Records(), gateWait); !ok {
				t.Fatalf("want the wait recorded, got %+v", f.log.logger.Records())
			}
			if !f.mutable(t).intakeCards.For(questionCard).TryLock() {
				t.Fatal("the card stayed held after its try")
			}
		})
	}
}

func TestAskAboutCardIsStopped(t *testing.T) {
	tests := []struct {
		name       string
		arrange    func(v *verbs, end func())
		wantRecord bool
	}{
		{name: "past its bound, with a record", arrange: func(v *verbs, _ func()) { v.cardQuestionBound = time.Nanosecond }, wantRecord: true},
		{name: "with the daemon", arrange: func(_ *verbs, end func()) { end() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the send answers only once its context ends.
			f, _ := questionFixture(t)
			work := addressee(t, f, "w-work", "card-work")
			f.db.cardAddressees = workspacestate.CardAddressees{Work: &work.ID}
			ctx, end := context.WithCancel(context.Background())
			defer end()
			tt.arrange(f.mutable(t), end)
			send := func(ctx context.Context, _ workspacestate.Workspace) (*zettelv1.SubmitPromptError, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			}

			// Act
			_, err := f.verbs.AskAboutCard(ctx, questionCard, "k1", "why", send)

			// Assert
			if err == nil {
				t.Fatal("AskAboutCard succeeded")
			}
			if ended := ctxend.Is(err); ended == tt.wantRecord {
				t.Fatalf("AskAboutCard = %v, read as a context's end: %v, want %v", err, ended, !tt.wantRecord)
			}
			if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opIntake, Message: "handing the card's question over ran past its bound; it was stopped"}); ok != tt.wantRecord {
				t.Fatalf("the overrun recorded %v, want %v; records = %+v", ok, tt.wantRecord, f.log.logger.Records())
			}
		})
	}
}

func TestTheCardQuestionBoundDefaultsToTheMeasuredWindow(t *testing.T) {
	// Arrange / Act
	f := newFixture(t)

	// Assert
	if got := f.verbs.(*verbs).cardQuestionBound; got != DefaultCardQuestionBound {
		t.Fatalf("cardQuestionBound = %v, want DefaultCardQuestionBound %v", got, DefaultCardQuestionBound)
	}
}

func TestAskAboutCardTriedAgainGoesBackToTheAddresseeItWasSentTo(t *testing.T) {
	tests := []struct {
		name string
		// first is the first try's addressee as the second try finds it.
		accepted, finished bool
		wantSent           bool
		want               ids.WorkspaceID
	}{
		{name: "it accepted the question", accepted: true, want: "w-work"},
		{name: "it accepted the question and finished", accepted: true, finished: true, want: "w-work"},
		{name: "it never accepted the question", wantSent: true, want: "w-work"},
		{name: "it finished without accepting the question", finished: true, wantSent: true, want: "w-other"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: another workspace addresses the card by the second try.
			f, _ := questionFixture(t)
			first := addressee(t, f, "w-work", "card-work")
			other := addressee(t, f, "w-other", "card-other")
			request := cardQuestionRequest("w1", "k1")
			f.db.recordRequest(linkstate.ServiceCardQuestion, request, first.ID)
			f.db.claimKeyFor(first.ID, CardQuestionKey("k1"), "turn-1", tt.accepted)
			if tt.finished {
				finishedIntake(f, first.ID)
			}
			f.db.cardAddressees = workspacestate.CardAddressees{Work: &other.ID}
			sent := &cardSend{}

			// Act
			answer, err := f.verbs.AskAboutCard(context.Background(), questionCard, "k1", "why", sent.send)

			// Assert
			if err != nil {
				t.Fatalf("AskAboutCard: %v", err)
			}
			if answer.Recipient.ID != tt.want || (len(sent.to) == 1) != tt.wantSent {
				t.Fatalf("answered %s, sent to %+v; want %s, sent %v", answer.Recipient.ID, sent.to, tt.want, tt.wantSent)
			}
			if got := f.db.serviceRequests[[2]string{linkstate.ServiceCardQuestion, request}]; got != tt.want {
				t.Fatalf("the question is recorded for %q, want %q", got, tt.want)
			}
			if len(f.git.created) != 0 {
				t.Fatalf("created %+v, want no intake workspace", f.git.created)
			}
		})
	}
}

func TestAskAboutCardRecordsItsAddresseeBeforeItSends(t *testing.T) {
	// Arrange
	f, _ := questionFixture(t)
	work := addressee(t, f, "w-work", "card-work")
	f.db.cardAddressees = workspacestate.CardAddressees{Work: &work.ID}
	var recorded ids.WorkspaceID
	send := func(context.Context, workspacestate.Workspace) (*zettelv1.SubmitPromptError, error) {
		recorded = f.db.serviceRequests[[2]string{linkstate.ServiceCardQuestion, cardQuestionRequest("w1", "k1")}]
		return nil, nil
	}

	// Act
	_, err := f.verbs.AskAboutCard(context.Background(), questionCard, "k1", "why", send)

	// Assert
	if err != nil {
		t.Fatalf("AskAboutCard: %v", err)
	}
	if recorded != work.ID {
		t.Fatalf("recorded %q as the send began, want %q", recorded, work.ID)
	}
}

func TestAskAboutCardStopsWhereItCannotTellWhoHasTheQuestion(t *testing.T) {
	// afterIntake arranges a first try that made an intake, which failing
	// then meets.
	afterIntake := func(failing func(t *testing.T, f *fixture, intake ids.WorkspaceID)) func(t *testing.T, f *fixture) {
		return func(t *testing.T, f *fixture) { failing(t, f, askOnce(t, f).ID) }
	}
	// afterSend arranges a first try sent to an addressee.
	afterSend := func(failing func(f *fixture)) func(t *testing.T, f *fixture) {
		return func(t *testing.T, f *fixture) {
			work := addressee(t, f, "w-work", "card-work")
			f.db.cardAddressees = workspacestate.CardAddressees{Work: &work.ID}
			f.db.recordRequest(linkstate.ServiceCardQuestion, cardQuestionRequest("w1", "k1"), work.ID)
			failing(f)
		}
	}
	tests := []struct {
		name      string
		arrange   func(t *testing.T, f *fixture)
		operation string
	}{
		{name: "the intake's record of the question cannot be read", arrange: func(_ *testing.T, f *fixture) {
			f.db.serviceRequestErr = map[string]error{linkstate.ServiceCardIntake: errFake}
		}, operation: opIntake},
		{name: "the addressee's record of the question cannot be read", arrange: func(_ *testing.T, f *fixture) {
			f.db.serviceRequestErr = map[string]error{linkstate.ServiceCardQuestion: errFake}
		}, operation: opIntake},
		{name: "the intake cannot be read", arrange: afterIntake(func(_ *testing.T, f *fixture, intake ids.WorkspaceID) {
			f.db.recordRequest(intakeRequest.Service, intakeRequest.ID, "w-gone")
		}), operation: opIntake},
		{name: "the intake's claim cannot be read", arrange: afterIntake(func(_ *testing.T, f *fixture, _ ids.WorkspaceID) {
			f.db.keyClaimErr = errFake
		}), operation: opIntake},
		{name: "the intake's first turn cannot be read", arrange: afterIntake(func(t *testing.T, f *fixture, intake ids.WorkspaceID) {
			recordFirstTurn(t, f, intake)
			f.db.turnErr = errFake
		}), operation: opIntake},
		{name: "the intake cannot be handed the question again", arrange: afterIntake(func(t *testing.T, f *fixture, intake ids.WorkspaceID) {
			recordFirstTurn(t, f, intake)
			f.queue.submitErr = errFake
		}), operation: opCreate},
		{name: "the hand-off to the intake cannot be recorded accepted", arrange: afterIntake(func(t *testing.T, f *fixture, intake ids.WorkspaceID) {
			recordFirstTurn(t, f, intake)
			f.db.keyAcceptErr = errFake
		}), operation: opCreate},
		{name: "whether the intake's first prompt was claimed cannot be read", arrange: afterIntake(func(_ *testing.T, f *fixture, _ ids.WorkspaceID) {
			f.db.keyClaimedErr = errFake
		}), operation: opIntake},
		{name: "whether an unclaimed intake has its creating turn cannot be read", arrange: afterIntake(func(_ *testing.T, f *fixture, intake ids.WorkspaceID) {
			delete(f.db.keyClaims, claimKey{intake, intakePromptKey})
			f.db.hasTurnsErr = errFake
		}), operation: opIntake},
		{name: "what the card's open intake was made for cannot be read", arrange: func(t *testing.T, f *fixture) {
			intake := addressee(t, f, "w-intake", "question-intake-1")
			f.db.cardAddressees = workspacestate.CardAddressees{OpenIntake: &intake.ID}
			f.db.requestOfErr = errFake
		}, operation: opIntake},
		{name: "the intake cannot be undone", arrange: afterIntake(func(_ *testing.T, f *fixture, intake ids.WorkspaceID) {
			f.db.keyClaims[claimKey{intake, intakePromptKey}].accepted = false
			f.git.nukeErr = errFake
		}), operation: opIntake},
		{name: "whether the addressee accepted it cannot be read", arrange: afterSend(func(f *fixture) {
			f.db.keyAcceptedErr = errFake
		}), operation: opIntake},
		{name: "the addressee sent to cannot be read", arrange: afterSend(func(f *fixture) {
			f.db.recordRequest(linkstate.ServiceCardQuestion, cardQuestionRequest("w1", "k1"), "w-gone")
		}), operation: opIntake},
		{name: "the addressee cannot be recorded", arrange: afterSend(func(f *fixture) {
			f.db.putRequestErr = errFake
		}), operation: opIntake},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f, _ := questionFixture(t)
			tt.arrange(t, f)
			created := len(f.git.created)
			sent := &cardSend{}

			// Act
			_, err := f.verbs.AskAboutCard(context.Background(), questionCard, "k1", "why", sent.send)

			// Assert
			if err == nil {
				t.Fatal("AskAboutCard succeeded")
			}
			if len(sent.to) != 0 || len(f.git.created) != created {
				t.Fatalf("sent to %+v, %d creates more; want the question handed to nobody", sent.to, len(f.git.created)-created)
			}
			if len(operationRecords(f, dlog.LevelError, tt.operation)) == 0 {
				t.Fatalf("want an ERROR %s record, got %+v", tt.operation, f.log.logger.Records())
			}
		})
	}
}

func TestARequestedCreateHandsItsFirstPromptOverUnderAClaim(t *testing.T) {
	// Arrange
	f, _ := questionFixture(t)

	// Act
	made := askOnce(t, f)

	// Assert: the queue records the turn as it delivers it, never the create.
	claim, ok := f.db.keyClaims[claimKey{made.ID, intakePromptKey}]
	if !ok || !claim.accepted || claim.turn != f.queue.submissions[0].Turn {
		t.Fatalf("claim = %+v (%v), want it accepted for the submitted turn %s", claim, ok, f.queue.submissions[0].Turn)
	}
	if len(f.db.putTurns) != 0 {
		t.Fatalf("the create recorded %+v, want no turn before the queue has it", f.db.putTurns)
	}
}

// reactionRequest is the Watcher's request every arranged reaction's intake is
// made for, and reactionPromptKey its first prompt's key.
var (
	reactionRequest   = linkstate.ServiceRequest{Service: linkstate.ServiceWatcher, ID: "slack-intake-1"}
	reactionPromptKey = initialPromptKey(reactionRequest)
)

// reactionSpec is the intake a fired reaction asks for in REPO.
func reactionSpec(repo string) IntakeSpec {
	spec := intakeSpec(repo, "an-intake")
	spec.Request = &reactionRequest
	return spec
}

func TestCreateIntakeOfARequestMadeAgainFinishesWhatTheFirstTryBegan(t *testing.T) {
	tests := []struct {
		name string
		// died is where the first try's process died.
		died func(f *fixture, intake ids.WorkspaceID)
		// wantSame is whether the first try's intake is the one answered.
		wantSame    bool
		wantPrompts int
	}{
		{name: "nowhere", died: func(*fixture, ids.WorkspaceID) {}, wantSame: true, wantPrompts: 1},
		{name: "between the insert and the brief's claim", died: func(f *fixture, intake ids.WorkspaceID) {
			delete(f.db.keyClaims, claimKey{intake, reactionPromptKey})
		}, wantPrompts: 2},
		{name: "between the queue and the acceptance's record", died: func(f *fixture, intake ids.WorkspaceID) {
			claim := f.db.keyClaims[claimKey{intake, reactionPromptKey}]
			claim.accepted = false
			f.db.putTurns = append(f.db.putTurns, promptstate.Turn{ID: claim.turn, Workspace: intake, Text: "the brief"})
		}, wantSame: true, wantPrompts: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f, repo := intakeFixture(t)
			first, err := f.verbs.CreateIntake(context.Background(), reactionSpec(repo))
			if err != nil {
				t.Fatalf("arrange CreateIntake: %v", err)
			}
			tt.died(f, first.ID)

			// Act
			again, err := f.verbs.CreateIntake(context.Background(), reactionSpec(repo))

			// Assert
			if err != nil {
				t.Fatalf("CreateIntake: %v", err)
			}
			if (again.ID == first.ID) != tt.wantSame || len(f.queue.submissions) != tt.wantPrompts {
				t.Fatalf("answered %s after %s with %d prompts, want the same one %v and %d prompts", again.ID, first.ID, len(f.queue.submissions), tt.wantSame, tt.wantPrompts)
			}
			if !f.db.keyClaims[claimKey{again.ID, reactionPromptKey}].accepted {
				t.Fatal("the intake answered was never recorded to have its brief")
			}
			if forgotten := len(f.db.forgotten) == 1; forgotten == tt.wantSame {
				t.Fatalf("forgotten = %v, want the first intake undone only when another was made", f.db.forgotten)
			}
		})
	}
}

func TestCreateIntakeOfARequestLooksForItUnderTheCreateGate(t *testing.T) {
	// Arrange: the daemon has stood down, and the first try left an intake it
	// never handed its brief.
	f, repo := intakeFixture(t)
	first, err := f.verbs.CreateIntake(context.Background(), reactionSpec(repo))
	if err != nil {
		t.Fatalf("arrange CreateIntake: %v", err)
	}
	delete(f.db.keyClaims, claimKey{first.ID, reactionPromptKey})
	f.mutable(t).deps.Creates.Close("")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	recorded := len(operationRecords(f, dlog.LevelInfo, opCreate))

	// Act
	_, err = f.verbs.CreateIntake(ctx, reactionSpec(repo))

	// Assert
	if !errors.Is(err, context.Canceled) || len(f.db.forgotten) != 0 || len(f.git.created) != 1 {
		t.Fatalf("CreateIntake = %v with %v undone and %d creates, want nothing begun in a daemon standing down", err, f.db.forgotten, len(f.git.created))
	}
	if len(operationRecords(f, dlog.LevelInfo, opCreate)) != recorded+1 {
		t.Fatalf("want one INFO %s record of the stand-down, got %+v", opCreate, f.log.logger.Records())
	}
}

func TestCreateIntakeOfARequestThatCannotBeReadMakesNothing(t *testing.T) {
	// Arrange
	f, repo := intakeFixture(t)
	f.db.serviceRequestErr = map[string]error{linkstate.ServiceWatcher: errFake}

	// Act
	_, err := f.verbs.CreateIntake(context.Background(), reactionSpec(repo))

	// Assert
	if !errors.Is(err, errFake) || len(f.git.created) != 0 {
		t.Fatalf("CreateIntake = %v with %d creates, want the read's failure and nothing made", err, len(f.git.created))
	}
	if len(operationRecords(f, dlog.LevelError, opIntake)) != 1 {
		t.Fatalf("want one ERROR %s record, got %+v", opIntake, f.log.logger.Records())
	}
}

func TestATryOfARequestWaitsForTheOneStillMakingItsIntake(t *testing.T) {
	tests := []struct {
		name string
		// lock is what the tries of the request run under.
		lock func(v *verbs) *sync.Mutex
		try  func(f *fixture, home string) error
	}{
		{name: "a fired reaction", lock: func(v *verbs) *sync.Mutex { return v.intakeRequests.For(reactionRequest) }, try: func(f *fixture, home string) error {
			_, err := f.verbs.CreateIntake(context.Background(), reactionSpec(home))
			return err
		}},
		{name: "a card's question", lock: func(v *verbs) *sync.Mutex { return v.intakeCards.For(questionCard) }, try: func(f *fixture, _ string) error {
			_, err := f.verbs.AskAboutCard(context.Background(), questionCard, "k1", "why", (&cardSend{}).send)
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: every read of a record notes whether the request was free.
			f, home := questionFixture(t)
			f.briefs[intakeBrief] = prompts.Prompt{Name: intakeBrief, Body: "{{who}} {{what}}", Placeholders: []string{"who", "what"}}
			lock := tt.lock(f.mutable(t))
			reads, free := 0, 0
			f.db.onServiceRequestRead = func() {
				reads++
				if lock.TryLock() {
					free++
					lock.Unlock()
				}
			}

			// Act
			err := tt.try(f, home)

			// Assert
			if err != nil {
				t.Fatalf("the try failed: %v", err)
			}
			if reads == 0 || free != 0 {
				t.Fatalf("%d of %d reads found the request free, so an intake still being made could be undone", free, reads)
			}
			if !lock.TryLock() {
				t.Fatal("the request stayed held after its try")
			}
		})
	}
}

func TestCardQuestionBegunSaysWhetherTheSendWasRecordedAQuestion(t *testing.T) {
	tests := []struct {
		name  string
		asker ids.WorkspaceID
		key   string
		want  bool
	}{
		{name: "the send recorded", asker: "w1", key: "k1", want: true},
		{name: "another send", asker: "w1", key: "k2"},
		{name: "another workspace's send", asker: "w2", key: "k1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a second record of one send changes nothing.
			f, _ := questionFixture(t)
			for range 2 {
				if err := f.verbs.BeginCardQuestion(context.Background(), "w1", "k1"); err != nil {
					t.Fatalf("arrange BeginCardQuestion: %v", err)
				}
			}

			// Act
			got, err := f.verbs.CardQuestionBegun(context.Background(), tt.asker, tt.key)

			// Assert
			if err != nil || got != tt.want {
				t.Fatalf("CardQuestionBegun = (%v, %v), want %v", got, err, tt.want)
			}
		})
	}
}

func TestAQuestionsRecordThatFailsIsAnsweredAndLogged(t *testing.T) {
	tests := []struct {
		name string
		try  func(f *fixture) error
	}{
		{name: "as it is written", try: func(f *fixture) error {
			f.db.putRequestErr = errFake
			return f.verbs.BeginCardQuestion(context.Background(), "w1", "k1")
		}},
		{name: "as it is read", try: func(f *fixture) error {
			f.db.serviceRequestErr = map[string]error{linkstate.ServiceCardQuestionBegun: errFake}
			_, err := f.verbs.CardQuestionBegun(context.Background(), "w1", "k1")
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f, _ := questionFixture(t)

			// Act
			err := tt.try(f)

			// Assert
			if !errors.Is(err, errFake) {
				t.Fatalf("the try = %v, want the record's failure", err)
			}
			if len(operationRecords(f, dlog.LevelError, opIntake)) != 1 {
				t.Fatalf("want one ERROR %s record, got %+v", opIntake, f.log.logger.Records())
			}
		})
	}
}
