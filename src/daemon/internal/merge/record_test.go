package merge

import (
	"context"
	"errors"
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/mergerecord"
	frontendv1 "zettel/proto/frontend/v1"
	"zettel/shared/ids"
)

// recordsTold is the record each of WS's footer facts carried, in order.
func recordsTold(f *fakeFooter, ws ids.WorkspaceID) []*frontendv1.MergeRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*frontendv1.MergeRecord
	for i, facts := range f.facts {
		if f.told[i] == ws && facts.Record != nil {
			out = append(out, facts.Record)
		}
	}
	return out
}

// lastRecord is the last record WS's footer was told.
func lastRecord(t *testing.T, f *fakeFooter, ws ids.WorkspaceID) *frontendv1.MergeRecord {
	t.Helper()
	all := recordsTold(f, ws)
	if len(all) == 0 {
		t.Fatalf("no record was told to %s", ws)
	}
	return all[len(all)-1]
}

// subtabs is every step of R, as its tab's word and its subtab's.
func subtabs(r *frontendv1.MergeRecord) []string {
	var out []string
	for _, tab := range r.GetTabs() {
		for _, step := range tab.GetSteps() {
			out = append(out, tab.GetWord().GetText()+"/"+step.GetWord().GetText())
		}
	}
	return out
}

func TestAMergeThatFailsItsTestsOnceRecordsEveryStepItStoodIn(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	landing(h, 1)
	h.runner.runs = nil
	h.gateFails("daemon")
	h.gatePasses("daemon")

	// Act.
	admitted(t, h)

	// Assert.
	got := lastRecord(t, h.footer, theWorkspace)
	want := []string{"waiting/waiting", "updating/rebasing", "testing/testing", "testing/fixing tests", "testing/testing", "landing/committing"}
	if !slices.Equal(subtabs(got), want) || got.GetMerged() == nil {
		t.Fatalf("steps %v merged %v, want %v merged", subtabs(got), got.GetMerged(), want)
	}
	var testing []*frontendv1.MergeTab
	for _, tab := range got.GetTabs() {
		if tab.GetTesting() != nil {
			testing = append(testing, tab)
		}
	}
	if len(testing) != 1 || testing[0].GetSpan().GetPassed() == nil {
		t.Fatalf("testing tabs %v, want one marked passed by its last run", testing)
	}
}

func TestEveryRecordARevisionAheadOfTheLastTold(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	landing(h, 1)

	// Act.
	admitted(t, h)

	// Assert.
	last := uint64(0)
	for _, r := range recordsTold(h.footer, theWorkspace) {
		if r.GetRevision() < last {
			t.Fatalf("revision %d told after %d", r.GetRevision(), last)
		}
		last = r.GetRevision()
	}
	live, err := h.db.LiveMergeRecords(context.Background())
	if err != nil || len(live) != 0 {
		t.Fatalf("live records %v %v, want the landed merge's ended", live, err)
	}
}

func TestEveryMergeOfABatchDrawsOneRecordNamingItsMediator(t *testing.T) {
	// Arrange.
	b := batching(t, "alpha", "beta")
	b.chooses(t, "alpha beta")

	// Act.
	b.settle(t)

	// Assert.
	alpha, beta := lastRecord(t, b.h.footer, "ws-alpha"), lastRecord(t, b.h.footer, "ws-beta")
	if alpha.GetMerge().GetId() != beta.GetMerge().GetId() || len(beta.GetMembers()) != 2 || beta.GetMediator() == nil {
		t.Fatalf("alpha draws %v and beta %v, want one record of both, with its mediator", alpha, beta)
	}
	// Beta's run waits for its workspace to fall free; alpha standing in line
	// behind it moves nothing.
	want := []string{"waiting/waiting", "updating/rebasing", "landing/committing", "waiting/waiting", "updating/rebasing", "testing/testing", "landing/committing", "landing/deploying"}
	if beta.GetMerged() == nil || !slices.Equal(subtabs(beta), want) {
		t.Fatalf("the batch's record steps %v merged %v, want %v merged", subtabs(beta), beta.GetMerged(), want)
	}
}

