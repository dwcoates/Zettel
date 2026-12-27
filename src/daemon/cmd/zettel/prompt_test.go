package main

import (
	"strings"
	"testing"

	frontendv1 "zettel/proto/frontend/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"
)

// newSeveralFixture is a CLI fixture whose registry also holds a workspace
// named docs, beside peer.
func newSeveralFixture() *cliFixture {
	f := newCLIFixture()
	f.unrostered = []*frontendv1.RosterRow{cliRow("ws-docs", "/wt/docs", "docs")}
	return f
}

func recipientTurn(id string) *zettelv1.PromptWorkspacesRecipient {
	return &zettelv1.PromptWorkspacesRecipient{Workspace: &workspacev1.WorkspaceRef{Id: id},
		Outcome: &zettelv1.PromptWorkspacesRecipient_Turn{Turn: &zettelv1.SubmitPromptTurn{}}}
}

func recipientRefused(id string) *zettelv1.PromptWorkspacesRecipient {
	return &zettelv1.PromptWorkspacesRecipient{Workspace: &workspacev1.WorkspaceRef{Id: id},
		Outcome: &zettelv1.PromptWorkspacesRecipient_Refused{Refused: &zettelv1.SubmitPromptError{
			Reason: &zettelv1.SubmitPromptError_UnknownWorkspace{UnknownWorkspace: &zettelv1.SubmitPromptUnknownWorkspace{}}}}}
}

func recipientFailed(id string) *zettelv1.PromptWorkspacesRecipient {
	return &zettelv1.PromptWorkspacesRecipient{Workspace: &workspacev1.WorkspaceRef{Id: id},
		Outcome: &zettelv1.PromptWorkspacesRecipient_Failed{Failed: &zettelv1.PromptWorkspacesRecipientFailed{Detail: "the store is gone"}}}
}

func TestPromptToSeveralWorkspacesIsOneSend(t *testing.T) {
	// Arrange
	f := newSeveralFixture()
	f.client.promptedSeveral = &zettelv1.PromptWorkspacesResponse{Result: &zettelv1.PromptWorkspacesResponse_Success{
		Success: &zettelv1.PromptWorkspacesSuccess{Recipients: []*zettelv1.PromptWorkspacesRecipient{recipientTurn("ws-peer"), recipientTurn("ws-docs")}}}}

	// Act: peer is named twice, by its name and its directory.
	code := f.run(workspaceNoun, "prompt", "-as-user", "peer, docs,/wt/peer", "please rebase")

	// Assert
	req := only[*zettelv1.PromptWorkspacesRequest](t, f)
	to := req.GetRecipients()
	if code != exitSuccess || len(to) != 2 || to[0].GetId() != "ws-peer" || to[1].GetId() != "ws-docs" {
		t.Fatalf("exit %d, recipients %v, stderr %q; want peer then docs, each once", code, to, f.errOut.String())
	}
	if req.GetSender().GetId() != "ws-caller" || !req.GetAsUser() || req.GetIdempotencyKey() == "" ||
		req.GetSaid().GetContent().GetBlocks()[0].GetText().GetText() != "please rebase" {
		t.Fatalf("request = %v, want the caller's prompt, sent as the user asked", req)
	}
	if singles := requestsOf[*zettelv1.SubmitPromptRequest](f); len(singles) != 0 {
		t.Fatalf("single prompts = %v, want none beside the one send", singles)
	}
}

func TestPromptNamingOneWorkspaceTwiceIsAPromptToOne(t *testing.T) {
	// Arrange
	f := newCLIFixture()

	// Act
	code := f.run(workspaceNoun, "prompt", "peer,peer", "please rebase")

	// Assert
	if req := only[*zettelv1.SubmitPromptRequest](t, f); code != exitSuccess || req.GetWorkspace().GetId() != "ws-peer" {
		t.Fatalf("exit %d, prompt %v; want peer prompted once", code, req)
	}
}

