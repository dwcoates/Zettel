package cachelapse

import (
	"context"
	"errors"
	"testing"
	"time"

	"zettel/daemon/internal/state/visibilitystate"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// holdForPark asks for the park's hold, failing the test on an error.
func (h *harness) holdForPark(t *testing.T) (func(), time.Time) {
	t.Helper()
	release, sent, err := h.keeper.HoldForPark(context.Background(), theWorkspace)
	if err != nil {
		t.Fatalf("HoldForPark: %v", err)
	}
	return release, sent
}

// handedOver is a successor's harness: the row carries a keep-alive another
// daemon sent AGO before now, and this Keeper sent none.
func handedOver(t *testing.T, ago time.Duration) *harness {
	t.Helper()
	h := newHarness(t, visible())
	at := now.Add(-ago)
	rec := h.db.records[theWorkspace]
	rec.LastKeepaliveAt = &at
	h.db.records[theWorkspace] = rec
	return h
}

func TestAParkIsRefusedWhileAKeepaliveIsInFlight(t *testing.T) {
	// Arrange
	h := awaiting(t)

	// Act
	release, sent := h.holdForPark(t)

	// Assert
	if release != nil || !sent.Equal(now) {
		t.Fatalf("(held, sent) = (%v, %v), want the park refused over the keep-alive sent at %v", release != nil, sent, now)
	}
}

func TestAParkIsRefusedUnderAKeepaliveSentWithinTheGrace(t *testing.T) {
	// Arrange
	h := dueHarness(t, sent())
	h.hold = func(ids.WorkspaceID) visibilitystate.ShimHold {
		return visibilitystate.ShimHold{Until: now.Add(time.Hour)}
	}
	h.keeper.beats[theWorkspace] = now
	h.keeper.beatsDue(context.Background())

	// Act
	release, _ := h.holdForPark(t)

	// Assert
	if h.shim.beats != 1 || release != nil {
		t.Fatalf("(beats, held) = (%d, %v), want the one keep-alive to refuse the park", h.shim.beats, release != nil)
	}
}

func TestAKeepaliveIsNotSentUnderAPark(t *testing.T) {
	// Arrange
	h := dueHarness(t, sent())
	h.holdForPark(t)
	h.keeper.beats[theWorkspace] = now

	// Act
	h.keeper.beatsDue(context.Background())

	// Assert
	if h.shim.beats != 0 {
		t.Fatalf("beats = %d, want none sent to a shim being parked", h.shim.beats)
	}
	if got := h.keeper.beats[theWorkspace]; !got.Equal(now.Add(BeatRetry)) {
		t.Fatalf("next beat = %v, want it asked again at %v", got, now.Add(BeatRetry))
	}
}

func TestAKeepaliveIsSentOnceTheParkIsOver(t *testing.T) {
	// Arrange
	h := dueHarness(t, sent())
	release, _ := h.holdForPark(t)
	release()
	h.keeper.beats[theWorkspace] = now

	// Act
	h.keeper.beatsDue(context.Background())

	// Assert
	if h.shim.beats != 1 {
		t.Fatalf("beats = %d, want the keep-alive sent", h.shim.beats)
	}
}

func TestAKeepaliveThatWasNotSentLeavesTheParkFree(t *testing.T) {
	// Arrange
	h := dueHarness(t, sent())
	h.shim.beatErr = errors.New("the shim is unreachable")
	h.keeper.beats[theWorkspace] = now
	h.keeper.beatsDue(context.Background())

	// Act
	release, _ := h.holdForPark(t)

	// Assert
	if h.shim.beats != 1 || release == nil {
		t.Fatalf("(beats, held) = (%d, %v), want the park held after the failed send", h.shim.beats, release != nil)
	}
}

func TestARefusedParkIsAskedAgainWhenTheKeepaliveSettles(t *testing.T) {
	tests := []struct {
		name   string
		settle func(h *harness)
	}{
		{name: "answered", settle: func(h *harness) {
			h.keeper.apply(context.Background(), edge{ws: theWorkspace, kind: edgeLapse, lapse: restated(now.Add(time.Hour))})
		}},
		{name: "failed", settle: func(h *harness) {
			h.keeper.apply(context.Background(), edge{ws: theWorkspace, kind: edgeKeepaliveFailed, failed: &conversationv1.SessionKeepaliveFailed{}})
		}},
		{name: "unanswered past its bound", settle: func(h *harness) {
			h.clock.AdvanceTo(now.Add(AnswerBound))
			h.keeper.answersDue(context.Background())
		}},
		{name: "its shim departed", settle: func(h *harness) {
			h.keeper.ShimDeparted(theWorkspace)
			h.applyQueued()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := awaiting(t)
			h.holdForPark(t)

			// Act
			tt.settle(h)

			// Assert
			if len(h.parkRetries) != 1 || h.parkRetries[0] != theWorkspace {
				t.Fatalf("park retries = %v, want the refused park asked again once", h.parkRetries)
			}
			if release, _ := h.holdForPark(t); release == nil {
				t.Fatal("the park is still refused after the keep-alive settled")
			}
		})
	}
}

func TestASettledKeepaliveNoParkWasRefusedUnderRetriesNone(t *testing.T) {
	// Arrange
	h := awaiting(t)

	// Act
	h.keeper.apply(context.Background(), edge{ws: theWorkspace, kind: edgeLapse, lapse: restated(now.Add(time.Hour))})

	// Assert
	if len(h.parkRetries) != 0 {
		t.Fatalf("park retries = %v, want none", h.parkRetries)
	}
}

func TestAPredecessorsKeepaliveInFlightRefusesThePark(t *testing.T) {
	// Arrange
	h := handedOver(t, time.Second)

	// Act
	release, sentAt := h.holdForPark(t)
	h.applyQueued()

	// Assert
	if release != nil || !sentAt.Equal(now.Add(-time.Second)) {
		t.Fatalf("(held, sent) = (%v, %v), want the park refused over the predecessor's keep-alive", release != nil, sentAt)
	}
	if by := h.keeper.answerBy[theWorkspace]; !by.Equal(now.Add(-time.Second).Add(AnswerBound)) {
		t.Fatalf("answer bound = %v, want it measured from the predecessor's send", by)
	}
}

func TestAPredecessorsKeepaliveNoLongerInFlightLeavesTheParkFree(t *testing.T) {
	tests := []struct {
		name    string
		ago     time.Duration
		arrange func(h *harness)
	}{
		{name: "its shim restated the re-anchored lapse", ago: time.Second, arrange: func(h *harness) {
			h.keeper.OnCacheLapse(theWorkspace, restated(now.Add(time.Hour)))
		}},
		{name: "its bound has passed", ago: AnswerBound, arrange: func(*harness) {}},
		{name: "a turn ended since", ago: time.Minute, arrange: func(h *harness) {
			ended := now.Add(-time.Second)
			rec := h.db.records[theWorkspace]
			rec.LastTurnEndedAt = &ended
			h.db.records[theWorkspace] = rec
		}},
		{name: "the workspace is gone", ago: time.Second, arrange: func(h *harness) {
			delete(h.db.records, theWorkspace)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := handedOver(t, tt.ago)
			tt.arrange(h)

			// Act
			release, _ := h.holdForPark(t)

			// Assert
			if release == nil {
				t.Fatal("the park was refused, want it held")
			}
		})
	}
}

func TestAStaleLapseLeavesAPredecessorsKeepaliveInFlight(t *testing.T) {
	// Arrange
	h := handedOver(t, time.Second)
	h.keeper.OnCacheLapse(theWorkspace, restated(now.Add(8*time.Minute)))

	// Act
	release, _ := h.holdForPark(t)

	// Assert
	if release != nil {
		t.Fatal("the park was held, want it refused: the restated lapse is from before the keep-alive")
	}
}

func TestHoldForParkAnswersAFailedRead(t *testing.T) {
	// Arrange
	h := newHarness(t, visible())
	h.db.readErr = errors.New("disk gone")

	// Act
	release, _, err := h.keeper.HoldForPark(context.Background(), theWorkspace)

	// Assert
	if release != nil || !errors.Is(err, h.db.readErr) {
		t.Fatalf("(held, err) = (%v, %v), want the read's failure and no hold", release != nil, err)
	}
}

func TestADepartedShimEndsTheWaitAtOnce(t *testing.T) {
	// Arrange
	h := awaiting(t)

	// Act
	h.keeper.ShimDeparted(theWorkspace)
	h.applyQueued()

	// Assert
	if _, waiting := h.keeper.answering[theWorkspace]; waiting {
		t.Fatal("the answer is still awaited from a shim that is gone")
	}
	if len(h.cycled) != 0 {
		t.Fatalf("cycle stand-downs = %+v, want none: the session went with its shim", h.cycled)
	}
	if !h.found(dlog.RecordQuery{Level: "info", Operation: opDrive, Message: "the shim departed under its keep-alive, which is never answered; the cache lapses at its old anchor"}) {
		t.Fatal("the lost answer was not recorded at info")
	}
}

func TestADepartedShimWithNoKeepaliveIsNoChange(t *testing.T) {
	// Arrange
	h := newHarness(t, visible())

	// Act
	h.keeper.ShimDeparted(theWorkspace)
	h.applyQueued()

	// Assert
	if len(h.log.Records()) != 0 {
		t.Fatalf("records = %+v, want none", h.log.Records())
	}
}

func TestAnAnswerDueForASessionServedElsewhereIsNoWarning(t *testing.T) {
	// Arrange
	h := awaiting(t)
	h.serving = false
	h.clock.AdvanceTo(now.Add(AnswerBound))

	// Act
	h.keeper.answersDue(context.Background())

	// Assert
	if !h.found(dlog.RecordQuery{Level: "info", Operation: opDrive, Message: "the keep-alive's session is no longer served here; its answer is not awaited further"}) {
		t.Fatal("the wait's end was not recorded at info")
	}
	if h.found(dlog.RecordQuery{Level: "warn", Operation: opDrive}) {
		t.Fatal("a warning was recorded for a session another daemon serves")
	}
}

func TestTheIdleParkIsDecidedAfreshOnceAKeepaliveThatKeptTheSessionUpSettles(t *testing.T) {
	// Arrange
	h := handedOver(t, time.Second)
	h.workedAgo(testHoldAfterWork + time.Minute)
	h.holdForPark(t)
	h.applyQueued()

	// Act
	h.keeper.apply(context.Background(), edge{ws: theWorkspace, kind: edgeLapse, lapse: restated(now.Add(time.Hour))})

	// Assert
	if len(h.idleDowns) != 1 {
		t.Fatalf("idle parks = %+v, want the session parked once its keep-alive was answered", h.idleDowns)
	}
}
