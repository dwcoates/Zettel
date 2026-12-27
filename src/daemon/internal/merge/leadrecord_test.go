package merge

import (
	"context"
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/mergefacts"
	frontendv1 "zettel/proto/frontend/v1"
)

// gateAt is a lead's first gate attempt: live, or settled passed or failed.
func gateAt(settled bool, passed bool) leadGate {
	gate := leadGate{attempt: 1, state: tabState{startedMS: 1}, output: &frontendv1.FeedMergeTestsRunOutput{}}
	if settled {
		gate.state.settled, gate.state.endedMS = true, 2
		if !passed {
			gate.state.failure = "a suite failed"
		}
	}
	return gate
}

func TestALeadsLandingRecordsEachStepBeforeItIsDrawn(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.register(theWorkspace, "lead")
	started := time.UnixMilli(5000)

	// Act.
	h.o.landingTesting(theWorkspace, started, gateAt(false, false))
	h.o.landingTesting(theWorkspace, started, gateAt(true, false))
	h.o.landingTesting(theWorkspace, started, gateAt(false, false))
	h.o.landingTesting(theWorkspace, started, gateAt(true, true))
	h.o.landingLanded(theWorkspace, started)
	h.o.landingEnded(theWorkspace, started, true, "abc1234")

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
	h.o.landingTesting(theWorkspace, started, gateAt(false, false))

	// Act.
	h.o.landingEnded(theWorkspace, started, false, "")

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
	h.o.landingEnded(theWorkspace, time.UnixMilli(5000), false, "")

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
			h.o.landingTesting(theWorkspace, started, gateAt(false, false))
			if tt.landed {
				h.o.landingLanded(theWorkspace, started)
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

func TestAnEndedLandingLeavesItsLeadTheLaterOne(t *testing.T) {
	// Arrange: a second landing at its gate as the first one's deploy ends it.
	h := newHarness(t)
	h.register(theWorkspace, "lead")
	first, second := time.UnixMilli(5000), time.UnixMilli(7000)
	h.o.landingTesting(theWorkspace, first, gateAt(false, false))
	h.o.landingLanded(theWorkspace, first)
	h.o.landingTesting(theWorkspace, second, gateAt(false, false))

	// Act
	h.o.landingEnded(theWorkspace, first, true, "")

	// Assert
	if got := h.o.recordOf(theWorkspace); got.GetMerge().GetId() != landingRecordID(theWorkspace, second) || got.GetLive() == nil {
		t.Fatalf("the lead draws %v, want its second landing live", got)
	}
}

func TestALandingsRecordIsMovedByItsOwnStepsAlone(t *testing.T) {
	// Arrange: the gate failed and sent the lead back to fix.
	h := newHarness(t)
	h.register(theWorkspace, "lead")
	started := time.UnixMilli(5000)
	h.o.landingTesting(theWorkspace, started, gateAt(true, false))

	// Act: its finish's facts still say testing, then go.
	h.o.recordFacts(context.Background(), theWorkspace, MergeFacts{State: StateMerging, Step: mergefacts.StepTestingFix})
	h.o.recordForgotten(context.Background(), theWorkspace)

	// Assert
	if got := h.o.recordOf(theWorkspace).GetWord().GetText(); got != "fixing tests" {
		t.Fatalf("the landing reads %q, want fixing tests", got)
	}
}
