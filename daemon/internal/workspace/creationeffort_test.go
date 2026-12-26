package workspace

import (
	"context"
	"errors"
	"slices"
	"testing"

	"zettel/daemon/internal/state/sessionstate"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// nothingSpent fails the test when the refused create named, built or
// registered anything, or staged a level.
func nothingSpent(t *testing.T, f *fixture, registered int) {
	t.Helper()
	if len(f.headless.calls) != 0 || len(f.git.created) != 0 || len(f.db.registered) != registered {
		t.Errorf("headless %v, worktrees %v, registered %v: want nothing spent", f.headless.calls, f.git.created, f.db.registered)
	}
	if f.topbarPicked != conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_UNSPECIFIED {
		t.Errorf("staged effort = %v, want none", f.topbarPicked)
	}
}

func TestCreateStagesItsEffortBeforeItsSessionStarts(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.db.modelCatalogs = map[string]*conversationv1.ModelCatalog{"/config": effortCatalogOf("opus", effortLow, effortHigh)}
	var atStart []conversationv1.AgentEffortLevel
	f.fleet.onStart = func() { atStart = append(atStart, f.topbarPicked) }
	spec := standardSpec(t, f)
	spec.Model, spec.Effort = "opus", effortHigh

	// Act.
	_, err := f.verbs.Create(context.Background(), spec)

	// Assert.
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !slices.Equal(atStart, []conversationv1.AgentEffortLevel{effortHigh}) {
		t.Fatalf("staged at each start = %v, want high at the one start", atStart)
	}
}

func TestACreateWhoseEffortCannotBeRecordedFailsBeforeItsSessionStarts(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.db.modelCatalogs = map[string]*conversationv1.ModelCatalog{"/config": effortCatalogOf("opus", effortHigh)}
	f.topbarPickErr = errFake
	starts := 0
	f.fleet.onStart = func() { starts++ }
	spec := standardSpec(t, f)
	spec.Model, spec.Effort = "opus", effortHigh

	// Act.
	_, err := f.verbs.Create(context.Background(), spec)

	// Assert: its session would start at another level than the one asked for.
	if !errors.Is(err, errFake) || starts != 0 {
		t.Fatalf("Create = %v after %d starts, want the store's failure and none", err, starts)
	}
}

func TestCreateWithNoEffortChecksAndStagesNone(t *testing.T) {
	// Arrange: a catalog read that would fail, which such a create never makes.
	f := newFixture(t)
	f.db.modelCatalogErr = errors.New("must not be read")
	spec := standardSpec(t, f)

	// Act.
	_, err := f.verbs.Create(context.Background(), spec)

	// Assert.
	if err != nil || f.topbarPicked != conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_UNSPECIFIED {
		t.Fatalf("Create = %v, staged %v; want a create that states no effort", err, f.topbarPicked)
	}
}

func TestCreateChecksItsEffortAgainstTheModelItsSessionStartsUnder(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, f *fixture, spec *CreateSpec)
		wantArm string
		// wantModel is the model the refusal names, nil for none.
		wantModel    any
		wantAccepted []conversationv1.AgentEffortLevel
	}{
		{name: "the model it names", arrange: func(_ *testing.T, f *fixture, spec *CreateSpec) {
			f.db.modelCatalogs = map[string]*conversationv1.ModelCatalog{"/config": effortCatalogOf("opus", effortLow)}
			spec.Model = "opus"
		}, wantArm: ArmCreateEffortNotSupported, wantModel: "opus", wantAccepted: []conversationv1.AgentEffortLevel{effortLow}},
		{name: "a model that takes no level", arrange: func(_ *testing.T, f *fixture, spec *CreateSpec) {
			f.db.modelCatalogs = map[string]*conversationv1.ModelCatalog{"/config": effortCatalogOf("opus")}
			spec.Model = "opus"
		}, wantArm: ArmCreateEffortNotSupported, wantModel: "opus"},
		{name: "the login's default when it names none", arrange: func(_ *testing.T, f *fixture, _ *CreateSpec) {
			f.db.modelCatalogs = map[string]*conversationv1.ModelCatalog{"/config": effortCatalogOf("opus", effortLow)}
			f.db.defaultModels = map[string]string{"/config": "opus"}
		}, wantArm: ArmCreateEffortNotSupported, wantModel: "opus", wantAccepted: []conversationv1.AgentEffortLevel{effortLow}},
		{name: "the forked workspace's when it names none", arrange: func(t *testing.T, f *fixture, spec *CreateSpec) {
			f.db.modelCatalogs = map[string]*conversationv1.ModelCatalog{"/config": effortCatalogOf("sonnet", effortLow)}
			source := f.workspaceInRepo(t, "source", spec.RepoDir)
			f.db.sessions[source.ID] = sessionstate.Session{Workspace: source.ID, Model: "sonnet", VendorSessionID: "vendor-1"}
			spec.ForkFrom = &source.ID
		}, wantArm: ArmCreateEffortNotSupported, wantModel: "sonnet", wantAccepted: []conversationv1.AgentEffortLevel{effortLow}},
		{name: "a forked transcript's model is not known", arrange: func(t *testing.T, f *fixture, spec *CreateSpec) {
			f.db.modelCatalogs = map[string]*conversationv1.ModelCatalog{"/config": effortCatalogOf("opus", effortHigh)}
			f.db.defaultModels = map[string]string{"/config": "opus"}
			_, spec.ForkTranscript = fileForkTranscript(t, "wire it")
		}, wantArm: ArmCreateEffortUnknown},
		{name: "a login that served no catalog", arrange: func(_ *testing.T, f *fixture, _ *CreateSpec) {
			f.db.defaultModels = map[string]string{"/config": "opus"}
		}, wantArm: ArmCreateEffortUnknown, wantModel: "opus"},
		{name: "a catalog stating nothing of the model's effort", arrange: func(_ *testing.T, f *fixture, spec *CreateSpec) {
			f.db.modelCatalogs = map[string]*conversationv1.ModelCatalog{"/config": catalogOf("opus")}
			spec.Model = "opus"
		}, wantArm: ArmCreateEffortUnknown, wantModel: "opus"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			spec := standardSpec(t, f)
			spec.Effort = effortHigh
			tt.arrange(t, f, &spec)
			registered := len(f.db.registered)

			// Act.
			_, err := f.verbs.Create(context.Background(), spec)

			// Assert.
			refusal := asRefusal(t, err, tt.wantArm)
			if refusal.Fields["effort"] != effortHigh || refusal.Fields["config_dir"] != "/config" || refusal.Fields["model"] != tt.wantModel {
				t.Errorf("fields = %v, want high, the login and the model %v", refusal.Fields, tt.wantModel)
			}
			if accepted, _ := refusal.Fields["accepted"].([]conversationv1.AgentEffortLevel); !slices.Equal(accepted, tt.wantAccepted) {
				t.Errorf("accepted = %v, want %v", accepted, tt.wantAccepted)
			}
			nothingSpent(t, f, registered)
			if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Message: refusal.Error()}); !ok {
				t.Errorf("records = %+v, want the refusal at INFO", f.log.logger.Records())
			}
		})
	}
}

