package wsm

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/semver"
)

// beginFinish records workspace "remedy"'s finish of REPO at AT.
func beginFinish(t *testing.T, s *store, repo RepoKey, at time.Time, v *VersionIncrement) RemediationFinish {
	t.Helper()
	f, err := s.BeginRemediationFinish(context.Background(), RemediationFinish{Workspace: "remedy", Repo: repo, StartedAt: at, Version: v})
	if err != nil {
		t.Fatalf("BeginRemediationFinish: %v", err)
	}
	return f
}

func TestARemediationFinishBeginsAtItsGate(t *testing.T) {
	tests := []struct {
		name    string
		version *VersionIncrement
	}{
		{name: "a versioned finish keeps its increment", version: &VersionIncrement{Part: semver.Patch, ChangelogLine: "fix the reaper"}},
		{name: "an unversioned finish keeps none"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			repo := RepoKey(t.TempDir())

			// Act
			beginFinish(t, s, repo, instant, tt.version)
			got, err := s.RemediationFinishOf(context.Background(), "remedy")

			// Assert
			if err != nil || got == nil || got.Step != RemediationGating || !got.StepAt.Equal(instant) || got.GateRounds != 0 || !got.StartedAt.Equal(instant) {
				t.Fatalf("RemediationFinishOf = (%+v, %v), want it gating since %v", got, err, instant)
			}
			if (got.Version == nil) != (tt.version == nil) || (got.Version != nil && *got.Version != *tt.version) {
				t.Fatalf("version = %+v, want %+v", got.Version, tt.version)
			}
		})
	}
}

func TestALandingBeginsWithItsFinishAndAgainAfterEachDeploy(t *testing.T) {
	again := instant.Add(time.Hour)
	tests := []struct {
		name string
		move func(ctx context.Context, s *store) (bool, error)
		want time.Time
	}{
		{name: "a finish sent back to fix is the same landing", want: instant, move: func(ctx context.Context, s *store) (bool, error) {
			moved, _, err := s.SendRemediationBack(ctx, "remedy", RemediationGating, aFixerTurn, instant.Add(time.Minute))
			return moved, err
		}},
		{name: "a finish after a deploy is a new one", want: again, move: func(ctx context.Context, s *store) (bool, error) {
			return s.AdvanceRemediationFinish(ctx, "remedy", RemediationGating, RemediationDeployed, instant.Add(time.Minute))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			ctx := context.Background()
			repo := RepoKey(t.TempDir())
			if first := beginFinish(t, s, repo, instant, nil); !first.LandingStartedAt.Equal(instant) {
				t.Fatalf("the first landing began %v, want its finish's start", first.LandingStartedAt)
			}
			if ok, err := tt.move(ctx, s); err != nil || !ok {
				t.Fatalf("the finish's move = (%v, %v)", ok, err)
			}

			// Act
			got, err := s.BeginRemediationFinish(ctx, RemediationFinish{Workspace: "remedy", Repo: repo, StartedAt: again})

			// Assert
			stored, readErr := s.RemediationFinishOf(ctx, "remedy")
			if err != nil || readErr != nil || !got.LandingStartedAt.Equal(tt.want) || !stored.LandingStartedAt.Equal(tt.want) {
				t.Fatalf("answered %+v (%v), stored %+v (%v); want the landing began %v", got, err, stored, readErr, tt.want)
			}
		})
	}
}

func TestAFinishThePreviousBuildBeganIsOnItsFirstLanding(t *testing.T) {
	// Arrange
	path := fixtureAt(t, 273)
	execRaw(t, path, `INSERT INTO deploy_remediation_finishes (workspace_id, repo_key, step, step_at, started_at) VALUES ('remedy', '/w/doom', 'gating', 5000000, 5000000)`)

	// Act
	handle, err := Open(context.Background(), path, WithUnsyncedWrites())
	if err != nil {
		t.Fatalf("Open on a layout-273 database: %v", err)
	}
	defer handle.Close()

	// Assert
	f, err := handle.RemediationFinishOf(context.Background(), "remedy")
	if err != nil || f == nil || !f.LandingStartedAt.Equal(f.StartedAt) || f.StartedAt.UnixMilli() != 5 {
		t.Fatalf("finish %+v (%v), want its landing began with it", f, err)
	}
}

func TestARemediationFinishIsRefusedWhileItRuns(t *testing.T) {
	for _, step := range []RemediationStep{RemediationGating, RemediationLanding, RemediationDeploying} {
		t.Run(string(step), func(t *testing.T) {
			// Arrange
			s, log := testStore(t)
			repo := RepoKey(t.TempDir())
			beginFinish(t, s, repo, instant, nil)
			if step != RemediationGating {
				if ok, err := s.AdvanceRemediationFinish(context.Background(), "remedy", RemediationGating, step, instant); err != nil || !ok {
					t.Fatalf("AdvanceRemediationFinish = (%v, %v)", ok, err)
				}
			}

			// Act
			_, err := s.BeginRemediationFinish(context.Background(), RemediationFinish{Workspace: "remedy", Repo: repo, StartedAt: instant.Add(time.Minute)})

			// Assert
			if !errors.Is(err, ErrRemediationFinishing) {
				t.Fatalf("BeginRemediationFinish = %v, want ErrRemediationFinishing", err)
			}
			if loggedOperation(log, "daemon.wsm.begin_remediation_finish", "error") || !loggedOperation(log, "daemon.wsm.begin_remediation_finish", "debug") {
				t.Fatalf("records = %v, want the refusal at DEBUG: it is the store answering what was asked", log.Records())
			}
		})
	}
}

