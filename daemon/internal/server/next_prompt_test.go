package server

import (
	"context"
	"strings"
	"testing"

	"connectrpc.com/connect"

	learnv1 "zettel/proto/learn/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/prompthandler"
)

// referenceText names what R refers to, as "kind:what", for a comparison.
func referenceText(r *zettelv1.HostWorkspaceNextPromptReference) string {
	switch ref := r.GetReference().(type) {
	case *zettelv1.HostWorkspaceNextPromptReference_None:
		return "none"
	case *zettelv1.HostWorkspaceNextPromptReference_Question:
		return "question:" + ref.Question.GetRow().GetValue()
	case *zettelv1.HostWorkspaceNextPromptReference_ResponseWords:
		return "words:" + ref.ResponseWords.GetRow().GetValue() + ":" + ref.ResponseWords.GetWords()
	case *zettelv1.HostWorkspaceNextPromptReference_Reply:
		return "reply:" + ref.Reply.GetRow().GetValue()
	case *zettelv1.HostWorkspaceNextPromptReference_ChatNode:
		return "chat:" + ref.ChatNode.GetNode().GetId() + ":" + ref.ChatNode.GetQuote().GetText()
	}
	return "unset"
}

// nextReference answers what the host watch says H's next prompt refers to now.
func nextReference(t *testing.T, h *harness) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := h.Client.WatchHostWorkspace(ctx, connect.NewRequest(&zettelv1.WatchHostWorkspaceRequest{Workspace: ref()}))
	if err != nil {
		t.Fatalf("WatchHostWorkspace: %v", err)
	}
	return referenceText(receivePush(t, stream, "a next prompt reference", (*zettelv1.WatchHostWorkspaceResponse).GetNextPromptReference))
}

// TestTheHostIsToldWhatSubmitPromptActsOn pins the one order: each case holds
// some of a question, a highlight and a selection, reads what the host is told,
// and sends a prompt, whose own outcome must be that one's.
func TestTheHostIsToldWhatSubmitPromptActsOn(t *testing.T) {
	tests := []struct {
		name                           string
		question, highlight, selection bool
		want                           string
		// acted reports that the prompt did what WANT says.
		acted func(h *harness, resp *zettelv1.SubmitPromptSuccess) bool
	}{
		{name: "nothing", want: "none", acted: func(h *harness, _ *zettelv1.SubmitPromptSuccess) bool {
			return promptText(h.Prompts.lastSaid) == "hello"
		}},
		{name: "a selection", selection: true, want: "reply:row-1", acted: func(h *harness, _ *zettelv1.SubmitPromptSuccess) bool {
			return h.Prompts.submits == 1 && strings.Contains(quotedText(h.Prompts.lastSaid), "text of row-1")
		}},
		{name: "a highlight over a selection", highlight: true, selection: true, want: "words:row-1:entropy", acted: func(_ *harness, r *zettelv1.SubmitPromptSuccess) bool {
			return r.GetResponseRevising() != nil
		}},
		{name: "a question over both", question: true, highlight: true, selection: true, want: "question:row-1", acted: func(_ *harness, r *zettelv1.SubmitPromptSuccess) bool {
			return r.GetQuestionSent() != nil
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			withAskable(h)
			withRevisable(h)
			withQuestionIntake(h)
			h.Feed.finals = feedIDs("row-1")
			h.Prompts.outcome = prompthandler.Outcome{Turn: "turn-1"}
			if tc.selection {
				clickRow(t, h, "row-1")
			}
			if tc.highlight {
				highlight(t, h, "row-1", "entropy")
			}
			if tc.question {
				ask(t, h, "row-1")
			}

			// Act
			told := nextReference(t, h)
			resp, err := h.Client.SubmitPrompt(context.Background(), connect.NewRequest(submitRequest()))

			// Assert
			if err != nil {
				t.Fatalf("SubmitPrompt: %v", err)
			}
			if told != tc.want {
				t.Fatalf("the host was told %q, want %q", told, tc.want)
			}
			if !tc.acted(h, resp.Msg.GetSuccess()) {
				t.Fatalf("SubmitPrompt answered %v, which is not what %q says", resp.Msg, told)
			}
		})
	}
}

func TestTheHostIsToldEachChangeOfTheNextPromptsReference(t *testing.T) {
	// Arrange
	h := newHarness(t)
	withAskable(h)
	withRevisable(h)
	withQuestionIntake(h)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := h.Client.WatchHostWorkspace(ctx, connect.NewRequest(&zettelv1.WatchHostWorkspaceRequest{Workspace: ref()}))
	if err != nil {
		t.Fatalf("WatchHostWorkspace: %v", err)
	}
	next := func() string {
		return referenceText(receivePush(t, stream, "a next prompt reference", (*zettelv1.WatchHostWorkspaceResponse).GetNextPromptReference))
	}
	steps := []struct {
		name string
		do   func()
		want string
	}{
		{name: "the subscription", do: func() {}, want: "none"},
		{name: "a highlight", do: func() { highlight(t, h, "row-1", "entropy") }, want: "words:row-1:entropy"},
		{name: "a question over it", do: func() { ask(t, h, "row-2") }, want: "question:row-2"},
		{name: "the question's prompt, which leaves the highlight", want: "words:row-1:entropy", do: func() {
			if _, err := h.Client.SubmitPrompt(context.Background(), connect.NewRequest(submitRequest())); err != nil {
				t.Fatalf("SubmitPrompt: %v", err)
			}
		}},
		{name: "the highlight's clear", do: func() { clearHighlight(t, h) }, want: "none"},
	}
	for _, step := range steps {
		// Act
		step.do()

		// Assert
		if got := next(); got != step.want {
			t.Fatalf("after %s the host was told %q, want %q", step.name, got, step.want)
		}
	}
}

func TestTheHostOfAChatThreadIsToldTheAnswerItsNextQuestionIsAskedOf(t *testing.T) {
	tests := []struct {
		name string
		from *learnv1.NodeParent
		want string
	}{
		{name: "an answer", from: nodeParent("n1", ""), want: "chat:n1:"},
		{name: "highlighted words of one", from: nodeParent("n1", "blue"), want: "chat:n1:blue"},
		{name: "the thread's start", from: &learnv1.NodeParent{Origin: &learnv1.NodeParent_ThreadStart{ThreadStart: &learnv1.NodeParentThreadStart{}}}, want: "none"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			thread := withThread(h)
			h.Chat.NextAsk(testThreadID).Publish(tc.from)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			// Act
			stream, err := h.Client.WatchHostWorkspace(ctx, connect.NewRequest(&zettelv1.WatchHostWorkspaceRequest{Workspace: thread}))
			if err != nil {
				t.Fatalf("WatchHostWorkspace: %v", err)
			}

			// Assert
			got := referenceText(receivePush(t, stream, "a next prompt reference", (*zettelv1.WatchHostWorkspaceResponse).GetNextPromptReference))
			if got != tc.want {
				t.Fatalf("the host was told %q, want %q", got, tc.want)
			}
		})
	}
}
