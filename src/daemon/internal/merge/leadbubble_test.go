package merge

import (
	"context"
	"errors"
	"testing"
	"time"

	"zettel/daemon/internal/mergerecord"
	"zettel/daemon/internal/state/deploystate"
	frontendv1 "zettel/proto/frontend/v1"
	"zettel/shared/dlog"
	"zettel/shared/ids"
)

// liveReload is a deploy's hot reload at work: one service done, one waiting.
func liveReload() *frontendv1.FeedHotReload {
	words := &frontendv1.FeedHotReloadWords{Text: "w"}
	return &frontendv1.FeedHotReload{
		State: &frontendv1.FeedHotReload_Live{Live: &frontendv1.FeedMergeTabLive{StartedAtMs: 6000}},
		Services: []*frontendv1.FeedHotReloadService{
			{State: &frontendv1.FeedHotReloadState{State: &frontendv1.FeedHotReloadState_Done{Done: &frontendv1.FeedHotReloadDone{Words: words}}}},
			{State: &frontendv1.FeedHotReloadState{State: &frontendv1.FeedHotReloadState_Waiting{Waiting: &frontendv1.FeedHotReloadWaiting{Words: words}}}},
		},
	}
}

// settledReload is a deploy's hot reload that ended at 9000, failed with FAILURE
// when it is not empty.
func settledReload(failure string) *frontendv1.FeedHotReload {
	_, settled := tabState{startedMS: 6000, settled: true, endedMS: 9000, failure: failure}.badge()
	return &frontendv1.FeedHotReload{State: &frontendv1.FeedHotReload_Settled{Settled: settled}}
}

// lastReload is the last drawing of a hot reload in WS's feed.
func lastReload(t *testing.T, h *harness, ws ids.WorkspaceID) *frontendv1.FeedMergeTab {
	t.Helper()
	h.feed.mu.Lock()
	defer h.feed.mu.Unlock()
	var out *frontendv1.FeedMergeTab
	for _, r := range h.feed.rows {
		if r.WS == ws && r.Row.GetMergeTab().GetHotReload() != nil {
			out = r.Row.GetMergeTab()
		}
	}
	if out == nil {
		t.Fatalf("no hot reload was drawn in %s's feed", ws)
	}
	return out
}

// landedLead is ws-fixer's landing, handed to its deploy.
func landedLead(t *testing.T, h *harness) deploystate.RemediationFinish {
	t.Helper()
	f := landingWith(t, h, gatePassed)
	h.o.landingLanded(f.Workspace, f.LandingStartedAt)
	return f
}

func TestALandingIsDeployingUntilItsReloadSettles(t *testing.T) {
	tests := []struct {
		name, failure, want string
	}{
		{name: "it succeeded", want: "merged"},
		{name: "it failed", failure: "the build failed", want: "merge failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := finishing(t)
			f := landedLead(t, h)
			landing := h.o.TakeLanded(f.Workspace)
			h.o.Reloading(f.Workspace, landing, 6000, liveReload())
			h.o.landingEnded(f.Workspace, f.LandingStartedAt, true, "abc1234")
			if word := lastLanding(t, h).GetHead().GetRecord().GetWord().GetText(); word != "deploying" {
				t.Fatalf("the landing reads %q while its deploy reloads, want deploying", word)
			}

			// Act
			h.o.Reloading(f.Workspace, landing, 6000, settledReload(tt.failure))

			// Assert
			last := lastLanding(t, h)
			if got := last.GetHead().GetRecord().GetWord().GetText(); got != tt.want || (last.GetSuccess() != nil) != (tt.failure == "") {
				t.Fatalf("landing %v, want it %s", last, tt.want)
			}
			if tt.failure == "" && last.GetSuccess().GetCommit() != "abc1234" {
				t.Fatalf("landed on %q, want the commit its finish named", last.GetSuccess().GetCommit())
			}
			tab := lastReload(t, h, f.Workspace)
			steps := last.GetHead().GetRecord().GetTabs()
			deploying := steps[len(steps)-1].GetSteps()
			if tab.GetStepId() != deploying[len(deploying)-1].GetId() || tab.GetHotReload().GetSettled() == nil {
				t.Fatalf("reload %v, want it settled as the detail of the deploying step", tab)
			}
		})
	}
}

