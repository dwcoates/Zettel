package merge

import (
	"context"
	"slices"
	"testing"
	"time"

	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/leadlanding"
)

// gateCard is a lead's gate attempt: live, or settled passed or failed.
func gateCard(settled bool, passed bool) *frontendv1.FeedFixGate {
	head := &frontendv1.FeedFixGateHead{Label: &frontendv1.FeedFixGateLabel{Text: "testing"}, Attempt: 1, MaxAttempts: 3}
	if !settled {
		return &frontendv1.FeedFixGate{Head: head, State: &frontendv1.FeedFixGate_Live{Live: &frontendv1.FeedMergeTabLive{StartedAtMs: 1}}}
	}
	st := &frontendv1.FeedMergeTabSettled{StartedAtMs: 1, EndedAtMs: 2,
		Outcome: &frontendv1.FeedMergeTabSettled_Failed{Failed: &frontendv1.FeedMergeTabFailed{Summary: "a suite failed"}}}
	if passed {
		st.Outcome = &frontendv1.FeedMergeTabSettled_Succeeded{Succeeded: &frontendv1.FeedMergeTabSucceeded{}}
	}
	return &frontendv1.FeedFixGate{Head: head, State: &frontendv1.FeedFixGate_Settled{Settled: st}}
}

func TestALeadsLandingRecordsEachStepBeforeItIsDrawn(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.register(theWorkspace, "lead")
	started := time.UnixMilli(5000)
	landings := h.o.deps.Landings

	// Act.
	landings.Testing(theWorkspace, started, gateCard(false, false))
	landings.Testing(theWorkspace, started, gateCard(true, false))
	landings.Testing(theWorkspace, started, gateCard(false, false))
	landings.Testing(theWorkspace, started, gateCard(true, true))
	landings.Landed(theWorkspace, started)
	landings.End(theWorkspace, started, leadlanding.Deployed)

	// Assert.
	got := lastRecord(t, h.footer, theWorkspace)
	want := []string{"testing/testing", "testing/fixing tests", "testing/testing", "landing/committing", "landing/deploying"}
	if !slices.Equal(subtabs(got), want) || got.GetMerged() == nil || got.GetMerge().GetId() != landingRecordID(theWorkspace, started) {
		t.Fatalf("record %v, want steps %v merged", got, want)
	}
}

func TestAGivenUpLandingEndsItsRecordFailed(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.register(theWorkspace, "lead")
	started := time.UnixMilli(5000)
	h.o.deps.Landings.Testing(theWorkspace, started, gateCard(false, false))

	// Act.
	h.o.deps.Landings.End(theWorkspace, started, leadlanding.GivenUp)

	// Assert.
	if got := lastRecord(t, h.footer, theWorkspace); got.GetFailed() == nil {
		t.Fatalf("record %v, want it failed", got)
	}
}

func TestALandingThatRecordedNoGateWritesNoRecord(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.register(theWorkspace, "lead")

	// Act.
	h.o.deps.Landings.End(theWorkspace, time.UnixMilli(5000), leadlanding.GivenUp)

	// Assert.
	live, err := h.db.LiveMergeRecords(context.Background())
	if err != nil || len(live) != 0 || len(recordsTold(h.footer, theWorkspace)) != 0 {
		t.Fatalf("records %v %v, want none", live, err)
	}
}

func TestAtBootALandingsRecordWithNoFinishEnds(t *testing.T) {
	tests := []struct {
		name   string
		landed bool
		want   string
	}{
		{name: "it never landed", want: "failed"},
		{name: "it reached its deploy", landed: true, want: "merged"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			h.register(theWorkspace, "lead")
			started := time.UnixMilli(5000)
			h.o.deps.Landings.Testing(theWorkspace, started, gateCard(false, false))
			if tt.landed {
				h.o.deps.Landings.Landed(theWorkspace, started)
			}

			// Act.
			err := h.o.reconcileRecords(context.Background(), nil, nil)

			// Assert.
			history, readErr := h.db.MergeRecordHistory(context.Background(), landingRecordID(theWorkspace, started))
			if err != nil || readErr != nil || len(history) == 0 || string(history[len(history)-1].End) != tt.want {
				t.Fatalf("history %+v %v %v, want it ended %s", history, err, readErr, tt.want)
			}
		})
	}
}