func TestAForksSessionStartsUnderTheModelItsEffortWasCheckedAgainst(t *testing.T) {
	tests := []struct {
		name      string
		effort    conversationv1.AgentEffortLevel
		model     string
		wantModel string
	}{
		{name: "the source's, when it names an effort alone", effort: effortHigh, wantModel: "sonnet"},
		{name: "its own, when it names one", effort: effortHigh, model: "opus", wantModel: "opus"},
		{name: "none recorded, when it names no effort", wantModel: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f, parent, spec := forkFixture(t, nil)
			source := f.db.sessions[parent]
			source.Model = "sonnet"
			f.db.sessions[parent] = source
			catalog := effortCatalogOf("sonnet", effortHigh)
			catalog.Options = append(catalog.Options, effortCatalogOf("opus", effortHigh).Options...)
			f.db.modelCatalogs = map[string]*conversationv1.ModelCatalog{"/config": catalog}
			spec.Effort, spec.Model = tt.effort, tt.model

			// Act.
			_, err := f.verbs.Create(context.Background(), spec)

			// Assert.
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			if got := f.db.putSessions[0].Model; got != tt.wantModel {
				t.Errorf("recorded model = %q, want %q", got, tt.wantModel)
			}
		})
	}
}

func TestAFreshCreateNamingAnEffortRecordsNoModelItWasNotGiven(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.db.modelCatalogs = map[string]*conversationv1.ModelCatalog{"/config": effortCatalogOf("opus", effortHigh)}
	f.db.defaultModels = map[string]string{"/config": "opus"}
	spec := standardSpec(t, f)
	spec.Effort = effortHigh

	// Act.
	_, err := f.verbs.Create(context.Background(), spec)

	// Assert.
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got := f.db.putSessions[0].Model; got != "" {
		t.Errorf("recorded model = %q, want none: the login's default is no choice", got)
	}
}

func TestAForkOfAWorkspaceWithNoConversationIsRefusedAsSuchThoughItNamesAnEffort(t *testing.T) {
	// Arrange.
	f, parent, spec := forkFixture(t, nil)
	f.db.sessions[parent] = sessionstate.Session{Workspace: parent}
	registered := len(f.db.registered)
	spec.Effort = effortHigh

	// Act.
	_, err := f.verbs.Create(context.Background(), spec)

	// Assert.
	asRefusal(t, err, createRun{CreateSpec: spec}.forkRefusalArm())
	nothingSpent(t, f, registered)
}

func TestCreateSurfacesAFailedReadForItsEffort(t *testing.T) {
	const model = "could not read the model the create's effort is checked against"
	tests := []struct {
		name    string
		arrange func(f *fixture, spec *CreateSpec)
		message string
	}{
		{name: "the login's catalog", arrange: func(f *fixture, _ *CreateSpec) { f.db.modelCatalogErr = errors.New("db gone") },
			message: "could not read the login's model catalog"},
		{name: "the login's default model", arrange: func(f *fixture, _ *CreateSpec) { f.db.defaultModelErr = errors.New("db gone") }, message: model},
		{name: "the forked workspace's session", arrange: func(f *fixture, spec *CreateSpec) {
			source := ids.WorkspaceID("ws-source")
			spec.ForkFrom, f.db.sessionErr = &source, errors.New("db gone")
		}, message: model},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			spec := standardSpec(t, f)
			spec.Effort = effortHigh
			tt.arrange(f, &spec)

			// Act: the check alone, since a create reads the fork's source first.
			_, err := f.verbs.(*verbs).checkCreateEffort(context.Background(), f.log.logger, createRun{CreateSpec: spec}, spec.RepoDir)

			// Assert.
			if _, refused := AsRefusal(err); err == nil || refused {
				t.Fatalf("checkCreateEffort = %v, want a hard failure", err)
			}
			if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelError, Message: tt.message}); !ok {
				t.Errorf("records = %+v, want %q at ERROR", f.log.logger.Records(), tt.message)
			}
		})
	}
}
