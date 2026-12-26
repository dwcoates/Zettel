package merge

import (
	"context"
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/mergestate"
	"zettel/shared/dlog"
	"zettel/shared/ids"
)

// recordLandings records one queue landing per workspace, at the given
// seconds, in h's repository.
func recordLandings(t *testing.T, h *harness, landed map[ids.WorkspaceID]time.Time) {
	t.Helper()
	for ws, at := range landed {
		landing := mergestate.MergeLanding{Repo: scopedKey(h), Head: "head-" + string(ws), Path: mergestate.LandingThroughQueue,
			Branch: "branch-" + string(ws), Workspace: ws, WorkspaceName: string(ws), LandedAt: at}
		if _, err := h.db.checks().RecordMergeLanding(context.Background(), landing); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReleasingACheckTellsItsVerdictToTheLandingsItCovers(t *testing.T) {
	tests := []struct {
		name         string
		outcome      string
		wantDeployed bool
	}{
		{name: "an approval", outcome: DeployCheckApproved, wantDeployed: true},
		{name: "a deploy that changed nothing", outcome: DeployCheckUnchanged, wantDeployed: true},
		{name: "a quiet window", outcome: DeployCheckQuiet, wantDeployed: true},
		{name: "the repository checking its deploys no more", outcome: DeployCheckUnchecked, wantDeployed: true},
		{name: "an escalation released", outcome: DeployCheckEscalated},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := checked(t)
			owe(t, h)
			withLead(t, h)
			recordLandings(t, h, map[ids.WorkspaceID]time.Time{
				"ws-early":  deployStarted.Add(-time.Hour),
				"ws-latest": deployStarted.Add(-time.Minute),
				"ws-after":  deployStarted.Add(time.Minute),
			})

			// Act
			released, err := h.o.releaseCheck(context.Background(), deployCheckKey(h), *owedCheck(t, h), tt.outcome)

			// Assert
			if err != nil || !released {
				t.Fatalf("releaseCheck = (%v, %v), want released", released, err)
			}
			verdicts := h.judged.verdicts()
			if len(verdicts) != 1 {
				t.Fatalf("verdicts = %v, want one", verdicts)
			}
			got := verdicts[0]
			if got.Deployed != tt.wantDeployed || got.Outcome != tt.outcome || got.Repo != deployCheckKey(h) {
				t.Fatalf("verdict = %+v, want deployed %v for %s", got, tt.wantDeployed, tt.outcome)
			}
			if len(got.Landed) != 2 || (got.Landed[0] != "ws-early" && got.Landed[1] != "ws-early") ||
				(got.Landed[0] != "ws-latest" && got.Landed[1] != "ws-latest") {
				t.Fatalf("landed = %v, want the two landings before the checked deploy, never the one after", got.Landed)
			}
		})
	}
}

func TestACheckAReplacementReleasedNothingOfTellsNoVerdict(t *testing.T) {
	// Arrange
	h := checked(t)
	owe(t, h)
	withLead(t, h)
	recordLandings(t, h, map[ids.WorkspaceID]time.Time{"ws-a": deployStarted.Add(-time.Minute)})
	m := *owedCheck(t, h)
	m.OwedAt = deployStarted.Add(-time.Minute)

	// Act
	released, err := h.o.releaseCheck(context.Background(), deployCheckKey(h), m, DeployCheckApproved)

	// Assert
	if err != nil || released {
		t.Fatalf("releaseCheck = (%v, %v), want nothing released", released, err)
	}
	if verdicts := h.judged.verdicts(); len(verdicts) != 0 {
		t.Fatalf("verdicts = %v, want none for a check that was not released", verdicts)
	}
}

func TestACheckCoveringNoLandingTellsNoVerdict(t *testing.T) {
	// Arrange
	h := checked(t)
	owe(t, h)
	withLead(t, h)

	// Act
	_, err := h.o.releaseCheck(context.Background(), deployCheckKey(h), *owedCheck(t, h), DeployCheckApproved)

	// Assert
	if err != nil || len(h.judged.verdicts()) != 0 {
		t.Fatalf("releaseCheck = %v, verdicts = %v, want none", err, h.judged.verdicts())
	}
}

