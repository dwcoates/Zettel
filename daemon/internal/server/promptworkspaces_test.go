package server

import (
	"context"
	"errors"
	"testing"

	"connectrpc.com/connect"

	conversationv1 "zettel/proto/conversation/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/prompthandler"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/workspace"
)

// secondRecipient registers a second workspace to prompt, named docs.
func secondRecipient(h *harness) *workspacev1.WorkspaceRef {
	h.DB.workspaces["ws-docs"] = workspacestate.Workspace{ID: "ws-docs", Dir: "/tmp/docs", Name: "docs"}
	return &workspacev1.WorkspaceRef{Id: "ws-docs", Dir: "/tmp/docs"}
}

func promptSeveralRequest(sender *workspacev1.WorkspaceRef, to ...*workspacev1.WorkspaceRef) *zettelv1.PromptWorkspacesRequest {
	return &zettelv1.PromptWorkspacesRequest{Sender: sender, Recipients: to, Said: workspace.SaidText("status?"), IdempotencyKey: "k-1"}
}

func TestValidatePromptWorkspacesRequest(t *testing.T) {
	sender, a, b := &workspacev1.WorkspaceRef{Id: "s", Dir: "/s"}, &workspacev1.WorkspaceRef{Id: "a", Dir: "/a"}, &workspacev1.WorkspaceRef{Id: "b", Dir: "/b"}
	tests := []struct {
		name  string
		edit  func(*zettelv1.PromptWorkspacesRequest)
		valid bool
	}{
		{name: "a whole request", edit: func(*zettelv1.PromptWorkspacesRequest) {}, valid: true},
		{name: "no sender", edit: func(r *zettelv1.PromptWorkspacesRequest) { r.Sender = nil }},
		{name: "no recipient", edit: func(r *zettelv1.PromptWorkspacesRequest) { r.Recipients = nil }},
		{name: "a recipient that names nothing", edit: func(r *zettelv1.PromptWorkspacesRequest) { r.Recipients[1] = &workspacev1.WorkspaceRef{} }},
		{name: "a recipient named twice", edit: func(r *zettelv1.PromptWorkspacesRequest) { r.Recipients[1] = a }},
		{name: "the sender itself", edit: func(r *zettelv1.PromptWorkspacesRequest) { r.Recipients[1] = sender }},
		{name: "no prompt", edit: func(r *zettelv1.PromptWorkspacesRequest) { r.Said = nil }},
		{name: "no key", edit: func(r *zettelv1.PromptWorkspacesRequest) { r.IdempotencyKey = "" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			req := promptSeveralRequest(sender, a, b)
			tt.edit(req)

			// Act
			err := validatePromptWorkspacesRequest(req)

			// Assert
			if (err == nil) != tt.valid {
				t.Fatalf("validate = %v, want valid=%v", err, tt.valid)
			}
		})
	}
}

func TestPromptWorkspacesPromptsEachRecipientAndDrawsOneRow(t *testing.T) {
	// Arrange
	h := newHarness(t)
	sentBy := registerSender(h)
	docs := secondRecipient(h)
	held := promptstate.HoldMerge
	h.Prompts.outcome = prompthandler.Outcome{Turn: "minted", Disposition: promptqueue.Disposition{Held: &held}}

	// Act
	resp, err := h.Client.PromptWorkspaces(context.Background(), connect.NewRequest(promptSeveralRequest(sentBy, ref(), docs)))

	// Assert
	if err != nil {
		t.Fatalf("PromptWorkspaces: %v", err)
	}
	got := resp.Msg.GetSuccess().GetRecipients()
	if len(got) != 2 || got[0].GetWorkspace().GetId() != ref().GetId() || got[1].GetWorkspace().GetId() != "ws-docs" {
		t.Fatalf("recipients = %v, want both, in order", got)
	}
	for _, r := range got {
		if r.GetTurn().GetTurn().GetValue() != "minted" || !r.GetTurn().GetHeld() {
			t.Fatalf("recipient = %v, want the held turn it minted", r)
		}
	}
	if h.Prompts.submits != 2 || h.Prompts.lastWorkspace != "ws-docs" || h.Prompts.lastKey != "k-1/ws-docs" ||
		h.Prompts.lastOrigin != conversationv1.PromptOrigin_PROMPT_ORIGIN_AGENT_SENT || h.Prompts.lastSentBy == nil || *h.Prompts.lastSentBy != senderWorkspaceID {
		t.Fatalf("submits %d, last to %q under %q as %v from %v; want an agent-sent prompt to each", h.Prompts.submits, h.Prompts.lastWorkspace, h.Prompts.lastKey, h.Prompts.lastOrigin, h.Prompts.lastSentBy)
	}
	rows := h.Feed.sentRows()
	for _, row := range rows {
		if row.sender != senderWorkspaceID || row.key != "k-1" {
			t.Fatalf("sent rows = %+v, want the one row of the send alone", rows)
		}
	}
	last := rows[len(rows)-1].to
	if len(last) != 2 || last[0].Name != "test" || last[1].Name != "docs" || !last[0].Fate.Queued || !last[1].Fate.Queued {
		t.Fatalf("sent to %+v, want both recipients, each held", last)
	}
}