func TestOneDeployTakesALanding(t *testing.T) {
	// Arrange
	h := finishing(t)
	f := landedLead(t, h)

	// Act
	first, second := h.o.TakeLanded(f.Workspace), h.o.TakeLanded(f.Workspace)

	// Assert
	if first != f.LandingStartedAt.UnixMilli() || second != 0 {
		t.Fatalf("taken %d then %d, want the landing once", first, second)
	}
}

func TestADeployThatCarriesNoLandingDrawsABubbleOfItsOwn(t *testing.T) {
	tests := []struct {
		name   string
		reload *frontendv1.FeedHotReload
		want   string
	}{
		{name: "at work", reload: liveReload(), want: "deploying"},
		{name: "done", reload: settledReload(""), want: "merged"},
		{name: "failed", reload: settledReload("the build failed"), want: "merge failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := finishing(t)

			// Act
			h.o.Reloading("ws-fixer", 0, 6000, tt.reload)

			// Assert
			heads := h.feed.headsOn("ws-fixer")
			last := heads[len(heads)-1]
			if got := last.GetHead().GetRecord().GetWord().GetText(); got != tt.want || last.GetError().GetFailed().GetSummary() != tt.reload.GetSettled().GetFailed().GetSummary() {
				t.Fatalf("bubble %v, want it %s", last, tt.want)
			}
			if lastReload(t, h, "ws-fixer").GetStepId() != last.GetHead().GetRecord().GetTabs()[0].GetSteps()[0].GetId() {
				t.Fatal("the reload names another step than the bubble's one")
			}
			if live, err := h.db.LiveMergeRecords(context.Background()); err != nil || len(live) != 0 {
				t.Fatalf("live records %v %v, want none written for a deploy that is no merge", live, err)
			}
		})
	}
}

// deployingMerge stands theWorkspace's merge on its deploy in ws-fixer's queue.
func deployingMerge(t *testing.T, h *harness) {
	t.Helper()
	h.register(theWorkspace, "merged")
	h.o.records.mu.Lock()
	defer h.o.records.mu.Unlock()
	ctx := context.Background()
	h.o.appendLocked(ctx, "lease-9", func(e mergerecord.History) (mergerecord.Event, bool) {
		return e.Join(mergerecord.Member{Workspace: string(theWorkspace), Name: "merged"}, 1)
	})
	h.o.appendLocked(ctx, "lease-9", func(e mergerecord.History) (mergerecord.Event, bool) {
		return e.Enter(mergerecord.StepDeploying, "", 2)
	})
	h.o.records.of[theWorkspace] = "lease-9"
	m := deploystate.DeployingMerge{Repo: deployCheckKey(h), Workspace: theWorkspace, Lease: "lease-9", Name: "merged", TargetDir: "/t", ActiveSince: time.UnixMilli(1), DeployingSince: time.UnixMilli(2)}
	if _, err := h.db.checks().RecordDeployingMerge(ctx, m); err != nil {
		t.Fatal(err)
	}
}

func TestTheMergeADeployCarriesDrawsItsReloadUntilItsDeployEnds(t *testing.T) {
	// Arrange
	h := finishing(t)
	deployingMerge(t, h)

	// Act
	h.o.Reloading("ws-fixer", 0, 6000, liveReload())
	during := lastReload(t, h, theWorkspace)
	h.o.recordDeployEnded(context.Background(), theWorkspace)
	h.o.Reloading("ws-fixer", 0, 6000, settledReload(""))

	// Assert
	if during.GetHotReload().GetLive() == nil || during.GetStepId() == "" {
		t.Fatalf("reload %v, want it live as the detail of the deploying step", during)
	}
	after := lastReload(t, h, theWorkspace).GetHotReload()
	if after.GetSettled().GetSucceeded() == nil || len(after.GetReload().GetServices()) != 2 {
		t.Fatalf("reload %v, want it settled as it last stood", after)
	}
	services := after.GetReload().GetServices()
	if services[0].GetState().GetDone() == nil || services[1].GetState().GetSkipped() == nil {
		t.Fatalf("services %v, want the one at work said to go on, the other as it was", services)
	}
}