func TestReleasingACheckWithNoVerdictOutcomePanics(t *testing.T) {
	// Arrange
	h := checked(t)
	owe(t, h)
	withLead(t, h)
	recordLandings(t, h, map[ids.WorkspaceID]time.Time{"ws-a": deployStarted.Add(-time.Minute)})

	// Act
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("releaseCheck as superseded did not panic: it is no verdict on a deploy")
		}
	}()
	_, _ = h.o.releaseCheck(context.Background(), deployCheckKey(h), *owedCheck(t, h), DeployCheckSuperseded)
}

func TestACheckWhoseLandingsCannotBeReadTellsNoVerdictAndRecordsIt(t *testing.T) {
	// Arrange
	h := checked(t)
	owe(t, h)
	withLead(t, h)
	recordLandings(t, h, map[ids.WorkspaceID]time.Time{"ws-a": deployStarted.Add(-time.Minute)})
	m := *owedCheck(t, h)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	h.o.judgeLandings(ctx, deployCheckKey(h), m, DeployCheckApproved)

	// Assert
	if verdicts := h.judged.verdicts(); len(verdicts) != 0 {
		t.Fatalf("verdicts = %v, want none after a failed read", verdicts)
	}
	if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: opJudgment}); !ok {
		t.Fatalf("records = %v, want the failed read at ERROR", h.logs.Records())
	}
}

func TestALandingAwaitsJudgmentOnlyInACheckedRepositoryWhereItLanded(t *testing.T) {
	tests := []struct {
		name    string
		checked bool
		landed  bool
		want    bool
	}{
		{name: "landed in a checked repository", checked: true, landed: true, want: true},
		{name: "landed in a repository checking no deploys"},
		{name: "recorded nowhere, as a merge into a parent's branch", checked: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			if tt.checked {
				h = checked(t)
			}
			if tt.landed {
				recordLandings(t, h, map[ids.WorkspaceID]time.Time{theWorkspace: deployStarted})
			}

			// Act
			got, err := h.o.LandingAwaitsJudgment(context.Background(), theWorkspace)

			// Assert
			if err != nil || got != tt.want {
				t.Fatalf("LandingAwaitsJudgment = (%v, %v), want %v", got, err, tt.want)
			}
		})
	}
}

func TestASecondReleaseTellsNoVerdictToALandingAlreadyTold(t *testing.T) {
	// Arrange: one landing, told the verdict of a first release.
	h := checked(t)
	owe(t, h)
	withLead(t, h)
	recordLandings(t, h, map[ids.WorkspaceID]time.Time{"ws-a": deployStarted.Add(-time.Minute)})
	h.o.judgeLandings(context.Background(), deployCheckKey(h), *owedCheck(t, h), DeployCheckApproved)
	if told := h.judged.verdicts(); len(told) != 1 {
		t.Fatalf("first verdicts = %v, want one", told)
	}

	// Act
	h.o.judgeLandings(context.Background(), deployCheckKey(h), *owedCheck(t, h), DeployCheckApproved)

	// Assert
	if verdicts := h.judged.verdicts(); len(verdicts) != 1 {
		t.Fatalf("verdicts = %v, want the first only: a landing hears one verdict", verdicts)
	}
}

func TestALandingToldItsVerdictAwaitsJudgmentNoMore(t *testing.T) {
	// Arrange
	h := checked(t)
	owe(t, h)
	withLead(t, h)
	recordLandings(t, h, map[ids.WorkspaceID]time.Time{theWorkspace: deployStarted.Add(-time.Minute)})
	before, beforeErr := h.o.LandingAwaitsJudgment(context.Background(), theWorkspace)

	// Act
	h.o.judgeLandings(context.Background(), deployCheckKey(h), *owedCheck(t, h), DeployCheckApproved)
	after, afterErr := h.o.LandingAwaitsJudgment(context.Background(), theWorkspace)

	// Assert
	if beforeErr != nil || afterErr != nil || !before || after {
		t.Fatalf("awaits before %v (%v), after %v (%v); want true then false", before, beforeErr, after, afterErr)
	}
}