func TestAFinishAfterAFailedGateGatesAgainKeepingItsRounds(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ctx := context.Background()
	repo := RepoKey(t.TempDir())
	beginFinish(t, s, repo, instant, nil)
	sendBack(t, s, "remedy", instant.Add(time.Minute))
	again := instant.Add(time.Hour)
	v := &VersionIncrement{Part: semver.Minor, ChangelogLine: "again"}

	// Act
	got, err := s.BeginRemediationFinish(ctx, RemediationFinish{Workspace: "remedy", Repo: repo, StartedAt: again, Version: v})

	// Assert
	if err != nil || got.Step != RemediationGating || got.GateRounds != 1 || !got.StepAt.Equal(again) || !got.StartedAt.Equal(instant) || *got.Version != *v || got.SentBack != nil {
		t.Fatalf("BeginRemediationFinish = (%+v, %v), want gating again with one round and no brief", got, err)
	}
	stored, err := s.RemediationFinishOf(ctx, "remedy")
	if err != nil || stored == nil || stored.GateRounds != 1 || stored.Step != RemediationGating || *stored.Version != *v || stored.SentBack != nil {
		t.Fatalf("RemediationFinishOf = (%+v, %v), want what the finish answered", stored, err)
	}
}

func TestARemediationFinishAdvancesOnlyFromWhereItStands(t *testing.T) {
	tests := []struct {
		name     string
		from, to RemediationStep
		want     bool
		wantStep RemediationStep
	}{
		{name: "the gate passes into the landing", from: RemediationGating, to: RemediationLanding, want: true, wantStep: RemediationLanding},
		{name: "a move from a step it is not at changes nothing", from: RemediationLanding, to: RemediationDeploying, wantStep: RemediationGating},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			ctx := context.Background()
			beginFinish(t, s, RepoKey(t.TempDir()), instant, nil)

			// Act
			moved, err := s.AdvanceRemediationFinish(ctx, "remedy", tt.from, tt.to, instant.Add(time.Minute))

			// Assert
			if err != nil || moved != tt.want {
				t.Fatalf("AdvanceRemediationFinish = (%v, %v), want %v", moved, err, tt.want)
			}
			got, _ := s.RemediationFinishOf(ctx, "remedy")
			if got.Step != tt.wantStep || got.GateRounds != 0 {
				t.Fatalf("finish = %+v, want step %s with no round counted", got, tt.wantStep)
			}
		})
	}
}

func TestARemediationFinishRefusesAMoveItCannotMake(t *testing.T) {
	tests := []struct {
		name string
		to   RemediationStep
	}{
		{name: "to a step that is no step", to: "merged"},
		{name: "back to fixing with no brief", to: RemediationFixing},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := testStore(t)
			beginFinish(t, s, RepoKey(t.TempDir()), instant, nil)

			// Act
			moved, err := s.AdvanceRemediationFinish(context.Background(), "remedy", RemediationGating, tt.to, instant)

			// Assert
			if err == nil || moved {
				t.Fatalf("AdvanceRemediationFinish = (%v, %v), want it refused", moved, err)
			}
			if !loggedOperation(log, "daemon.wsm.advance_remediation_finish", "error") {
				t.Fatalf("the refusal was not recorded at ERROR: %v", log.Records())
			}
			if f, err := s.RemediationFinishOf(context.Background(), "remedy"); err != nil || f.Step != RemediationGating {
				t.Fatalf("finish = (%+v, %v), want it left at its gate", f, err)
			}
		})
	}
}

// aSentBack is the brief a test sends a finish back with.
var aSentBack = FixerTurn{ID: "turn-sent-back", Brief: "the gate failed; fix it", Origin: 2}

// sendBack sends WS's finish back from its gate at AT with aSentBack.
func sendBack(t *testing.T, s *store, ws WorkspaceID, at time.Time) {
	t.Helper()
	if moved, _, err := s.SendRemediationBack(context.Background(), ws, RemediationGating, aSentBack, at); err != nil || !moved {
		t.Fatalf("SendRemediationBack = (%v, %v)", moved, err)
	}
}

