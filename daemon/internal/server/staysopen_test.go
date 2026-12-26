package server

import (
	"context"
	"strings"
	"testing"

	"connectrpc.com/connect"

	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/workspace"
	"zettel/daemon/internal/wsm"
)

// askedStandard is a standard create the test workspace's agent asks for,
// naming neither a one-shot nor a reason to stay open, changed by EDIT.
func askedStandard(h *harness, edit func(*zettelv1.CreateWorkspaceRequest)) *zettelv1.CreateWorkspaceRequest {
	req := standardCreate(registeredRepoRef(h), "")
	req.Requester = workspaceRequester(ref())
	if edit != nil {
		edit(req)
	}
	return req
}

// landingOnPrimary is the landing target naming the primary branch outright.
func landingOnPrimary() *zettelv1.WorkspaceLandingTarget {
	return &zettelv1.WorkspaceLandingTarget{Target: &zettelv1.WorkspaceLandingTarget_Primary{Primary: &zettelv1.WorkspaceLandingTargetPrimary{}}}
}

func TestAWorkspacesCreateNamingNeitherAOneShotNorAReasonIsRefused(t *testing.T) {
	tests := []struct {
		name string
		edit func(*zettelv1.CreateWorkspaceRequest)
	}{
		{name: "neither named"},
		{name: "an empty reason", edit: func(r *zettelv1.CreateWorkspaceRequest) { r.GetStandard().StaysOpen = staysOpen("") }},
		{name: "a blank reason", edit: func(r *zettelv1.CreateWorkspaceRequest) { r.GetStandard().StaysOpen = staysOpen(" \t\n") }},
		{name: "a child", edit: func(r *zettelv1.CreateWorkspaceRequest) { r.GetStandard().Relationship = childRelationship(ref()) }},
		{name: "a landing on the primary branch", edit: func(r *zettelv1.CreateWorkspaceRequest) { r.GetStandard().LandingTarget = landingOnPrimary() }},
		{name: "a landing into a workspace", edit: func(r *zettelv1.CreateWorkspaceRequest) {
			r.GetStandard().LandingTarget = &zettelv1.WorkspaceLandingTarget{Target: &zettelv1.WorkspaceLandingTarget_Workspace{
				Workspace: &zettelv1.WorkspaceLandingTargetWorkspace{Workspace: ref()}}}
		}},
		{name: "a prompt", edit: func(r *zettelv1.CreateWorkspaceRequest) {
			r.GetStandard().InitialPrompt = workspace.SaidText("fix the feed")
		}},
		{name: "a forked context", edit: func(r *zettelv1.CreateWorkspaceRequest) { r.ContextOrigin = forkContext(ref()) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)

			// Act
			resp, err := h.Client.CreateWorkspace(context.Background(), connect.NewRequest(askedStandard(h, tt.edit)))

			// Assert
			if err != nil {
				t.Fatalf("CreateWorkspace: %v", err)
			}
			if got := resp.Msg.GetError().GetStaysOpenUnstated().GetWorkspace().GetId(); got != string(testWorkspaceID) || len(h.Verbs.createSpecs) != 0 {
				t.Fatalf("result = %v (creates %d), want stays_open_unstated naming the requester and no create", resp.Msg.GetResult(), len(h.Verbs.createSpecs))
			}
		})
	}
}

func TestTheUnstatedStaysOpenRefusalSaysWhichChoiceIsForWhat(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	resp, err := h.Client.CreateWorkspace(context.Background(), connect.NewRequest(askedStandard(h, nil)))

	// Assert
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	detail := resp.Msg.GetError().GetStaysOpenUnstated().GetDetail()
	for _, want := range []string{"a task that lands as one branch is a one-shot", "-one-shot", "-stays-open REASON is only for", "open-ended work with the user", "coordinating several pieces"} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail = %q, want it to say %q", detail, want)
		}
	}
}

func TestTheUnstatedStaysOpenRefusalIsRecordedOnce(t *testing.T) {
	// Arrange
	log := &recordingLogger{}
	h := newHarness(t, func(deps *Deps) { deps.Log = &fakeSurfaces{global: log, workspace: log} })

	// Act
	if _, err := h.Client.CreateWorkspace(context.Background(), connect.NewRequest(askedStandard(h, nil))); err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	// Assert
	var refusals []logRecord
	for _, rec := range log.at("INFO") {
		if rec.Context["arm"] == workspace.ArmStaysOpenUnstated {
			refusals = append(refusals, rec)
		}
	}
	if len(refusals) != 1 || refusals[0].Context["requester"] != string(testWorkspaceID) || refusals[0].Context["reason"] != staysOpenUnstatedDetail {
		t.Fatalf("records = %+v, want one naming the arm, the requester and the reason", refusals)
	}
}

func TestACreateThatOwesNoReasonOrGivesOneIsMade(t *testing.T) {
	tests := []struct {
		name string
		req  func(h *harness) *zettelv1.CreateWorkspaceRequest
		want string
	}{
		{name: "a workspace's one-shot", req: func(h *harness) *zettelv1.CreateWorkspaceRequest {
			req := oneShotCreate(registeredRepoRef(h), nil)
			req.Requester = workspaceRequester(ref())
			return req
		}},
		{name: "a workspace's create with a reason, trimmed", req: func(h *harness) *zettelv1.CreateWorkspaceRequest {
			return askedStandard(h, func(r *zettelv1.CreateWorkspaceRequest) {
				r.GetStandard().StaysOpen = staysOpen(" coordinates the rollout\n")
			})
		}, want: "coordinates the rollout"},
		{name: "the user's own create", req: func(h *harness) *zettelv1.CreateWorkspaceRequest {
			return standardCreate(registeredRepoRef(h), "")
		}},
		{name: "the Slack emoji-ack system's create", req: func(h *harness) *zettelv1.CreateWorkspaceRequest {
			return askedStandard(h, func(r *zettelv1.CreateWorkspaceRequest) {
				r.Originator = emojiAckOriginator()
				r.SlackOrigin = &zettelv1.CreateWorkspaceSlackOrigin{ThreadUrl: "https://acme.slack.com/archives/C1/p1730000000123456"}
			})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.Verbs.createRec = wsm.Workspace{ID: "ws-created", Dir: "/tmp/ws", Name: "minted"}

			// Act
			resp, err := h.Client.CreateWorkspace(context.Background(), connect.NewRequest(tt.req(h)))

			// Assert
			if err != nil || resp.Msg.GetSuccess() == nil {
				t.Fatalf("CreateWorkspace = (%v, %v), want success", resp, err)
			}
			if got := h.Verbs.createSpecs[0].StaysOpen; got != tt.want {
				t.Fatalf("spec reason = %q, want %q", got, tt.want)
			}
		})
	}
}
