package rollout

import (
	"context"
	"errors"
	"slices"
	"testing"

	"zettel/daemon/internal/bounce"
)

func TestATakeBackRunsWhatWasAskedDuringItInOrderAtItsEnd(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	end := h.c.beginTakeBack(ws)
	var ran []string
	for _, name := range []string{"first", "second"} {
		if !h.c.deferToTakeBack(ws, func() { ran = append(ran, name) }) {
			t.Fatalf("deferToTakeBack(%s) = false during the take-back", name)
		}
	}
	before := slices.Clone(ran)

	// Act
	end()

	// Assert
	if len(before) != 0 || !slices.Equal(ran, []string{"first", "second"}) {
		t.Fatalf("ran %v before the end and %v after it, want none and then both in order", before, ran)
	}
}

func TestNothingIsDeferredWithNoTakeBackOfTheWorkspaceRunning(t *testing.T) {
	// Arrange: one workspace's take-back has ended, another's runs.
	h := newHarness(t)
	ended, _ := h.workspace(t)
	other, _ := h.workspace(t)
	h.c.beginTakeBack(ended)()
	defer h.c.beginTakeBack(other)()

	// Act
	deferred := h.c.deferToTakeBack(ended, func() { t.Error("the ask ran") })

	// Assert
	if deferred {
		t.Fatal("deferToTakeBack = true with no take-back of the workspace running")
	}
}

func TestAShimBounceAskedDuringATakeBackIsMadeOnceItEnds(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.registry.park = true
	ws, _ := h.workspace(t)
	end := h.c.beginTakeBack(ws)

	// Act
	decision, err := h.c.BounceShim(context.Background(), ws, ReasonBuildStale, false, nil, nil)
	during := len(h.registry.Requests())
	end()

	// Assert
	if err != nil || !decision.AlreadyPending || decision.Now {
		t.Fatalf("BounceShim = (%+v, %v), want it pending", decision, err)
	}
	requests := h.registry.Requests()
	if during != 0 || len(requests) != 1 || requests[0].Req.Reason != string(ReasonBuildStale) {
		t.Fatalf("requests = %d during the take-back, then %+v; want none, then the one bounce", during, requests)
	}
}

func TestAShimBounceRefusedAfterATakeBackTellsItsAsker(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	h.registry.err = bounce.ErrMovedAway
	end := h.c.beginTakeBack(ws)
	told := make(chan error, 1)
	if _, err := h.c.BounceShim(context.Background(), ws, ReasonBuildStale, false, nil, func(err error) { told <- err }); err != nil {
		t.Fatalf("BounceShim: %v", err)
	}

	// Act
	end()

	// Assert
	select {
	case err := <-told:
		if !errors.Is(err, bounce.ErrMovedAway) {
			t.Fatalf("done = %v, want the refusal", err)
		}
	default:
		t.Fatal("the asker was told nothing of its refused bounce")
	}
}
