package merge

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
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

func TestALandingIsStillToTellUntilItsLastEdgeIsReported(t *testing.T) {
	landedAt := deployStarted.Add(-time.Minute)
	inLineNow := func(h *harness) {
		h.db.queues[scopedKey(h)] = []mergestate.MergeQueueEntry{{Workspace: theWorkspace, State: mergestate.MergeAdmitted, Position: 1}}
	}
	recorded := func(t *testing.T, h *harness) {
		t.Helper()
		recordLandings(t, h, map[ids.WorkspaceID]time.Time{theWorkspace: landedAt})
	}
	judged := func(t *testing.T, h *harness) {
		t.Helper()
		if err := h.o.NoteDeployEnding(context.Background(), deployStarted, deploystate.DeployFinished); err != nil {
			t.Fatal(err)
		}
	}
	batched := func(t *testing.T, h *harness) {
		t.Helper()
		if _, err := h.db.UpdateQueueBatching(context.Background(), scopedKey(h), h.clock(), func(m *mergestate.QueueBatching) error {
			m.Landed = []mergestate.QueueBatch{{LandedHead: "made-1", LandedAt: landedAt, Members: []mergestate.BatchMember{{Workspace: theWorkspace}}}}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name    string
		checked bool
		arrange func(t *testing.T, h *harness)
		want    bool
	}{
		{name: "it merges nothing", checked: true},
		{name: "its merge is in line where deploys are checked", checked: true, arrange: func(_ *testing.T, h *harness) { inLineNow(h) }, want: true},
		{name: "its merge is in line where none are", arrange: func(_ *testing.T, h *harness) { inLineNow(h) }, want: true},
		{name: "its merge has left its line where none are"},
		{name: "its merge stands aside for repair, which is no landing", checked: true, arrange: func(_ *testing.T, h *harness) {
			h.db.queues[scopedKey(h)] = []mergestate.MergeQueueEntry{{Workspace: theWorkspace, State: mergestate.MergeRemediating, Position: 1}}
		}},
		{name: "its landing awaits its deploy's end", checked: true, arrange: recorded, want: true},
		{name: "its deploy has ended", checked: true, arrange: func(t *testing.T, h *harness) { recorded(t, h); judged(t, h) }},
		{name: "its batch's deploy has ended, though the batch names it still", checked: true, arrange: func(t *testing.T, h *harness) {
			batched(t, h)
			recorded(t, h)
			judged(t, h)
		}},
		{name: "its batch's deploy has ended before it left its line", checked: true, arrange: func(t *testing.T, h *harness) {
			batched(t, h)
			recorded(t, h)
			judged(t, h)
			inLineNow(h)
		}},
		{name: "its batch landed and its deploy has not ended", checked: true, arrange: func(t *testing.T, h *harness) {
			batched(t, h)
			recorded(t, h)
			inLineNow(h)
		}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			if tt.checked {
				checksDeploys(h)
				owe(t, h)
			}
			if tt.arrange != nil {
				tt.arrange(t, h)
			}

			// Act
			got, err := h.o.LandingStillToTell(context.Background(), theWorkspace)

			// Assert
			if err != nil || got != tt.want {
				t.Fatalf("LandingStillToTell = (%v, %v), want %v", got, err, tt.want)
			}
		})
	}
}

func TestWhetherALandingIsStillToTellThatCannotBeReadIsAnError(t *testing.T) {
	tests := []struct {
		name   string
		ws     ids.WorkspaceID
		breaks func(h *harness)
	}{
		{name: "the queues", ws: theWorkspace, breaks: func(h *harness) { h.db.allQueuesErr = errors.New("disk gone") }},
		{name: "the workspace", ws: "ws-none", breaks: func(*harness) {}},
		{name: "the batch of a merge in line", ws: theWorkspace, breaks: func(h *harness) {
			h.db.queues[scopedKey(h)] = []mergestate.MergeQueueEntry{{Workspace: theWorkspace, State: mergestate.MergeAdmitted, Position: 1}}
			h.db.batchingErr = errors.New("disk gone")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := checked(t)
			tt.breaks(h)

			// Act
			still, err := h.o.LandingStillToTell(context.Background(), tt.ws)

			// Assert
			if err == nil || still {
				t.Fatalf("LandingStillToTell = (%v, %v), want a failure", still, err)
			}
		})
	}
}

func TestADeploysEndIsToldBeforeItsLandingReadsAsTold(t *testing.T) {
	// Arrange: as the deploy's end is told, a reader asks after the landing.
	h := checked(t)
	owe(t, h)
	recordLandings(t, h, map[ids.WorkspaceID]time.Time{theWorkspace: deployStarted.Add(-time.Minute)})
	read := make(chan bool)
	asked := &askedMidJudgment{ask: func(told *atomic.Bool) {
		still, err := h.o.LandingStillToTell(context.Background(), theWorkspace)
		read <- err == nil && !still && told.Load()
	}}
	h.o.deps.Judgments = asked

	// Act
	err := h.o.NoteDeployEnding(context.Background(), deployStarted, deploystate.DeployFinished)

	// Assert
	if ok := <-read; err != nil || !ok {
		t.Fatalf("NoteDeployEnding = %v, and the landing read as told only after its deploy's end was = %v; want so", err, ok)
	}
}

// askedMidJudgment starts ask as a deploy's end reaches it, then counts it told.
type askedMidJudgment struct {
	ask  func(told *atomic.Bool)
	told atomic.Bool
}

func (a *askedMidJudgment) DeployJudged(DeployJudgment) {
	go a.ask(&a.told)
	a.told.Store(true)
}

func TestWhetherALandingAwaitsJudgmentInAnUnregisteredRepositoryIsAnError(t *testing.T) {
	// Arrange: the workspace's repository is not among the registered ones, so no
	// deploy's end can tell its landing.
	h := checked(t)
	record := h.db.workspaces[theWorkspace]
	record.Repo = "repo-gone"
	h.db.workspaces[theWorkspace] = record

	// Act
	_, awaitsErr := h.o.LandingAwaitsJudgment(context.Background(), theWorkspace)
	still, stillErr := h.o.LandingStillToTell(context.Background(), theWorkspace)

	// Assert
	if awaitsErr == nil || stillErr != nil || still {
		t.Fatalf("awaits: %v; still to tell = %v (%v); want a refusal, and nothing still to come", awaitsErr, still, stillErr)
	}
}