func TestAMergePastItsDeployIsDrawnNoReload(t *testing.T) {
	// Arrange
	h := finishing(t)
	deployingMerge(t, h)
	h.o.recordDeployEnded(context.Background(), theWorkspace)

	// Act
	h.o.Reloading("ws-fixer", 0, 6000, liveReload())

	// Assert
	h.feed.mu.Lock()
	defer h.feed.mu.Unlock()
	for _, r := range h.feed.rows {
		if r.WS == theWorkspace && r.Row.GetMergeTab() != nil {
			t.Fatalf("drew %v, want no reload in an ended merge's bubble", r.Row)
		}
	}
}

func TestAReloadWhoseMergeCannotBeReadIsRecorded(t *testing.T) {
	// Arrange
	h := finishing(t)
	h.db.deployingReadErr = errors.New("disk gone")

	// Act
	h.o.Reloading("ws-fixer", 0, 6000, liveReload())

	// Assert
	if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: opLeadBubble, Message: "could not read the merge a deploy carries; it keeps the reload it last drew"}); !ok {
		t.Fatalf("records %v, want the failed read at ERROR", h.logs.Records())
	}
	lastReload(t, h, "ws-fixer")
}

func TestRecordBubble(t *testing.T) {
	one := mergerecord.History{}
	one = one.With(one.Join(mergerecord.Member{Workspace: "ws-a"}, 1))
	batch := one.With(one.Mediate(mergerecord.Member{Workspace: "ws-m"}, 2))
	tests := []struct {
		name    string
		id      string
		history mergerecord.History
		feed    ids.WorkspaceID
		ledger  ids.LeaseID
		want    bool
	}{
		{name: "a merge", id: "lease-1", history: one, feed: "ws-a", ledger: "lease-1", want: true},
		{name: "a merge that went on after its record ended", id: "lease-1~2", history: one, feed: "ws-a", ledger: "lease-1", want: true},
		{name: "a batch", id: "batch-ws-m", history: batch, feed: "ws-m", ledger: "batch-ws-m", want: true},
		{name: "a merge with no ledger", id: "record-ws-a-1", history: one},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			feed, ledger, ok := recordBubble(tt.id, tt.history)

			// Assert
			if feed != tt.feed || ledger != tt.ledger || ok != tt.want {
				t.Fatalf("recordBubble = (%q, %q, %v), want (%q, %q, %v)", feed, ledger, ok, tt.feed, tt.ledger, tt.want)
			}
		})
	}
}

func TestALeadsLiveBubbleIsNoneAQueueEnds(t *testing.T) {
	// Arrange: a landing at its gate, in no queue.
	h := finishing(t)
	landingWith(t, h, gateRunning)
	if err := h.o.seedLiveBubbles(context.Background(), nil); err != nil {
		t.Fatal(err)
	}

	// Act
	err := h.o.endBubblesOffQueue(context.Background(), "test")

	// Assert
	if err != nil || lastLanding(t, h).GetUpdate() == nil {
		t.Fatalf("endBubblesOffQueue = %v, landing %v; want it left live", err, lastLanding(t, h))
	}
}

func TestLandingStart(t *testing.T) {
	tests := []struct {
		name   string
		ledger ids.LeaseID
		want   int64
		ok     bool
	}{
		{name: "its own landing", ledger: ids.LeaseID(landingRecordID("ws-a", time.UnixMilli(5))), want: 5, ok: true},
		{name: "another lead's", ledger: "landing-ws-b-5"},
		{name: "a merge", ledger: "lease-1"},
		{name: "keyed by no instant", ledger: "landing-ws-a-x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			at, ok := landingStart("ws-a", tt.ledger)

			// Assert
			if ok != tt.ok || (ok && at.UnixMilli() != tt.want) {
				t.Fatalf("landingStart(%q) = (%v, %v), want (%d, %v)", tt.ledger, at, ok, tt.want, tt.ok)
			}
		})
	}
}