func TestAMergeTakenOffItsQueueEndsItsRecordAbandoned(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	landing(h, 1)
	enqueue(t, h)
	record := lastRecord(t, h.footer, theWorkspace).GetMerge().GetId()

	// Act.
	if err := h.o.dequeue(context.Background(), theWorkspace, CauseUserDequeue); err != nil {
		t.Fatal(err)
	}

	// Assert.
	history, err := h.db.MergeRecordHistory(context.Background(), record)
	if err != nil || !history.Ended() || history[len(history)-1].End != mergerecord.ResultAbandoned {
		t.Fatalf("history %+v %v, want it ended abandoned", history, err)
	}
}

func TestARecordIsReadBackFromTheStoreAfterItsMergeMoved(t *testing.T) {
	// Arrange: a merge in line, whose record another daemon may now write.
	h := newHarness(t)
	landing(h, 1)
	enqueue(t, h)
	before := lastRecord(t, h.footer, theWorkspace)
	h.o.forgetRecord(theWorkspace)

	// Act.
	got := h.o.recordFacts(context.Background(), theWorkspace, MergeFacts{State: StateMerging, Step: mergefacts.StepRebasing})

	// Assert.
	if got.GetMerge().GetId() != before.GetMerge().GetId() || got.GetRevision() != before.GetRevision()+1 {
		t.Fatalf("got %v after %v, want the same record one revision on", got, before)
	}
}

// refusedRecords is a store that refuses every append of a merge record.
type refusedRecords struct{ State }

func (refusedRecords) AppendMergeRecordEvent(context.Context, string, mergerecord.Event) error {
	return errors.New("the disk is full")
}

func TestARecordWriteTheStoreRefusesIsRecordedAndNotDrawn(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.o.deps.DB = refusedRecords{h.o.deps.DB}

	// Act.
	got := h.o.recordFacts(context.Background(), theWorkspace, MergeFacts{State: StateMerging, Step: mergefacts.StepRebasing})

	// Assert.
	if _, logged := h.recordFor("error", opRecord); got != nil || !logged {
		t.Fatalf("drew %v, logged %t: want nothing drawn and the refusal recorded", got, logged)
	}
}

func TestAtBootARecordWithNoMergeBehindItEndsAsFailed(t *testing.T) {
	// Arrange: a record saying testing, left by a daemon whose merge is gone.
	h := newHarness(t)
	for _, event := range []mergerecord.Event{
		{Seq: 1, AtMS: 1, Member: &mergerecord.Member{Workspace: "ws-gone", Name: "gone", QueuedMS: 1}},
		{Seq: 2, AtMS: 1, Step: mergerecord.StepTestRun},
	} {
		if err := h.db.AppendMergeRecordEvent(context.Background(), "m", event); err != nil {
			t.Fatal(err)
		}
	}

	// Act.
	err := h.o.reconcileRecords(context.Background(), nil, nil)

	// Assert.
	history, readErr := h.db.MergeRecordHistory(context.Background(), "m")
	if err != nil || readErr != nil || history[len(history)-1].End != mergerecord.ResultFailed {
		t.Fatalf("history %+v, %v %v: want it ended failed", history, err, readErr)
	}
}

func TestACompositionWithNoMergeEndsNoRecord(t *testing.T) {
	// Arrange: a merge this daemon has not recovered yet.
	h := newHarness(t)
	h.o.recordFacts(context.Background(), theWorkspace, MergeFacts{State: StateMerging, Step: mergefacts.StepTesting})

	// Act.
	got := h.o.recordFacts(context.Background(), theWorkspace, MergeFacts{State: "none"})

	// Assert.
	if got.GetLive() == nil || got.GetWord().GetText() != "testing" {
		t.Fatalf("drew %v, want the record still live at testing", got)
	}
}