func TestADeploysEndIsToldToTheLandingsItCarried(t *testing.T) {
	tests := []struct {
		name         string
		ending       deploystate.DeployEnding
		takenOver    bool
		wantTold     bool
		wantDeployed bool
	}{
		{name: "rolled out", ending: deploystate.DeployFinished, wantTold: true, wantDeployed: true},
		{name: "rolled out, seen by the daemon that took it over", ending: deploystate.DeployFinished, takenOver: true, wantTold: true, wantDeployed: true},
		{name: "nothing to roll out", ending: deploystate.DeployUnchanged, wantTold: true, wantDeployed: true},
		{name: "stopped short", ending: deploystate.DeployStoppedShort, wantTold: true},
		{name: "a crash is no deploy", ending: deploystate.DaemonCrashed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := checked(t)
			owe(t, h)
			recordLandings(t, h, map[ids.WorkspaceID]time.Time{"ws-a": deployStarted.Add(-time.Minute), "ws-after": deployStarted.Add(time.Minute)})

			// Act
			var err error
			if tt.takenOver {
				err = h.o.NoteTakenOverDeployEnding(context.Background(), tt.ending)
			} else {
				err = h.o.NoteDeployEnding(context.Background(), deployStarted, tt.ending)
			}

			// Assert
			told := h.judged.verdicts()
			if err != nil || (len(told) == 1) != tt.wantTold {
				t.Fatalf("told %v (%v), want told %v", told, err, tt.wantTold)
			}
			if tt.wantTold && (told[0].Deployed != tt.wantDeployed || !slices.Equal(told[0].Landed, []ids.WorkspaceID{"ws-a"})) {
				t.Fatalf("told %+v, want ws-a alone, deployed %v", told[0], tt.wantDeployed)
			}
		})
	}
}

func TestACheckReleasedAfterItsDeploysEndTellsNothingMore(t *testing.T) {
	// Arrange
	h := checked(t)
	owe(t, h)
	withLead(t, h)
	recordLandings(t, h, map[ids.WorkspaceID]time.Time{"ws-a": deployStarted.Add(-time.Minute)})
	if err := h.o.NoteDeployEnding(context.Background(), deployStarted, deploystate.DeployFinished); err != nil {
		t.Fatal(err)
	}

	// Act
	released, err := h.o.releaseCheck(context.Background(), deployCheckKey(h), *owedCheck(t, h), DeployCheckEscalated)

	// Assert
	if told := h.judged.verdicts(); err != nil || !released || len(told) != 1 || !told[0].Deployed {
		t.Fatalf("released %v (%v), told %v; want the deploy's end alone", released, err, told)
	}
}

func TestABatchsMergeConcludingAfterItsDeployEndedIsNotToldAtItsLanding(t *testing.T) {
	tests := []struct {
		name     string
		recorded bool
		want     bool
	}{
		{name: "its landing was recorded, so the deploy's end told it", recorded: true, want: true},
		{name: "its landing was never recorded, so nothing else tells it"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := checked(t)
			owe(t, h)
			at := deployStarted.Add(-time.Minute)
			if _, err := h.db.UpdateQueueBatching(context.Background(), scopedKey(h), h.clock(), func(m *mergestate.QueueBatching) error {
				m.Landed = []mergestate.QueueBatch{{LandedHead: "made-1", LandedAt: at, Members: []mergestate.BatchMember{{Workspace: theWorkspace}}}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if tt.recorded {
				recordLandings(t, h, map[ids.WorkspaceID]time.Time{theWorkspace: at})
			}
			if err := h.o.NoteDeployEnding(context.Background(), deployStarted, deploystate.DeployFinished); err != nil {
				t.Fatal(err)
			}

			// Act
			got, err := h.o.LandingAwaitsJudgment(context.Background(), theWorkspace)

			// Assert
			if err != nil || got != tt.want {
				t.Fatalf("LandingAwaitsJudgment = (%v, %v), want %v", got, err, tt.want)
			}
		})
	}
}

func TestWhetherALandingAwaitsJudgmentInAnUnregisteredRepositoryIsAnError(t *testing.T) {
	// Arrange: the workspace's repository is not among the registered ones, so no
	// deploy's end can tell its landing.
	h := checked(t)
	record := h.db.workspaces[theWorkspace]
	record.Repo = "repo-gone"
	h.db.workspaces[theWorkspace] = record

	// Act
	_, err := h.o.LandingAwaitsJudgment(context.Background(), theWorkspace)

	// Assert
	if err == nil {
		t.Fatal("LandingAwaitsJudgment answered for a workspace of no registered repository")
	}
}
