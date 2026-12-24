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

func TestTheEffortSelectorStartsAtTheConfigRootsLevelAndMovesOnTheShimsConfirmation(t *testing.T) {
	t.Parallel()
	// Arrange: the default root persists medium; the fake catalog's opus
	// accepts low, medium and high.
	f := newOpened(t, harness.Opts{DefaultSettings: `{"effortLevel":"medium"}`})
	topbar := f.d.WatchTopbar(f.ws)
	awaitTopbar(t, f, topbar, "the selector at the root's medium", func(v *frontendv1.TopbarView) bool {
		return v.GetEffortSelector().GetSupported().GetCurrent().GetLevel() == conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_MEDIUM
	})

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
}

// TestAPickedEffortIsStatedToTheNextDaemonsSession proves the seam between a
// pick on one daemon and the start on the next: the pick reaches the successor
// through the state file alone, and the start itself states it.
func TestAPickedEffortIsStatedToTheNextDaemonsSession(t *testing.T) {
	t.Parallel()
	// Arrange: high picked on the first daemon, which then shuts down.
	f := newOpened(t, harness.Opts{DurableState: true})
	if first := f.shim.ExpectStartSession(); first.Effort != nil {
		t.Fatalf("the first start states effort %v, want none before any pick", first.GetEffort())
	}
	resp, err := f.d.Client().SetEffort(f.d.Ctx(), connect.NewRequest(&zettelv1.SetEffortRequest{
		Workspace: f.ws,
		Effort:    conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_HIGH,
	}))
	if err != nil || resp.Msg.GetSuccess() == nil {
		t.Fatalf("SetEffort(high) = (%v, %v), want a success", resp, err)
	}
	shutdownNow(t, f.d)

	// Act.
	opts := f.d.SuccessorOpts()
	opts.ExpectWarnings = []string{"daemon.workspace.bring_up"}
	next := harness.StartDaemon(t, opts)
	open, err := next.Client().OpenWorkspace(next.Ctx(), connect.NewRequest(&zettelv1.OpenWorkspaceRequest{Workspace: f.ws}))
	if err != nil || open.Msg.GetSuccess() == nil {
		t.Fatalf("OpenWorkspace on the successor = (%v, %v), want a success", open, err)
	}

	// Assert.
	if got := next.OpenedShim(f.ws).ExpectStartSession(); got.GetEffort() != conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_HIGH {
		t.Fatalf("the successor's start states effort %v, want the picked high", got.Effort)
	}
}