func TestPromptToSeveralSendsNothingWhenItCannotBeSentAsAsked(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "one name is no workspace's", args: []string{"peer,ghost", "hi"}, want: "ghost"},
		{name: "a Slack thread is handed to several", args: []string{"-slack-forward", "https://x.slack.com/archives/C1/p1", "peer,docs", "hi"}, want: "to one workspace"},
		{name: "only blank names", args: []string{" , ", "hi"}, want: "names its workspace"},
		{name: "no argument", want: "names its workspace"},
		{name: "no text", args: []string{"peer,docs"}, want: "the prompt's text, once"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newSeveralFixture()

			// Act
			code := f.run(workspaceNoun, append([]string{"prompt"}, tt.args...)...)

			// Assert
			if sent := len(requestsOf[*zettelv1.PromptWorkspacesRequest](f)) + len(requestsOf[*zettelv1.SubmitPromptRequest](f)); sent != 0 {
				t.Fatalf("%d prompts sent, want none", sent)
			}
			if code != exitFailure || !strings.Contains(f.errOut.String(), tt.want) {
				t.Fatalf("exit %d, stderr %q; want a failure saying %q", code, f.errOut.String(), tt.want)
			}
		})
	}
}

func TestPromptToSeveralSaysEachWorkspaceThatDidNotTakeIt(t *testing.T) {
	tests := []struct {
		name       string
		recipients []*zettelv1.PromptWorkspacesRecipient
		wantCode   int
		wantSaid   string
	}{
		{name: "one refused", recipients: []*zettelv1.PromptWorkspacesRecipient{recipientTurn("ws-peer"), recipientRefused("ws-docs")}, wantCode: exitSuccess, wantSaid: "the daemon has no workspace docs"},
		{name: "every one refused", recipients: []*zettelv1.PromptWorkspacesRecipient{recipientRefused("ws-peer"), recipientRefused("ws-docs")}, wantCode: exitRefused, wantSaid: "the daemon has no workspace peer"},
		{name: "one failed", recipients: []*zettelv1.PromptWorkspacesRecipient{recipientTurn("ws-peer"), recipientFailed("ws-docs")}, wantCode: exitFailure, wantSaid: "failed to prompt docs: the store is gone"},
		{name: "one with no outcome", recipients: []*zettelv1.PromptWorkspacesRecipient{recipientTurn("ws-peer"), {}}, wantCode: exitFailure, wantSaid: "did not say what became of the prompt to docs"},
		{name: "one refused for no reason", recipients: []*zettelv1.PromptWorkspacesRecipient{recipientTurn("ws-peer"),
			{Outcome: &zettelv1.PromptWorkspacesRecipient_Refused{Refused: &zettelv1.SubmitPromptError{}}}}, wantCode: exitFailure, wantSaid: "names no reason"},
		{name: "an answer for too few", recipients: []*zettelv1.PromptWorkspacesRecipient{recipientTurn("ws-peer")}, wantCode: exitFailure, wantSaid: "answered for 1 workspaces of the 2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newSeveralFixture()
			f.client.promptedSeveral = &zettelv1.PromptWorkspacesResponse{Result: &zettelv1.PromptWorkspacesResponse_Success{
				Success: &zettelv1.PromptWorkspacesSuccess{Recipients: tt.recipients}}}

			// Act
			code := f.run(workspaceNoun, "prompt", "peer,docs", "please rebase")

			// Assert
			if code != tt.wantCode || !strings.Contains(f.errOut.String(), tt.wantSaid) {
				t.Fatalf("exit %d, stderr %q; want %d saying %q", code, f.errOut.String(), tt.wantCode, tt.wantSaid)
			}
		})
	}
}

func TestPromptToSeveralFromAnUnknownSenderExitsRefused(t *testing.T) {
	// Arrange
	f := newSeveralFixture()
	f.client.promptedSeveral = &zettelv1.PromptWorkspacesResponse{Result: &zettelv1.PromptWorkspacesResponse_Error{Error: &zettelv1.PromptWorkspacesError{
		Cause: &zettelv1.PromptWorkspacesError_UnknownSender{UnknownSender: &zettelv1.PromptWorkspacesUnknownSender{}}}}}

	// Act
	code := f.run(workspaceNoun, "prompt", "peer,docs", "please rebase")

	// Assert
	if code != exitRefused || !strings.Contains(f.errOut.String(), "this workspace is unknown to the daemon") {
		t.Fatalf("exit %d, stderr %q; want the refusal said", code, f.errOut.String())
	}
}
