package server

import (
	"context"
	"errors"
	"testing"

	"connectrpc.com/connect"

	"zettel/daemon/internal/workspaceapi"
	frontendv1 "zettel/proto/frontend/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/memorypopup"
)

func TestGetMemoryOverviewAnswersTheMeasuredOverview(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.Memory.overview = &frontendv1.SidebarMemoryOverview{Total: &frontendv1.SidebarMemoryTotal{FootprintBytes: 7}}

	// Act
	resp, err := h.Client.GetMemoryOverview(context.Background(), connect.NewRequest(&zettelv1.GetMemoryOverviewRequest{}))

	// Assert
	if err != nil || resp.Msg.GetSuccess().GetMeasured().GetTotal().GetFootprintBytes() != 7 {
		t.Fatalf("GetMemoryOverview = (%v, %v), want the measured overview", resp, err)
	}
}

func TestGetMemoryOverviewBeforeAnySampleIsNotYetMeasured(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	resp, err := h.Client.GetMemoryOverview(context.Background(), connect.NewRequest(&zettelv1.GetMemoryOverviewRequest{}))

	// Assert
	if err != nil || resp.Msg.GetSuccess().GetNotYetMeasured() == nil {
		t.Fatalf("GetMemoryOverview = (%v, %v), want not_yet_measured", resp, err)
	}
}

func TestGetMemoryOverviewAFailedSampleIsTheMeasurementFailedArm(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.Memory.overErr = memorypopup.ErrMeasurementFailed

	// Act
	resp, err := h.Client.GetMemoryOverview(context.Background(), connect.NewRequest(&zettelv1.GetMemoryOverviewRequest{}))

	// Assert
	if err != nil || resp.Msg.GetError().GetMeasurementFailed() == nil {
		t.Fatalf("GetMemoryOverview = (%v, %v), want measurement_failed", resp, err)
	}
}

func TestGetMemoryOverviewAnyOtherFailureIsInternal(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.Memory.overErr = errors.New("broken")

	// Act
	_, err := h.Client.GetMemoryOverview(context.Background(), connect.NewRequest(&zettelv1.GetMemoryOverviewRequest{}))

	// Assert
	if connect.CodeOf(err) != connect.CodeInternal {
		t.Fatalf("err = %v, want Internal", err)
	}
}

func TestGetMemoryOverviewCountsOnlyRegisteredOpenWorkspaces(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	if _, err := h.Client.GetMemoryOverview(context.Background(), connect.NewRequest(&zettelv1.GetMemoryOverviewRequest{})); err != nil {
		t.Fatalf("GetMemoryOverview: %v", err)
	}

	// Assert
	if len(h.Memory.open) != 1 || h.Memory.open[0] != testWorkspaceID {
		t.Fatalf("open set = %v, want exactly the registered open workspace", h.Memory.open)
	}
}

func TestGetWorkspaceMemoryAnswersTheWorkspacesLines(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.Memory.workspace = &frontendv1.SidebarWorkspaceMemory{Agent: &frontendv1.SidebarWorkspaceMemoryAgent{
		State: &frontendv1.SidebarWorkspaceMemoryAgent_NotRunning{NotRunning: &frontendv1.SidebarWorkspaceMemoryAgentNotRunning{}},
	}}

	// Act
	resp, err := h.Client.GetWorkspaceMemory(context.Background(), connect.NewRequest(&zettelv1.GetWorkspaceMemoryRequest{Workspace: ref()}))

	// Assert
	if err != nil || resp.Msg.GetSuccess().GetMemory().GetAgent().GetNotRunning() == nil {
		t.Fatalf("GetWorkspaceMemory = (%v, %v), want the workspace's lines", resp, err)
	}
}

func TestGetWorkspaceMemoryRefusesAnUnknownWorkspace(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	resp, err := h.Client.GetWorkspaceMemory(context.Background(), connect.NewRequest(&zettelv1.GetWorkspaceMemoryRequest{
		Workspace: &workspacev1.WorkspaceRef{Id: "ws-nope"},
	}))

	// Assert
	if err != nil || resp.Msg.GetError().GetUnknownWorkspace() == nil {
		t.Fatalf("GetWorkspaceMemory = (%v, %v), want unknown_workspace", resp, err)
	}
}

// TestGetWorkspaceMemoryNeverAnswersForAnotherDaemonsWorkspace pins why the
// popup cannot say that nothing runs in a workspace an older daemon still
// serves: this daemon holds no shim of it, and refuses rather than answers.
func TestGetWorkspaceMemoryNeverAnswersForAnotherDaemonsWorkspace(t *testing.T) {
	tests := []struct {
		name     string
		standing workspaceapi.Standing
		refused  func(e *zettelv1.GetWorkspaceMemoryError) bool
	}{
		{"not adopted here yet", workspaceapi.StandingNotYetAdopted, func(e *zettelv1.GetWorkspaceMemoryError) bool { return e.GetNotYetAdopted() != nil }},
		{"handed away", workspaceapi.StandingTransferringAway, func(e *zettelv1.GetWorkspaceMemoryError) bool { return e.GetTransferringAway() != nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.Ownership.standing = tt.standing

			// Act
			resp, err := h.Client.GetWorkspaceMemory(context.Background(), connect.NewRequest(&zettelv1.GetWorkspaceMemoryRequest{Workspace: ref()}))

			// Assert
			if err != nil || !tt.refused(resp.Msg.GetError()) {
				t.Fatalf("GetWorkspaceMemory = (%v, %v), want it refused for the daemon that serves the workspace", resp, err)
			}
		})
	}
}

func TestGetWorkspaceMemoryRefusesNoWorkspace(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	_, err := h.Client.GetWorkspaceMemory(context.Background(), connect.NewRequest(&zettelv1.GetWorkspaceMemoryRequest{}))

	// Assert
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument", err)
	}
}
