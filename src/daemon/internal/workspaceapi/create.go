package workspaceapi

import (
	"fmt"

	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"
)

// SaidText composes the one canonical prompt form from plain text, for the
// verbs that prompt a workspace with a text of their own, so two spellings of
// "the user said this" cannot drift.
//
// THE COMPOSITION ITSELF LIVES IN THE FEED PACKAGE, which draws a fork's
// ported prompt rows from the same shape and cannot import this one. This is
// the name the daemon's ingress paths already code against.
func SaidText(text string) *conversationv1.UserSaid { return promptstate.SaidText(text) }

// ContextSelectionKind is which kind of bubble the context workspace's feed
// had selected (zettel.v1.HostWorkspaceSelection's arms). Its value is
// what a held create's row stores.
type ContextSelectionKind string

const (
	// ContextSelectionResponse is a final response of the agent's.
	ContextSelectionResponse ContextSelectionKind = "response"
	// ContextSelectionPrompt is a prompt a rollback can reach.
	ContextSelectionPrompt ContextSelectionKind = "prompt"
	// ContextSelectionBubble is any other bubble: an interim or thinking
	// response, an agent prompt, or a user prompt a rollback cannot reach.
	ContextSelectionBubble ContextSelectionKind = "bubble"
)

// Phrase is how the selection note names the kind to the agent.
func (k ContextSelectionKind) Phrase() string {
	switch k {
	case ContextSelectionResponse:
		return "a final response of its agent's"
	case ContextSelectionPrompt:
		return "a prompt sent to its agent"
	case ContextSelectionBubble:
		return "an interim or thinking response, an agent prompt, or an older prompt"
	}
	panic(fmt.Sprintf("workspace: unknown context selection kind %q", string(k)))
}

// ContextSelection is the bubble a context workspace's feed had selected when
// a one-shot about it was asked for, as the daemon held it then.
type ContextSelection struct {
	// Kind is which kind of bubble it is.
	Kind ContextSelectionKind
	// Row is its feed row id (frontend.v1.FeedId.value).
	Row string
	// Markdown is its text as the feed draws it.
	Markdown string
}
