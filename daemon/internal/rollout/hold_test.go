package rollout

import (
	"context"
	"errors"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/state/filestate"
)

func TestAHeldSlotLeavesTheDaemonServing(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	release, held := h.c.HoldRollouts()

	// Assert
	if !held {
		t.Fatal("HoldRollouts refused a free slot")
	}
	defer release()
	if _, rolling := h.c.RollingOut(); rolling || !h.c.ServesIntake() || !h.c.ServesQueue() {
		t.Fatalf("rolling out %v, serves intake %v, serves the queue %v; want an ordinary daemon", rolling, h.c.ServesIntake(), h.c.ServesQueue())
	}
}

func TestTheSlotIsHeldOnlyWhileNothingElseHasIt(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, h *harness)
		want    bool
	}{
		{name: "free", arrange: func(*testing.T, *harness) {}, want: true},
		{name: "a handover is in flight", arrange: func(t *testing.T, h *harness) {
			if _, err := h.c.claimHandover(context.Background()); err != nil {
				t.Fatalf("claimHandover: %v", err)
			}
		}},
		{name: "this daemon still joins", arrange: func(_ *testing.T, h *harness) { h.c.joiningMode = true }},
		{name: "a workspace is being adopted", arrange: func(_ *testing.T, h *harness) { claimAdoption(h) }},
		{name: "a workspace was adopted", want: true, arrange: func(_ *testing.T, h *harness) {
			claimAdoption(h)
			h.c.rendezvous["ws-1"] = &entry{adopting: true, adopted: true}
			ownClaimedAdoption(h)
		}},
		{name: "it is held", arrange: func(_ *testing.T, h *harness) { h.c.HoldRollouts() }},
		{name: "it was held and given back twice", want: true, arrange: func(_ *testing.T, h *harness) {
			release, _ := h.c.HoldRollouts()
			release()
			release()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			tt.arrange(t, h)

			// Act
			_, held := h.c.HoldRollouts()

			// Assert
			if held != tt.want {
				t.Fatalf("held = %v, want %v", held, tt.want)
			}
		})
	}
}

func TestAnOldReleaseLeavesALaterHoldStanding(t *testing.T) {
	// Arrange
	h := newHarness(t)
	first, _ := h.c.HoldRollouts()
	first()
	if _, held := h.c.HoldRollouts(); !held {
		t.Fatal("HoldRollouts refused a slot given back")
	}

	// Act
	first()

	// Assert
	if _, held := h.c.HoldRollouts(); held {
		t.Fatal("the slot was free, want the later hold standing")
	}
}

func TestARolloutWaitsForAHeldSlotAndThenRuns(t *testing.T) {
	tests := []struct {
		name string
		ask  func(h *harness) error
	}{
		{name: "a handover", ask: func(h *harness) error { _, err := h.c.HandOver(context.Background(), unforcedAsk); return err }},
		{name: "a restart", ask: func(h *harness) error { _, err := h.c.Restart(context.Background(), unforcedAsk); return err }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			release, _ := h.c.HoldRollouts()
			ended := make(chan error, 1)
			go func() { ended <- tt.ask(h) }()
			h.clock.AwaitArmed(HoldBound)
			_, during := h.c.RollingOut()

			// Act
			release()

			// Assert
			if err := <-ended; err != nil || during {
				t.Fatalf("the rollout = %v, in flight while the slot was held: %v; want it to wait and then run", err, during)
			}
			if _, rolling := h.c.RollingOut(); !rolling {
				t.Fatal("no rollout is in flight, want the one that waited")
			}
		})
	}
}

func TestAWaitForAHeldSlotEnds(t *testing.T) {
	tests := []struct {
		name string
		// end ends the wait; it may end the daemon's life or give the slot back.
		end  func(h *harness, endLife, release func())
		want error
		// wantLevel is the level the wait's end is recorded at.
		wantLevel, wantMessage string
	}{
		{name: "with the daemon", want: context.Canceled, wantLevel: dlog.LevelInfo, wantMessage: "the daemon ended while a rollout waited for the slot; the rollout is refused",
			end: func(_ *harness, endLife, _ func()) { endLife() }},
		{name: "with the daemon, whose end gives the slot back", want: context.Canceled, wantLevel: dlog.LevelInfo, wantMessage: "the daemon ended while a rollout waited for the slot; the rollout is refused",
			end: func(_ *harness, endLife, release func()) { endLife(); release() }},
		{name: "at its bound", want: ErrRolloutsHeld, wantLevel: dlog.LevelError, wantMessage: "the rollout slot was not given back in time; the rollout is refused",
			end: func(h *harness, _, _ func()) { h.clock.Advance(HoldBound) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			life, endLife := context.WithCancel(context.Background())
			defer endLife()
			h := newHarness(t, func(d *Deps) { d.Lifetime = life })
			release, _ := h.c.HoldRollouts()
			ended := make(chan error, 1)
			go func() {
				_, err := h.c.HandOver(context.Background(), unforcedAsk)
				ended <- err
			}()
			h.clock.AwaitArmed(HoldBound)

			// Act
			tt.end(h, endLife, release)

			// Assert
			if err := <-ended; !errors.Is(err, ErrRolloutsHeld) || !errors.Is(err, tt.want) {
				t.Fatalf("HandOver = %v, want the held slot's refusal, for %v", err, tt.want)
			}
			// It is said once, and not as a rollout already in flight.
			var ends []dlog.Record
			for _, rec := range h.log.Records() {
				if rec.Operation == opHandover || rec.Operation == opHold && rec.Level == tt.wantLevel && rec.Message == tt.wantMessage {
					ends = append(ends, rec)
				}
			}
			if len(ends) != 1 || ends[0].Operation != opHold {
				t.Fatalf("recorded %v, want %q alone at %s", ends, tt.wantMessage, tt.wantLevel)
			}
			// It claimed nothing.
			release()
			if _, held := h.c.HoldRollouts(); !held {
				t.Fatal("the slot is taken, want it free once its holder gave it back")
			}
		})
	}
}

func TestTheHoldsBoundOutlastsTheCompactionsOwn(t *testing.T) {
	// Assert
	if HoldBound <= filestate.CompactionBound {
		t.Fatalf("a rollout waits %v for a holder that may take %v", HoldBound, filestate.CompactionBound)
	}
}