func TestSendRemediationBackRecordsItsBriefInTheOneWrite(t *testing.T) {
	tests := []struct {
		name string
		// check arranges the check the finish's queue owes, if any.
		check       func(t *testing.T, s *store, repo RepoKey)
		from        RemediationStep
		wantMoved   bool
		wantWatched bool
		// wantTurn is the brief the check records after.
		wantTurn FixerTurn
	}{
		{name: "a check whose fix is dispatched waits on the brief", from: RemediationGating, wantMoved: true, wantWatched: true, wantTurn: aSentBack,
			check: func(t *testing.T, s *store, repo RepoKey) {
				oweAt(t, s, repo, instant)
				dispatchAt(t, s, repo, instant)
			}},
		{name: "a check with no fix dispatched does not", from: RemediationGating, wantMoved: true,
			check: func(t *testing.T, s *store, repo RepoKey) { oweAt(t, s, repo, instant) }},
		{name: "another queue's dispatched check does not", from: RemediationGating, wantMoved: true,
			check: func(t *testing.T, s *store, _ RepoKey) {
				other := RepoKey(t.TempDir())
				oweAt(t, s, other, instant)
				dispatchAt(t, s, other, instant)
			}},
		{name: "a finish that is not where it was read is left, and so is its check", from: RemediationLanding, wantTurn: aFixerTurn,
			check: func(t *testing.T, s *store, repo RepoKey) {
				oweAt(t, s, repo, instant)
				dispatchAt(t, s, repo, instant)
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			ctx := context.Background()
			repo := RepoKey(t.TempDir())
			beginFinish(t, s, repo, instant, nil)
			tt.check(t, s, repo)
			at := instant.Add(time.Minute)

			// Act
			moved, watched, err := s.SendRemediationBack(ctx, "remedy", tt.from, aSentBack, at)

			// Assert
			if err != nil || moved != tt.wantMoved || watched != tt.wantWatched {
				t.Fatalf("SendRemediationBack = (%v, %v, %v), want (%v, %v)", moved, watched, err, tt.wantMoved, tt.wantWatched)
			}
			f, err := s.RemediationFinishOf(ctx, "remedy")
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantMoved && (f.Step != RemediationFixing || f.GateRounds != 1 || !f.StepAt.Equal(at) || f.SentBack == nil || *f.SentBack != aSentBack) {
				t.Fatalf("finish = %+v, want it fixing after one round with its brief", f)
			}
			if !tt.wantMoved && (f.Step != RemediationGating || f.GateRounds != 0 || f.SentBack != nil) {
				t.Fatalf("finish = %+v, want it left at its gate", f)
			}
			if m, err := s.DeployCheckOf(ctx, repo); err != nil || (m != nil && m.FixerTurn != tt.wantTurn) {
				t.Fatalf("check = (%+v, %v), want its fixer's brief %+v", m, err, tt.wantTurn)
			}
		})
	}
}

func TestSendRemediationBackRefusesAnIncompleteBrief(t *testing.T) {
	for _, tt := range []struct {
		name string
		turn FixerTurn
	}{
		{name: "no turn", turn: FixerTurn{Brief: "fix it"}},
		{name: "no text", turn: FixerTurn{ID: "turn-1"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := testStore(t)
			beginFinish(t, s, RepoKey(t.TempDir()), instant, nil)

			// Act
			moved, _, err := s.SendRemediationBack(context.Background(), "remedy", RemediationGating, tt.turn, instant)

			// Assert
			f, readErr := s.RemediationFinishOf(context.Background(), "remedy")
			if err == nil || moved || readErr != nil || f.Step != RemediationGating {
				t.Fatalf("SendRemediationBack = (%v, %v), finish (%+v, %v); want it refused and nothing written", moved, err, f, readErr)
			}
			assertLoggedError(t, log, "daemon.wsm.send_remediation_back")
		})
	}
}

