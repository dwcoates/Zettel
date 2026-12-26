package server

import (
	"context"
	"fmt"
	"testing"

	"connectrpc.com/connect"

	"zettel/daemon/internal/workspaceapi"
	conversationv1 "zettel/proto/conversation/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/bounce"
)

// setEffortRequest picks LEVEL for the fixture workspace.
func setEffortRequest(level conversationv1.AgentEffortLevel) *zettelv1.SetEffortRequest {
	return &zettelv1.SetEffortRequest{Workspace: ref(), Effort: level}
}

func TestSetEffortRelaysTheEchoedLevelToTheVerb(t *testing.T) {
	// Arrange.
	h := newHarness(t)

	// Act.
	resp, err := h.Client.SetEffort(context.Background(),
		connect.NewRequest(setEffortRequest(conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_HIGH)))

	// Assert.
	if err != nil {
		t.Fatalf("SetEffort: %v", err)
	}
	if resp.Msg.GetSuccess() == nil {
		t.Fatalf("result = %v, want success", resp.Msg.GetResult())
	}
	if h.Verbs.setEffort != conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_HIGH {
		t.Fatalf("verb saw %v, want the echoed high", h.Verbs.setEffort)
	}
}

func TestSetEffortRefusesAnInvalidLevel(t *testing.T) {
	tests := []struct {
		name  string
		level conversationv1.AgentEffortLevel
	}{
		{"unspecified", conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_UNSPECIFIED},
		{"a number the contract does not define", conversationv1.AgentEffortLevel(99)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)

			// Act.
			_, err := h.Client.SetEffort(context.Background(), connect.NewRequest(setEffortRequest(tt.level)))

			// Assert.
			if connect.CodeOf(err) != connect.CodeInvalidArgument {
				t.Fatalf("err = %v, want InvalidArgument", err)
			}
		})
	}
}

func TestSetEffortAnswersEachRefusalByItsArm(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want func(*zettelv1.SetEffortError) bool
	}{
		{
			name: "a level the selector never served",
			err:  &workspaceapi.Refusal{Arm: workspaceapi.ArmEffortNotSupported, Reason: "not served"},
			want: func(e *zettelv1.SetEffortError) bool { return e.GetNotSupported() != nil },
		},
		{
			name: "a level nothing can check names the model",
			err:  &workspaceapi.Refusal{Arm: workspaceapi.ArmEffortCapabilitiesUnknown, Reason: "not known", Fields: map[string]any{"model": "opus"}},
			want: func(e *zettelv1.SetEffortError) bool { return e.GetCapabilitiesUnknown().GetModel() == "opus" },
		},
		{
			name: "a level nothing can check, on a model not known",
			err:  &workspaceapi.Refusal{Arm: workspaceapi.ArmEffortCapabilitiesUnknown, Reason: "not known"},
			want: func(e *zettelv1.SetEffortError) bool {
				return e.GetCapabilitiesUnknown() != nil && e.GetCapabilitiesUnknown().Model == nil
			},
		},
		{
			name: "a standing cold gate",
			err:  &workspaceapi.Refusal{Arm: workspaceapi.ArmEffortColdGate, Reason: "parked"},
			want: func(e *zettelv1.SetEffortError) bool { return e.GetColdGate() != nil },
		},
		{
			name: "the shim's own not_supported",
			err:  &workspaceapi.ShimRefusal{Verb: "SetSessionEffort", Arm: workspaceapi.ArmEffortNotSupported, Detail: "no"},
			want: func(e *zettelv1.SetEffortError) bool { return e.GetNotSupported() != nil },
		},
		{
			name: "no session",
			err:  &workspaceapi.ShimRefusal{Verb: "SetSessionEffort", Arm: workspaceapi.ArmShimNoSession, Detail: "no"},
			want: func(e *zettelv1.SetEffortError) bool { return e.GetNoSession() != nil },
		},
		{
			name: "a switch the workspace's move cut",
			err:  fmt.Errorf("set effort: %w", bounce.ErrMovedAway),
			want: func(e *zettelv1.SetEffortError) bool { return e.GetTransferringAway().GetAddress() != "" },
		},
		{
			name: "the vendor's refusal carries its detail",
			err:  &workspaceapi.ShimRefusal{Verb: "SetSessionEffort", Arm: "vendor_refused", Detail: "the vendor said no"},
			want: func(e *zettelv1.SetEffortError) bool {
				return e.GetVendorRefused().GetDetail() == "the vendor said no"
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			h.Verbs.setEffortErr = tt.err

			// Act.
			resp, err := h.Client.SetEffort(context.Background(),
				connect.NewRequest(setEffortRequest(conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_HIGH)))

			// Assert.
			if err != nil {
				t.Fatalf("SetEffort answered a transport error: %v", err)
			}
			if !tt.want(resp.Msg.GetError()) {
				t.Fatalf("result = %v, want the arm", resp.Msg.GetResult())
			}
		})
	}
}