func TestABatchsMediatorIsSurfacedWithItsBatchsRecord(t *testing.T) {
	// Arrange.
	b := batching(t, "alpha", "beta")
	b.chooses(t, "alpha beta")

	// Act.
	b.settle(t)

	// Assert.
	member, mediator := lastRecord(t, b.h.footer, "ws-beta"), lastRecord(t, b.h.footer, mediatorOne)
	if mediator.GetMerge().GetId() != member.GetMerge().GetId() || mediator.GetRevision() != member.GetRevision() {
		t.Fatalf("the mediator draws %v, want its batch's record %v", mediator, member)
	}
}

func TestForgettingABatchsLastMergeReleasesItsMediator(t *testing.T) {
	tests := []struct {
		name    string
		members []string
		want    ids.WorkspaceID
	}{
		{name: "the last merge", members: []string{"ws-a"}, want: "ws-med"},
		{name: "another merge stays", members: []string{"ws-a", "ws-b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			r := h.o.records
			var history mergerecord.History
			add := func(e mergerecord.Event, ok bool) {
				if ok {
					history = append(history, e)
				}
			}
			for _, ws := range tt.members {
				add(history.Join(mergerecord.Member{Workspace: ws, QueuedMS: 1}, 1))
				r.of[ids.WorkspaceID(ws)] = "batch-ws-med"
				r.states[ids.WorkspaceID(ws)] = StateQueued
			}
			add(history.Mediate(mergerecord.Member{Workspace: "ws-med"}, 1))
			add(history.Enter(mergerecord.StepRebasing, "", 2))
			r.of["ws-med"] = "batch-ws-med"
			r.histories["batch-ws-med"] = history
			r.loaded = true

			// Act.
			got := h.o.forgetMerge(context.Background(), "ws-a")

			// Assert.
			if got != tt.want {
				t.Fatalf("forgetMerge = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestARecordReachesAHeadAnEarlierDaemonDrew covers the restate of a head this
// daemon never drew: the head carries the later record, a live one pinned and a
// settled one placed, so the new daemon's own live redraw is never refused
// (daemon.feed.pin_refused, 2026-12-27: a merge in line across a deploy).
func TestARecordReachesAHeadAnEarlierDaemonDrew(t *testing.T) {
	tests := []struct {
		name       string
		result     any
		wantPinned bool
	}{
		{name: "a merge still in line stays pinned", result: liveHead{}, wantPinned: true},
		{name: "a resolved merge stays placed", result: failedHead(), wantPinned: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a head a predecessor drew, and this daemon did not.
			h := newHarness(t)
			h.emacsRepo()
			enqueue(t, h)
			ledger, ok := h.o.leaseOf(theWorkspace)
			if !ok {
				t.Fatal("the queued merge has no ledger identity")
			}
			h.o.publishHead(theWorkspace, ledger, branchLineOf("feature", "master"), 1, tt.result, headRun)
			later, ok := proto.Clone(lastRecord(t, h.footer, theWorkspace)).(*frontendv1.MergeRecord)
			if !ok {
				t.Fatal("clone")
			}
			later.Revision++
			h.o.heads.mu.Lock()
			clear(h.o.heads.last)
			h.o.heads.mu.Unlock()
			before := len(h.feed.headPublications())

			// Act.
			h.o.restateRecord(context.Background(), theWorkspace, later)

			// Assert.
			heads := h.feed.headPublications()[before:]
			if len(heads) != 1 {
				t.Fatalf("%d heads restated, want one", len(heads))
			}
			if got := heads[0].Row.GetActivity().GetMerge().GetHead().GetRecord().GetRevision(); got != later.GetRevision() {
				t.Errorf("restated record revision = %d, want %d", got, later.GetRevision())
			}
			if heads[0].Pinned != tt.wantPinned {
				t.Errorf("restated pinned = %v, want %v", heads[0].Pinned, tt.wantPinned)
			}
		})
	}
}