func TestSendRemediationBackThatCannotBeWrittenAnswersNothingMoved(t *testing.T) {
	// Arrange: the check's half of the write fails, after the finish's.
	s, log := testStore(t)
	repo := RepoKey(t.TempDir())
	beginFinish(t, s, repo, instant, nil)
	oweAt(t, s, repo, instant)
	dispatchAt(t, s, repo, instant)
	if _, err := s.db().Exec(`CREATE TRIGGER no_turn BEFORE UPDATE OF mediation_fixer_turn ON merge_queue_repos BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}

	// Act
	moved, watched, err := s.SendRemediationBack(context.Background(), "remedy", RemediationGating, aSentBack, instant)

	// Assert
	f, readErr := s.RemediationFinishOf(context.Background(), "remedy")
	if err == nil || moved || watched || readErr != nil || f.Step != RemediationGating || f.SentBack != nil {
		t.Fatalf("SendRemediationBack = (%v, %v, %v), finish (%+v, %v); want the failure and neither half written", moved, watched, err, f, readErr)
	}
	assertLoggedError(t, log, "daemon.wsm.send_remediation_back")
}

func TestAFinishSentBackByAnOlderBuildReadsWithNoBrief(t *testing.T) {
	// Arrange: that build moves the step alone.
	s, _ := testStore(t)
	beginFinish(t, s, RepoKey(t.TempDir()), instant, nil)
	if _, err := s.db().Exec(`UPDATE deploy_remediation_finishes SET step = 'fixing', gate_rounds = gate_rounds + 1`); err != nil {
		t.Fatal(err)
	}

	// Act
	f, err := s.RemediationFinishOf(context.Background(), "remedy")

	// Assert
	if err != nil || f.Step != RemediationFixing || f.SentBack != nil {
		t.Fatalf("RemediationFinishOf = (%+v, %v), want it fixing with no brief", f, err)
	}
}

func TestAFinishSentBackWithATurnAndNoBriefIsADecodeError(t *testing.T) {
	// Arrange
	s, log := testStore(t)
	beginFinish(t, s, RepoKey(t.TempDir()), instant, nil)
	sendBack(t, s, "remedy", instant)
	if _, err := s.db().Exec(`UPDATE deploy_remediation_finishes SET sent_back_brief = NULL`); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := s.RemediationFinishOf(context.Background(), "remedy")

	// Assert
	var decode *DecodeError
	if !errors.As(err, &decode) || decode.Table != "deploy_remediation_finishes" || decode.Row != "remedy" || decode.Field != "sent_back_brief" {
		t.Fatalf("err = %v, want a DecodeError naming the finish's brief", err)
	}
	assertLoggedError(t, log, "daemon.wsm.remediation_finish_of")
}

func TestTheSentBackStepIsAdditiveAndLeavesEveryFinishWithNoBrief(t *testing.T) {
	// Arrange
	step := migrationTo(t, 273)
	path := fixtureAt(t, 272)
	execRaw(t, path, `INSERT INTO deploy_remediation_finishes (workspace_id, repo_key, step, step_at, started_at) VALUES ('remedy', '/repo/.git', 'fixing', 1, 1)`)

	// Act
	execRaw(t, path, step.DDL)

	// Assert
	if step.Name != "remediation_sent_back" || step.Kind != MigrationAdditive {
		t.Fatalf("migration 273 = %+v, want the send-back's columns, additive", step)
	}
	if got := rawScalar[int](t, path, `SELECT count(*) FROM deploy_remediation_finishes WHERE sent_back_turn IS NULL AND sent_back_brief IS NULL AND sent_back_origin IS NULL`); got != 1 {
		t.Fatalf("finishes with no brief = %d, want the one there", got)
	}
}

func TestARemediationFinishRefusesOneNamingNoWorkspace(t *testing.T) {
	// Arrange
	s, log := testStore(t)

	// Act
	_, err := s.BeginRemediationFinish(context.Background(), RemediationFinish{Repo: RepoKey(t.TempDir()), StartedAt: instant})

	// Assert
	if err == nil {
		t.Fatal("BeginRemediationFinish recorded a finish of no workspace")
	}
	if !loggedOperation(log, "daemon.wsm.begin_remediation_finish", "error") {
		t.Fatalf("the refusal was not recorded at ERROR: %v", log.Records())
	}
	if all, _ := s.RemediationFinishes(context.Background()); len(all) != 0 {
		t.Fatalf("RemediationFinishes = %+v, want none recorded", all)
	}
}

func TestRemediationFinishesListsEveryFinishOldestFirstUntilItEnds(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ctx := context.Background()
	for i, ws := range []WorkspaceID{"second", "first"} {
		at := instant.Add(time.Duration(1-i) * time.Minute)
		if _, err := s.BeginRemediationFinish(ctx, RemediationFinish{Workspace: ws, Repo: RepoKey(t.TempDir()), StartedAt: at}); err != nil {
			t.Fatal(err)
		}
	}

	// Act
	ended, err := s.EndRemediationFinish(ctx, "first")
	all, readErr := s.RemediationFinishes(ctx)

	// Assert
	if err != nil || !ended {
		t.Fatalf("EndRemediationFinish = (%v, %v), want it ended", ended, err)
	}
	if readErr != nil || len(all) != 1 || all[0].Workspace != "second" {
		t.Fatalf("RemediationFinishes = (%+v, %v), want only second", all, readErr)
	}
	if again, err := s.EndRemediationFinish(ctx, "first"); err != nil || again {
		t.Fatalf("EndRemediationFinish again = (%v, %v), want nothing ended", again, err)
	}
}

func TestARemediationLandingRecordsItsHeadAndAddsItsPaths(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ctx := context.Background()
	beginFinish(t, s, RepoKey(t.TempDir()), instant, nil)
	land := func(head string, paths ...string) {
		t.Helper()
		if ok, err := s.AdvanceRemediationFinish(ctx, "remedy", RemediationGating, RemediationLanding, instant); err != nil || !ok {
			t.Fatalf("AdvanceRemediationFinish = (%v, %v)", ok, err)
		}
		if ok, err := s.RecordRemediationLanded(ctx, "remedy", head, paths, instant.Add(time.Minute)); err != nil || !ok {
			t.Fatalf("RecordRemediationLanded = (%v, %v)", ok, err)
		}
	}
	land("abc", "daemon/b.go", "daemon/a.go")
	if ok, err := s.AdvanceRemediationFinish(ctx, "remedy", RemediationDeploying, RemediationDeployed, instant); err != nil || !ok {
		t.Fatalf("AdvanceRemediationFinish = (%v, %v)", ok, err)
	}
	if _, err := s.BeginRemediationFinish(ctx, RemediationFinish{Workspace: "remedy", Repo: RepoKey(t.TempDir()), StartedAt: instant.Add(time.Hour)}); err != nil {
		t.Fatalf("a restored workspace's finish after its deploy: %v", err)
	}

	// Act
	land("def", "daemon/a.go", "webapp/c.ts")
	got, err := s.RemediationFinishOf(ctx, "remedy")

	// Assert
	want := []string{"daemon/a.go", "daemon/b.go", "webapp/c.ts"}
	if err != nil || got.Step != RemediationDeploying || got.LandedHead != "def" || strings.Join(got.LandedPaths, ",") != strings.Join(want, ",") {
		t.Fatalf("RemediationFinishOf = (%+v, %v), want deploying at def having changed %v", got, err, want)
	}
}

func TestARemediationLandingIsRecordedOnlyWhileLanding(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	beginFinish(t, s, RepoKey(t.TempDir()), instant, nil)

	// Act
	ok, err := s.RecordRemediationLanded(context.Background(), "remedy", "abc", nil, instant)

	// Assert
	if err != nil || ok {
		t.Fatalf("RecordRemediationLanded while gating = (%v, %v), want nothing recorded", ok, err)
	}
}

func TestARemediationLandingRefusesOneNamingNoHead(t *testing.T) {
	// Arrange
	s, log := testStore(t)

	// Act
	_, err := s.RecordRemediationLanded(context.Background(), "remedy", "", nil, instant)

	// Assert
	if err == nil || !loggedOperation(log, "daemon.wsm.record_remediation_landed", "error") {
		t.Fatalf("RecordRemediationLanded = %v, want a refusal recorded at ERROR: %v", err, log.Records())
	}
}

func TestEndRemediationFinishesOfEndsOnlyThatQueuesFinishes(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ctx := context.Background()
	ended, kept := RepoKey(t.TempDir()), RepoKey(t.TempDir())
	for ws, repo := range map[WorkspaceID]RepoKey{"a": ended, "b": ended, "c": kept} {
		finishAt(t, s, ws, repo, false, RemediationDeployed)
	}

	// Act
	n, err := s.EndRemediationFinishesOf(ctx, ended)
	all, _ := s.RemediationFinishes(ctx)

	// Assert
	if err != nil || n != 2 || len(all) != 1 || all[0].Workspace != "c" {
		t.Fatalf("EndRemediationFinishesOf = (%d, %v) leaving %+v, want 2 ended and c kept", n, err, all)
	}
}

func TestAChainsEndKeepsADeployEscalationsFinish(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ctx := context.Background()
	repo := RepoKey(t.TempDir())
	for _, ws := range []WorkspaceID{"remedy", "escalation"} {
		finishAt(t, s, ws, repo, ws == "escalation", RemediationDeployed)
	}

	// Act
	n, err := s.EndRemediationFinishesOf(ctx, repo)
	all, _ := s.RemediationFinishes(ctx)

	// Assert
	if err != nil || n != 1 || len(all) != 1 || all[0].Workspace != "escalation" {
		t.Fatalf("EndRemediationFinishesOf = (%d, %v) leaving %+v, want the chain's remediation ended and the escalation kept", n, err, all)
	}
}

func TestAChainsEndKeepsAFinishStillUnderWay(t *testing.T) {
	tests := []struct {
		name string
		step RemediationStep
	}{
		{name: "a finish gating is kept", step: RemediationGating},
		{name: "a finish sent back to fix is kept", step: RemediationFixing},
		{name: "a finish landing is kept", step: RemediationLanding},
		{name: "a finish starting its deploy is kept", step: RemediationDeploying},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			ctx := context.Background()
			repo := RepoKey(t.TempDir())
			finishAt(t, s, "remedy", repo, false, tt.step)

			// Act
			n, err := s.EndRemediationFinishesOf(ctx, repo)
			f, readErr := s.RemediationFinishOf(ctx, "remedy")

			// Assert
			if err != nil || n != 0 {
				t.Fatalf("EndRemediationFinishesOf = (%d, %v), want nothing ended", n, err)
			}
			if readErr != nil || f == nil || f.Step != tt.step {
				t.Fatalf("RemediationFinishOf = (%+v, %v), want the finish kept at %s", f, readErr, tt.step)
			}
		})
	}
}

// finishAt begins WS's finish of REPO, serving an escalation when SERVES, and
// walks it to STEP through the store's own steps.
func finishAt(t *testing.T, s *store, ws WorkspaceID, repo RepoKey, serves bool, step RemediationStep) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.BeginRemediationFinish(ctx, RemediationFinish{Workspace: ws, Repo: repo, StartedAt: instant, ServesEscalation: serves}); err != nil {
		t.Fatal(err)
	}
	walk := map[RemediationStep][]RemediationStep{
		RemediationGating:    nil,
		RemediationLanding:   {RemediationLanding},
		RemediationDeploying: {RemediationLanding, RemediationDeploying},
		RemediationDeployed:  {RemediationLanding, RemediationDeploying, RemediationDeployed},
	}[step]
	if step == RemediationFixing {
		sendBack(t, s, ws, instant)
		return
	}
	from := RemediationGating
	for _, to := range walk {
		if moved, err := s.AdvanceRemediationFinish(ctx, ws, from, to, instant); err != nil || !moved {
			t.Fatalf("AdvanceRemediationFinish(%s -> %s) = (%v, %v)", from, to, moved, err)
		}
		from = to
	}
}

func TestAPassedRemediationGateRecordsTheCommitItPassedOn(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	beginFinish(t, s, RepoKey(t.TempDir()), instant, nil)

	// Act
	moved, err := s.PassRemediationGate(context.Background(), "remedy", "abc", instant)
	f, _ := s.RemediationFinishOf(context.Background(), "remedy")

	// Assert
	if err != nil || !moved || f.Step != RemediationLanding || f.GatedHead != "abc" {
		t.Fatalf("PassRemediationGate = (%v, %v), finish %+v; want it landing at abc", moved, err, f)
	}
}

func TestAPassedRemediationGateNamingNoCommitIsRefused(t *testing.T) {
	// Arrange
	s, log := testStore(t)
	beginFinish(t, s, RepoKey(t.TempDir()), instant, nil)

	// Act
	_, err := s.PassRemediationGate(context.Background(), "remedy", "", instant)

	// Assert
	if err == nil || !loggedOperation(log, "daemon.wsm.pass_remediation_gate", "error") {
		t.Fatalf("PassRemediationGate = %v, want a refusal recorded at ERROR", err)
	}
}

func TestALandingFinishWithNoGatedCommitGoesBackToItsGate(t *testing.T) {
	tests := []struct {
		name      string
		step      RemediationStep
		gatedHead string
		want      RemediationStep
	}{
		{name: "a landing recorded before the gated commit was goes back to its gate", step: RemediationLanding, want: RemediationGating},
		{name: "a landing naming its gated commit stays", step: RemediationLanding, gatedHead: "abc", want: RemediationLanding},
		{name: "a finish past its landing stays", step: RemediationDeploying, want: RemediationDeploying},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			beginFinish(t, s, RepoKey(t.TempDir()), instant, nil)
			if _, err := s.db().Exec(`UPDATE deploy_remediation_finishes SET step = ?, gated_head = ?`, string(tt.step), tt.gatedHead); err != nil {
				t.Fatal(err)
			}

			// Act
			if _, err := s.db().Exec(remediationUngatedLandingsDDL); err != nil {
				t.Fatalf("the layout-149 step: %v", err)
			}

			// Assert
			f, err := s.RemediationFinishOf(context.Background(), "remedy")
			if err != nil || f.Step != tt.want {
				t.Fatalf("finish = %+v (%v), want step %s", f, err, tt.want)
			}
		})
	}
}

func TestAFinishKeepsWhetherItServesAnEscalation(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{name: "a dispatched fix's finish is its chain's"},
		{name: "an escalation's finish serves it", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			ctx := context.Background()
			repo := RepoKey(t.TempDir())

			// Act
			begun, err := s.BeginRemediationFinish(ctx, RemediationFinish{Workspace: "lead", Repo: repo, StartedAt: instant, ServesEscalation: tt.want})

			// Assert
			read, readErr := s.RemediationFinishOf(ctx, "lead")
			if err != nil || readErr != nil || begun.ServesEscalation != tt.want || read == nil || read.ServesEscalation != tt.want {
				t.Fatalf("Begin = (%+v, %v), read (%+v, %v); want serves escalation %v", begun, err, read, readErr, tt.want)
			}
		})
	}
}

func TestARebegunFinishTakesTheKindOfItsNewWork(t *testing.T) {
	// Arrange: the lead's escalation fix deployed; it now fixes a dispatch.
	s, _ := testStore(t)
	ctx := context.Background()
	repo := RepoKey(t.TempDir())
	if _, err := s.BeginRemediationFinish(ctx, RemediationFinish{Workspace: "lead", Repo: repo, StartedAt: instant, ServesEscalation: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdvanceRemediationFinish(ctx, "lead", RemediationGating, RemediationDeployed, instant); err != nil {
		t.Fatal(err)
	}

	// Act
	begun, err := s.BeginRemediationFinish(ctx, RemediationFinish{Workspace: "lead", Repo: repo, StartedAt: instant.Add(time.Hour)})

	// Assert
	read, _ := s.RemediationFinishOf(ctx, "lead")
	if err != nil || begun.ServesEscalation || read.ServesEscalation {
		t.Fatalf("Begin = (%+v, %v), read %+v; want the dispatch's kind", begun, err, read)
	}
}

func TestTheBackfillMarksAnEarlierEscalationsFinish(t *testing.T) {
	// Arrange: a file at layout 166 with two finishes, one of an escalation.
	path := fixtureAt(t, 166)
	for _, ws := range []string{"remedy", "escalation"} {
		execRaw(t, path, `INSERT INTO deploy_remediation_finishes (workspace_id, repo_key, step, step_at, started_at) VALUES (?, '/tmp/repo', 'gating', 1, 1)`, ws)
	}
	execRaw(t, path, `INSERT INTO deploy_escalations (workspace_id, repo_key, made_at) VALUES ('escalation', '/tmp/repo', 1)`)

	// Act
	execRaw(t, path, remediationEscalationDDL)

	// Assert
	remedy := rawScalar[int](t, path, `SELECT serves_escalation FROM deploy_remediation_finishes WHERE workspace_id = 'remedy'`)
	escalation := rawScalar[int](t, path, `SELECT serves_escalation FROM deploy_remediation_finishes WHERE workspace_id = 'escalation'`)
	if remedy != 0 || escalation != 1 {
		t.Fatalf("serves_escalation remedy %d, escalation %d; want only the escalation's finish marked", remedy, escalation)
	}
}

func TestDeployCheckHoldOfReadsTheCheckAndTheQueuesFinishesTogether(t *testing.T) {
	tests := []struct {
		name         string
		owe          bool
		finishHere   bool
		finishThere  bool
		wantCheck    bool
		wantFinishes []WorkspaceID
	}{
		{name: "a queue with neither reads nothing holding it"},
		{name: "an owed check is read", owe: true, wantCheck: true},
		{name: "a finish of the queue is read with no check owed", finishHere: true, wantFinishes: []WorkspaceID{"remedy"}},
		{name: "a check and a finish are read together", owe: true, finishHere: true, wantCheck: true, wantFinishes: []WorkspaceID{"remedy"}},
		{name: "another queue's finish is not this queue's", finishThere: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			ctx := context.Background()
			repo, other := RepoKey(t.TempDir()), RepoKey(t.TempDir())
			if tt.owe {
				if _, err := s.OweDeployCheck(ctx, repo, instant, ""); err != nil {
					t.Fatal(err)
				}
			}
			if tt.finishHere {
				beginFinish(t, s, repo, instant, nil)
			}
			if tt.finishThere {
				if _, err := s.BeginRemediationFinish(ctx, RemediationFinish{Workspace: "elsewhere", Repo: other, StartedAt: instant}); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			got, err := s.DeployCheckHoldOf(ctx, repo)

			// Assert
			if err != nil {
				t.Fatalf("DeployCheckHoldOf: %v", err)
			}
			if (got.DeployCheck != nil) != tt.wantCheck || (got.DeployCheck != nil && !got.DeployCheck.OwedAt.Equal(instant)) {
				t.Fatalf("deploy check = %+v, want owed %v", got.DeployCheck, tt.wantCheck)
			}
			var finishes []WorkspaceID
			for _, f := range got.Finishes {
				finishes = append(finishes, f.Workspace)
			}
			if strings.Join(workspaceStrings(finishes), ",") != strings.Join(workspaceStrings(tt.wantFinishes), ",") {
				t.Fatalf("finishes = %v, want %v", finishes, tt.wantFinishes)
			}
		})
	}
}

func TestDeployCheckHoldOfAnswersAndRecordsAFailedRead(t *testing.T) {
	// Arrange
	s, log := testStore(t)
	repo := RepoKey(t.TempDir())
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := s.DeployCheckHoldOf(context.Background(), repo)

	// Assert
	if err == nil {
		t.Fatal("DeployCheckHoldOf on a closed store = nil error, want the read's failure")
	}
	if !loggedOperation(log, "daemon.wsm.deploy_check_hold_of", "error") {
		t.Fatalf("records = %v, want the failed read at ERROR", log.Records())
	}
}

// workspaceStrings spells WS as strings, for a comparison.
func workspaceStrings(ws []WorkspaceID) []string {
	out := make([]string, 0, len(ws))
	for _, w := range ws {
		out = append(out, string(w))
	}
	return out
}

// finishCovered reads WS's finish's step and covered flag.
func finishCovered(t *testing.T, s DB, ws WorkspaceID) (RemediationStep, bool) {
	t.Helper()
	f, err := s.RemediationFinishOf(context.Background(), ws)
	if err != nil || f == nil {
		t.Fatalf("RemediationFinishOf = (%+v, %v), want one", f, err)
	}
	return f.Step, f.Covered
}

func TestADeploysCommitCoversOnlyAFinishDeploying(t *testing.T) {
	tests := []struct {
		name         string
		deploying    bool
		wantCovered  bool
		wantFinishes int
	}{
		{name: "a finish deploying is covered", deploying: true, wantCovered: true, wantFinishes: 1},
		{name: "a finish still gating is not"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			repo := RepoKey(t.TempDir())
			if tt.deploying {
				finishDeploying(t, s, repo, "remedy", instant)
			} else {
				beginFinish(t, s, repo, instant, nil)
			}

			// Act
			got, err := s.CoverDeployingLandings(context.Background())

			// Assert
			_, covered := finishCovered(t, s, "remedy")
			if err != nil || got.Finishes != tt.wantFinishes || covered != tt.wantCovered {
				t.Fatalf("CoverDeployingLandings = (%+v, %v), covered %v; want %d finishes, covered %v", got, err, covered, tt.wantFinishes, tt.wantCovered)
			}
		})
	}
}

func TestOwingACheckDeploysOnlyTheFinishItsDeployCovered(t *testing.T) {
	tests := []struct {
		name     string
		covered  bool
		wantStep RemediationStep
	}{
		{name: "a covered finish is deployed at the check's deploy", covered: true, wantStep: RemediationDeployed},
		{name: "a finish its deploy did not cover keeps deploying", wantStep: RemediationDeploying},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			repo := RepoKey(t.TempDir())
			finishDeploying(t, s, repo, "remedy", instant)
			if tt.covered {
				coverLandings(t, s)
			}
			at := instant.Add(time.Minute)

			// Act
			_, err := s.OweDeployCheck(context.Background(), repo, at, "")

			// Assert
			f, readErr := s.RemediationFinishOf(context.Background(), "remedy")
			if err != nil || readErr != nil || f == nil || f.Step != tt.wantStep {
				t.Fatalf("OweDeployCheck = %v; finish (%+v, %v), want step %s", err, f, readErr, tt.wantStep)
			}
			if tt.wantStep == RemediationDeployed && !f.StepAt.Equal(at) {
				t.Fatalf("deployed at %v, want the check's deploy %v", f.StepAt, at)
			}
		})
	}
}

func TestALandingClearsTheFinishsCover(t *testing.T) {
	// Arrange: an earlier landing was covered, and the finish was sent
	// back to gate and lands again.
	s, _ := testStore(t)
	repo := RepoKey(t.TempDir())
	finishDeploying(t, s, repo, "remedy", instant)
	coverLandings(t, s)
	oweAt(t, s, repo, instant.Add(time.Minute))

	// Act
	finishDeploying(t, s, repo, "remedy", instant.Add(2*time.Minute))

	// Assert
	if step, covered := finishCovered(t, s, "remedy"); step != RemediationDeploying || covered {
		t.Fatalf("finish at %s covered %v, want deploying and uncovered", step, covered)
	}
}

// deployingFinishRows is a remediation's finish, deploying before coverage was
// recorded.
var deployingFinishRows = commonCarry.rows("a deploying remediation finish", 206, func(_ *testing.T, write rowWriter) {
	write(`INSERT INTO deploy_remediation_finishes (workspace_id, repo_key, step, step_at, started_at) VALUES ('remedy', '/w/doom', 'deploying', 1, 1)`)
})

func TestTheMigrationReadsAnEarlierDeployingFinishAsUncovered(t *testing.T) {
	// Act
	s := deployingFinishRows.open(t)

	// Assert
	if step, covered := finishCovered(t, s, "remedy"); step != RemediationDeploying || covered {
		t.Fatalf("finish at %s covered %v, want deploying and uncovered", step, covered)
	}
}

func TestEndStoppedRemediationFinishEndsOnlyTheFinishJudged(t *testing.T) {
	sendBack := func(t *testing.T, s *store) {
		t.Helper()
		if moved, _, err := s.SendRemediationBack(context.Background(), "remedy", RemediationGating, aSentBack, instant); err != nil || !moved {
			t.Fatalf("SendRemediationBack = (%v, %v)", moved, err)
		}
	}
	tests := []struct {
		name     string
		arrange  func(t *testing.T, s *store)
		sentBack TurnID
		want     bool
	}{
		{name: "one sent back with that brief is ended", arrange: sendBack, sentBack: aSentBack.ID, want: true},
		{name: "one sent back with another brief stands", arrange: sendBack, sentBack: "t-other"},
		{name: "one sent back with a brief on record is not one with none", arrange: sendBack},
		{name: "one its lead made again is gating and stands", sentBack: aSentBack.ID, arrange: func(t *testing.T, s *store) {
			sendBack(t, s)
			f, err := s.RemediationFinishOf(context.Background(), "remedy")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.BeginRemediationFinish(context.Background(), RemediationFinish{Workspace: "remedy", Repo: f.Repo, StartedAt: instant.Add(time.Minute)}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "one an older build sent back with no brief is ended", want: true, arrange: func(t *testing.T, s *store) {
			sendBack(t, s)
			if _, err := s.db().Exec(`UPDATE deploy_remediation_finishes SET sent_back_turn = NULL, sent_back_brief = NULL, sent_back_origin = NULL`); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			beginFinish(t, s, RepoKey(t.TempDir()), instant, nil)
			tt.arrange(t, s)

			// Act
			ended, err := s.EndStoppedRemediationFinish(context.Background(), "remedy", tt.sentBack)

			// Assert
			left, readErr := s.RemediationFinishOf(context.Background(), "remedy")
			if err != nil || readErr != nil || ended != tt.want || (left == nil) != tt.want {
				t.Fatalf("EndStoppedRemediationFinish = (%v, %v), left %+v (%v); want it ended %v", ended, err, left, readErr, tt.want)
			}
		})
	}
}
