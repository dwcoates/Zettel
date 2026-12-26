package rollout

import (
	"context"
	"errors"
	"testing"
	"time"

	"zettel/daemon/internal/ids"
)

// TestAwaitMoveSettled covers the wait of a call this daemon's queue refused
// mid-move: it ends with the move, whichever way that ends.
func TestAwaitMoveSettled(t *testing.T) {
	const ws = ids.WorkspaceID("ws-moving")
	cases := []struct {
		name     string
		standing Standing
		// settled leaves no move under way as the wait begins.
		settled    bool
		bound      time.Duration
		restarting bool
		// act runs once the wait has begun; nil leaves it waiting.
		act          func(h *harness, cancel, end context.CancelFunc)
		wantStanding Standing
		wantWaits    int
		wantErr      error
		wantFailed   bool
		wantRecord   bool
	}{
		{name: "no move under way answers at once", settled: true, wantStanding: StandingOwned},
		{name: "a workspace already handed on answers at once", standing: StandingTransferringAway, wantStanding: StandingTransferringAway},
		{name: "the workspace moves during the wait", wantStanding: StandingTransferringAway, wantWaits: 1,
			act: func(h *harness, _, _ context.CancelFunc) { h.c.recordTransfer(ws, "successor") }},
		{name: "the move is undone during the wait", wantStanding: StandingOwned, wantWaits: 1,
			act: func(h *harness, _, _ context.CancelFunc) { h.registry.setMovedAway(ws, false) }},
		{name: "the daemon ends during the wait", wantStanding: StandingOwned, wantWaits: 1, wantErr: context.Canceled, wantFailed: true,
			act: func(_ *harness, _, end context.CancelFunc) { end() }},
		{name: "a caller that leaves ends the wait", wantStanding: StandingOwned, wantWaits: 1, wantErr: context.Canceled, wantFailed: true,
			act: func(_ *harness, cancel, _ context.CancelFunc) { cancel() }},
		{name: "a workspace stood down for a restart is not waited out", restarting: true, wantStanding: StandingOwned, wantErr: ErrRestarting, wantFailed: true},
		{name: "a workspace a restarting daemon still serves answers at once", restarting: true, settled: true, wantStanding: StandingOwned},
		{name: "a bound that fires is an ERROR", bound: time.Millisecond, wantStanding: StandingOwned, wantWaits: 1, wantFailed: true, wantRecord: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			lifetime, end := context.WithCancel(context.Background())
			defer end()
			h := newHarness(t, func(d *Deps) {
				d.Lifetime = lifetime
				if tc.bound > 0 {
					d.AdoptionWaitBound = tc.bound
				}
			})
			h.registry.setMovedAway(ws, !tc.settled)
			if tc.standing == StandingTransferringAway {
				h.c.recordTransfer(ws, "successor")
			}
			if tc.restarting {
				h.c.mu.Lock()
				h.c.handover = &handoverSlot{restart: true}
				h.c.unlock()
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			waits := 0
			h.c.onMoveWait = func() {
				// The wait has taken its channels and has yet to read them, so
				// what happens here is what a wait under way must not miss.
				if waits++; waits == 1 && tc.act != nil {
					tc.act(h, cancel, end)
				}
			}

			// Act
			standing, err := h.c.AwaitMoveSettled(ctx, ws)

			// Assert
			if standing != tc.wantStanding || (err != nil) != tc.wantFailed || tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("AwaitMoveSettled = (%v, %v), want (%v, failed %v wrapping %v)", standing, err, tc.wantStanding, tc.wantFailed, tc.wantErr)
			}
			if waits != tc.wantWaits {
				t.Fatalf("waited %d times, want %d", waits, tc.wantWaits)
			}
			if recorded := loggedError(h.log, opTransfer, "neither landed nor was undone before the bound"); recorded != tc.wantRecord {
				t.Fatalf("ERROR recorded = %v, want %v", recorded, tc.wantRecord)
			}
		})
	}
}
