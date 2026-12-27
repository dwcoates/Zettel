//go:build integration

package integration

import (
	"testing"

	"connectrpc.com/connect"

	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/harness"
)

// toggleRemoteControl turns the fixture workspace's remote control over and
// answers the mode the daemon says it left.
func toggleRemoteControl(t *testing.T, f *fixture) bool {
	t.Helper()
	resp, err := f.d.Client().UpdateRemoteControlMode(f.d.Ctx(), connect.NewRequest(&zettelv1.UpdateRemoteControlModeRequest{
		Workspace: f.ws,
		Action:    &zettelv1.UpdateRemoteControlModeRequest_Toggle{Toggle: &zettelv1.UpdateRemoteControlModeToggle{}},
	}))
	if err != nil || resp.Msg.GetSuccess() == nil {
		t.Fatalf("UpdateRemoteControlMode(toggle) = (%v, %v), want a success", resp, err)
	}
	return resp.Msg.GetSuccess().GetOn()
}

// TestRemoteControlIsPutInForceAndTurnedOverThroughTheShim is the endpoint's
// wiring through the real daemon against the fake shim: a main worktree's
// default on reaches the shim at its bring-up, each toggle reaches it and the
// topbar's chip, and the claude.ai session the first bridge answered is
// re-bound by the next on. The effort selector rides the same path, the
// endpoint through the shim to the topbar, so its step closes the run. Its
// steps share one workspace in order, so they run in sequence.
func TestRemoteControlIsPutInForceAndTurnedOverThroughTheShim(t *testing.T) {
	t.Parallel()
	f := newCanonicalMain(t)
	topbar := f.d.WatchTopbar(f.ws)

	t.Run("the bring-up puts a main worktree's default on in force", func(t *testing.T) {
		// Arrange: the opened fixture. Act: its bring-up. Assert.
		req := f.shim.ExpectStartSession()
		if stated := req.GetRemoteControl(); stated == nil || req.GetWorkspaceName() == "" || stated.ReattachBridgeSessionId != nil {
			t.Fatalf("StartSession = %v, want remote control on under the workspace's name, re-binding nothing", req)
		}
		awaitTopbar(t, f, topbar, "the chip on", func(v *frontendv1.TopbarView) bool {
			return v.GetRemoteControl().GetOn() != nil
		})
	})

	t.Run("a toggle turns the shim's bridge off and the chip over", func(t *testing.T) {
		// Act.
		on := toggleRemoteControl(t, f)

		// Assert.
		if on {
			t.Fatal("the toggle answered on, want off from the main worktree's default")
		}
		if req := f.shim.ExpectSetSessionRemoteControl(); req.GetEnabled() {
			t.Fatalf("SetSessionRemoteControl = %v, want off", req)
		}
		awaitTopbar(t, f, topbar, "the chip off", func(v *frontendv1.TopbarView) bool {
			return v.GetRemoteControl().GetOff() != nil
		})
	})

	t.Run("a toggle back re-binds the claude.ai session the first bridge answered", func(t *testing.T) {
		// Act.
		on := toggleRemoteControl(t, f)

		// Assert.
		if !on {
			t.Fatal("the toggle answered off, want on")
		}
		if req := f.shim.ExpectSetSessionRemoteControl(); !req.GetEnabled() || req.GetReattachBridgeSessionId() != harness.FakeBridgeSessionID {
			t.Fatalf("SetSessionRemoteControl = %v, want on re-binding %q", req, harness.FakeBridgeSessionID)
		}
		awaitTopbar(t, f, topbar, "the chip on again", func(v *frontendv1.TopbarView) bool {
			return v.GetRemoteControl().GetOn() != nil
		})
	})

	t.Run("an effort asked for reaches the shim, and the selector moves on its confirmation", func(t *testing.T) {
		// Act.
		resp, err := f.d.Client().SetEffort(f.d.Ctx(), connect.NewRequest(&zettelv1.SetEffortRequest{
			Workspace: f.ws,
			Effort:    conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_HIGH,
		}))

		// Assert.
		if err != nil || resp.Msg.GetSuccess() == nil {
			t.Fatalf("SetEffort(high) = (%v, %v), want a success", resp, err)
		}
		if got := f.shim.ExpectSetSessionEffort().GetEffort(); got != conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_HIGH {
			t.Fatalf("SetSessionEffort asked %v, want high", got)
		}
		awaitTopbar(t, f, topbar, "the selector at the confirmed high", func(v *frontendv1.TopbarView) bool {
			return v.GetEffortSelector().GetSupported().GetCurrent().GetLevel() == conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_HIGH
		})
	})
}