func TestPromptWorkspacesGoesOnPastARecipientThatDoesNotTakeThePrompt(t *testing.T) {
	ghost := &workspacev1.WorkspaceRef{Id: "ws-ghost", Dir: "/tmp/ghost"}
	tests := []struct {
		name  string
		first *workspacev1.WorkspaceRef
		err   error
		check func(*zettelv1.PromptWorkspacesRecipient) bool
		// wantDrawn is how many recipients the row names.
		wantDrawn int
	}{
		{name: "one the registry does not name", first: ghost, wantDrawn: 1, check: func(r *zettelv1.PromptWorkspacesRecipient) bool {
			return r.GetRefused().GetUnknownWorkspace() != nil
		}},
		{name: "every one refuses", first: ref(), err: &promptqueue.NoSessionError{Cause: "no revival is wired"}, wantDrawn: 2, check: func(r *zettelv1.PromptWorkspacesRecipient) bool {
			return r.GetRefused().GetNoSession() != nil
		}},
		{name: "every submission fails", first: ref(), err: errors.New("boom"), check: func(r *zettelv1.PromptWorkspacesRecipient) bool {
			return r.GetFailed().GetDetail() != ""
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			sentBy := registerSender(h)
			docs := secondRecipient(h)
			h.Prompts.outcome, h.Prompts.err = prompthandler.Outcome{Turn: "minted"}, tt.err

			// Act
			resp, err := h.Client.PromptWorkspaces(context.Background(), connect.NewRequest(promptSeveralRequest(sentBy, tt.first, docs)))

			// Assert
			if err != nil {
				t.Fatalf("PromptWorkspaces: %v", err)
			}
			got := resp.Msg.GetSuccess().GetRecipients()
			if len(got) != 2 || !tt.check(got[0]) || h.Prompts.lastWorkspace != "ws-docs" {
				t.Fatalf("recipients = %v, last to %q; want the first's outcome typed and docs prompted all the same", got, h.Prompts.lastWorkspace)
			}
			drawn := 0
			if rows := h.Feed.sentRows(); len(rows) > 0 {
				drawn = len(rows[len(rows)-1].to)
			}
			if drawn != tt.wantDrawn {
				t.Fatalf("the row names %d recipients, want %d", drawn, tt.wantDrawn)
			}
		})
	}
}

func TestPromptWorkspacesFromAnUnknownSenderPromptsNobody(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	resp, err := h.Client.PromptWorkspaces(context.Background(), connect.NewRequest(promptSeveralRequest(&workspacev1.WorkspaceRef{Id: "ws-gone", Dir: "/tmp/gone"}, ref())))

	// Assert
	if err != nil || resp.Msg.GetError().GetUnknownSender() == nil || h.Prompts.submits != 0 || len(h.Feed.sentRows()) != 0 {
		t.Fatalf("PromptWorkspaces = %v, %v, submits %d; want unknown_sender and nothing sent", resp, err, h.Prompts.submits)
	}
}

func TestPromptWorkspacesFailsWhenItsRegistryCannotBeRead(t *testing.T) {
	for _, unreadable := range []ids.WorkspaceID{senderWorkspaceID, "ws-docs"} {
		t.Run(string(unreadable), func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			sentBy := registerSender(h)
			docs := secondRecipient(h)
			h.DB.workspaceErrs = map[ids.WorkspaceID]error{unreadable: errors.New("database is locked")}

			// Act
			_, err := h.Client.PromptWorkspaces(context.Background(), connect.NewRequest(promptSeveralRequest(sentBy, docs)))

			// Assert
			if err == nil || h.Prompts.submits != 0 {
				t.Fatalf("err %v, submits %d; want a failure and nothing sent", err, h.Prompts.submits)
			}
		})
	}
}

func TestABatchedPromptNamesItsSender(t *testing.T) {
	// Act
	err := validateSubmitPromptRequest(&zettelv1.SubmitPromptRequest{Workspace: ref(), Said: workspace.SaidText("hi"), IdempotencyKey: "k",
		Origin: conversationv1.PromptOrigin_PROMPT_ORIGIN_USER_SENT, Batched: true})

	// Assert
	if err == nil {
		t.Fatal("a batched prompt no agent sent was taken")
	}
}

func TestAGatherIsDrawnAsOneSentRow(t *testing.T) {
	// Arrange
	h := newHarness(t)
	sentBy := registerSender(h)
	h.Gathers.target = h.DB.workspaces[testWorkspaceID]
	h.Prompts.outcome = prompthandler.Outcome{Turn: "minted"}

	// Act
	if _, err := h.Client.GatherWorkspaces(context.Background(), connect.NewRequest(gatherRequest(sentBy))); err != nil {
		t.Fatal(err)
	}

	// Assert: the row is the gather's own, never one keyed by a target's submission.
	rows := h.Feed.sentRows()
	if len(rows) != 1 || rows[0].key != "k-1" || len(rows[0].to) != 1 || rows[0].to[0].Name != "test" {
		t.Fatalf("sent rows = %+v, want the gather's one row", rows)
	}
}
