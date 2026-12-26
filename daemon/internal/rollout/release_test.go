package rollout

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/workspacestate"
)

// releases answers every workspace the controller released, in order.
func (h *harness) releases() []ids.WorkspaceID {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.released)
}

// TestAWorkspaceIsReleasedOnlyOnceNothingCanTakeItBack drives one transfer to
// each of its ends: only an adoption that landed and a surrender release what
// this daemon holds, and every way the workspace comes back leaves it whole.
func TestAWorkspaceIsReleasedOnlyOnceNothingCanTakeItBack(t *testing.T) {
	cases := []struct {
		name string
		// failRelease has the transfer fail at its last durable step.
		failRelease bool
		transfer    func(t *testing.T, h *harness, ws ids.WorkspaceID)
		released    bool
	}{
		{
			name: "the adoption landed",
			transfer: func(t *testing.T, h *harness, ws ids.WorkspaceID) {
				handOverUntilWindow(t, h)
				landAdoption(t, h, ws)
			},
			released: true,
		},
		{
			name: "a later offer landed after a take-back",
			transfer: func(t *testing.T, h *harness, ws ids.WorkspaceID) {
				expireAdoption(t, h)
				reofferOnce(t, h)
				landAdoption(t, h, ws)
			},
			released: true,
		},
		{
			name: "every offer expired and the workspace was surrendered",
			transfer: func(t *testing.T, h *harness, _ ids.WorkspaceID) {
				expireAdoption(t, h)
				expireEveryReoffer(t, h)
				awaitExit(t, h)
			},
			released: true,
		},
		{
			name:     "the adoption window expired",
			transfer: func(t *testing.T, h *harness, _ ids.WorkspaceID) { expireAdoption(t, h) },
		},
		{
			name: "the adoption window expired and the take-back did not finish cleanly",
			transfer: func(t *testing.T, h *harness, ws ids.WorkspaceID) {
				setAdoptErr(h.fleet, ws, errors.New("the shim would not answer the re-attach"))
				handOverUntilWindow(t, h)
				h.clock.Advance(adoptionWindow)
				h.registry.wait()
				h.c.handoverDone.Wait()
			},
		},
		{
			name: "the successor refused the mid-work adoption",
			transfer: func(t *testing.T, h *harness, ws ids.WorkspaceID) {
				h.freeness.SetFree(ws, false)
				handOverUntilWindow(t, h)
				refusedBySuccessor(t, h, ws)
				h.registry.awaitRequest(t, isFreenessTransfer)
			},
		},
		{
			name: "the successor refused the mid-work adoption for late facts",
			transfer: func(t *testing.T, h *harness, ws ids.WorkspaceID) {
				h.freeness.SetFree(ws, false)
				handOverUntilWindow(t, h)
				if err := h.c.writeRefusal(ws, refusal{Kind: refusalFactsLate, Why: "the facts came too late"}); err != nil {
					t.Fatalf("writeRefusal: %v", err)
				}
				// The re-offer's pacing delay is one adoption window.
				h.clock.AwaitArmed(adoptionWindow)
			},
		},
		{
			name:        "the transfer failed",
			failRelease: true,
			transfer: func(t *testing.T, h *harness, _ ids.WorkspaceID) {
				if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
					t.Fatalf("HandOver: %v", err)
				}
				h.registry.wait()
				// The take-back is done once its re-offer waits out its delay.
				h.clock.AwaitArmed(adoptionWindow)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			fail := &atomic.Bool{}
			h := newHarness(t, func(d *Deps) { d.DB = releaseFailingDB{State: d.DB, fail: fail} })
			ws, _ := h.workspace(t)
			fail.Store(tc.failRelease)

			// Act.
			tc.transfer(t, h, ws)

			// Assert.
			var want []ids.WorkspaceID
			if tc.released {
				want = []ids.WorkspaceID{ws}
			}
			if got := h.releases(); !slices.Equal(got, want) {
				t.Fatalf("released = %q, want %q", got, want)
			}
		})
	}
}

// TestAnAdoptionWindowsUnclearEndsReleaseOnlyALanding drives one adoption
// window to the ends no whole handover reaches on its own: only the one the
// arbitration answered for the successor is final.
func TestAnAdoptionWindowsUnclearEndsReleaseOnlyALanding(t *testing.T) {
	cases := []struct {
		name string
		// successorOwns has the successor hold the row though its refusal
		// stands, and claimFails has the take-back's claim fail.
		successorOwns, claimFails bool
		// ended is a window whose context ended, with no refusal written.
		ended    bool
		released bool
	}{
		{name: "a refusal the successor took over after all", successorOwns: true, released: true},
		{name: "a refusal whose take-back could not claim the workspace", claimFails: true},
		{name: "a window that ended with its context", ended: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, func(d *Deps) {
				if tc.claimFails {
					d.DB = claimFailingDB{State: d.DB, err: errFake}
				}
			})
			ws, _ := h.workspace(t)
			carryFor(t, h, ws, Carry{Daemon: selfInstance, MidWork: true})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.ended {
				cancel()
			} else {
				refusedBySuccessor(t, h, ws)
			}
			if tc.successorOwns {
				if err := h.db.ClaimServing(context.Background(), ws, ids.InstanceID("daemon-successor")); err != nil {
					t.Fatalf("ClaimServing: %v", err)
				}
			}

			// Act.
			ours := h.c.timeAdoption(ctx, workspacestate.Workspace{ID: ws}, &handoverPlan{}, "", true, &sealedMove{written: true, midWork: true}, &sync.WaitGroup{}, dlog.Context{})

			// Assert.
			var want []ids.WorkspaceID
			if tc.released {
				want = []ids.WorkspaceID{ws}
			}
			if got := h.releases(); ours || !slices.Equal(got, want) {
				t.Fatalf("released = %q (workspace served here again = %v), want %q", got, ours, want)
			}
		})
	}
}

// landAdoption has the successor adopt WS inside the window that is open.
func landAdoption(t *testing.T, h *harness, ws ids.WorkspaceID) {
	t.Helper()
	if got := h.releases(); len(got) != 0 {
		t.Fatalf("released = %q while the successor had yet to adopt the workspace, want none", got)
	}
	if err := h.db.ClaimServing(context.Background(), ws, ids.InstanceID("daemon-successor")); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}
	h.clock.Advance(adoptionWindow)
	awaitExit(t, h)
}

func TestNewRefusesWithoutTheReleaseOfAHandedOverWorkspace(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	deps := h.c.deps
	deps.ReleaseWorkspace = nil

	// Act.
	_, err := New(deps)

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "the release of a handed-over workspace") {
		t.Fatalf("New = %v, want the missing release refused", err)
	}
}
