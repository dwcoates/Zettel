package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"connectrpc.com/connect"

	"zettel/daemon/internal/promptapi"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/publish"
)

// WORDS HIGHLIGHTED IN A FINAL RESPONSE. The daemon is the only holder of each
// workspace's highlight (endpoint_select_response_text.proto): while one is
// held, the prompt the user sends revises the highlighted response instead of
// starting a turn, and the highlight ends with the prompt that took it.

// Revisions runs the revisions a highlighted prompt asks for
// (internal/revision).
type Revisions interface {
	// Revise marks the response pending and queues the revision.
	// promptapi.ErrNotRevisable refuses a row that is no settled final
	// response.
	Revise(ws ids.WorkspaceID, ask promptapi.Ask) error
	// Stop stops the workspace's running and queued revisions, answering how
	// many it stopped (a turn stop, zettel.v1.InterruptTurn).
	Stop(ws ids.WorkspaceID) int
}

// responseHighlight is one workspace's held highlight.
type responseHighlight struct {
	row   *frontendv1.FeedId
	words string
}

// responseHighlights is every workspace's held highlight. ITS MUTEX ALSO
// GUARDS EVERY PUBLICATION of the state it leaves (responseHighlightTopic),
// so the published state is always the state held: a change and its
// publication never interleave with another call's.
type responseHighlights struct {
	mu   sync.Mutex
	held map[ids.WorkspaceID]responseHighlight
	// next is told every change, under mu.
	next *nextPrompts
}

// set holds HIGHLIGHT as WS's, none for nil. The caller holds h.mu.
func (h *responseHighlights) set(ws ids.WorkspaceID, highlight *responseHighlight) {
	if highlight == nil {
		delete(h.held, ws)
	} else {
		h.held[ws] = *highlight
	}
	h.next.change(ws, func(p *nextPromptParts) { p.highlight = highlight })
}

// responseHighlightTopic answers a workspace's response-highlight topic
// (frontend.v1.FeedResponseHighlight), creating it on first use. Publish to
// it only with s.highlights.mu held.
func (s *server) responseHighlightTopic(ws ids.WorkspaceID) *publish.Topic[*frontendv1.FeedResponseHighlight] {
	return perWorkspace(s, s.responseHighlightTopics, ws)
}

// watchResponseHighlight subscribes a root feed's watch to WS's highlight. A
// topic nothing was published on yet is SEEDED WITH NONE first, so a watch
// accepted by a daemon that never held a highlight for WS (one just
// restarted) is told it holds none.
func (s *server) watchResponseHighlight(ctx context.Context, ws ids.WorkspaceID) (<-chan *frontendv1.FeedResponseHighlight, func()) {
	topic := s.responseHighlightTopic(ws)
	s.highlights.mu.Lock()
	defer s.highlights.mu.Unlock()
	if _, published := topic.Latest(); !published {
		topic.Publish(feedHighlightNone())
	}
	return topic.SubscribeStream(ctx)
}

// setResponseHighlight holds HIGHLIGHT for WS, or clears it when HIGHLIGHT is
// nil, and publishes the state it leaves. Nothing changes for a released
// workspace, whose highlight is its successor's.
func (s *server) setResponseHighlight(ws ids.WorkspaceID, highlight *responseHighlight) {
	topic := s.responseHighlightTopic(ws)
	s.highlights.mu.Lock()
	defer s.highlights.mu.Unlock()
	if s.lateChange("daemon.server.response_highlight", ws) {
		return
	}
	s.highlights.set(ws, highlight)
	if highlight == nil {
		topic.Publish(feedHighlightNone())
		return
	}
	topic.Publish(&frontendv1.FeedResponseHighlight{State: &frontendv1.FeedResponseHighlight_Held{
		Held: feedHighlightWords(*highlight),
	}})
}

// takeResponseHighlight answers WS's highlight and ends it, false when none is
// held. A take publishes `taken`, whatever the prompt that took it then does
// (a refused revision included), so the page drops the paint of words no
// longer held.
func (s *server) takeResponseHighlight(ws ids.WorkspaceID) (responseHighlight, bool) {
	return s.takeResponseHighlightIf(ws, func(responseHighlight) bool { return true })
}

// takeResponseHighlightIf is takeResponseHighlight for a highlight WANTED
// answers; any other stays held.
func (s *server) takeResponseHighlightIf(ws ids.WorkspaceID, wanted func(responseHighlight) bool) (responseHighlight, bool) {
	topic := s.responseHighlightTopic(ws)
	s.highlights.mu.Lock()
	defer s.highlights.mu.Unlock()
	held, ok := s.highlights.held[ws]
	if !ok || !wanted(held) {
		return responseHighlight{}, false
	}
	s.highlights.set(ws, nil)
	topic.Publish(&frontendv1.FeedResponseHighlight{State: &frontendv1.FeedResponseHighlight_Taken{
		Taken: feedHighlightWords(held),
	}})
	return held, true
}

// feedHighlightNone is the root feed's FeedResponseHighlight for no highlight.
func feedHighlightNone() *frontendv1.FeedResponseHighlight {
	return &frontendv1.FeedResponseHighlight{State: &frontendv1.FeedResponseHighlight_None{None: &frontendv1.FeedResponseHighlightNone{}}}
}

// feedHighlightWords is HELD's words as the root feed states them.
func feedHighlightWords(held responseHighlight) *frontendv1.FeedResponseHighlightWords {
	return &frontendv1.FeedResponseHighlightWords{Row: held.row, Words: held.words}
}

// SelectResponseText holds the words highlighted in a final response, or
// clears them.
func (s *server) SelectResponseText(
	ctx context.Context,
	req *connect.Request[zettelv1.SelectResponseTextRequest],
) (*connect.Response[zettelv1.SelectResponseTextResponse], error) {
	const rpc = "SelectResponseText"
	if err := validateSelectResponseTextRequest(req.Msg); err != nil {
		return nil, err
	}
	resp := &zettelv1.SelectResponseTextResponse{}
	subject, cerr, done := s.subjectFor(ctx, rpc, req.Msg.GetWorkspace(), resp)
	if done {
		return answer(resp, cerr)
	}
	ws := subject.Record.ID
	highlighted := req.Msg.GetSelection().GetHighlighted()
	if highlighted == nil {
		s.setResponseHighlight(ws, nil)
		if cerr, late := s.overtaken(subject, rpc, resp); late {
			return answer(resp, cerr)
		}
		subject.Log.Debug(rpc, "the response highlight was cleared", nil)
		resp.Result = &zettelv1.SelectResponseTextResponse_Success{Success: &zettelv1.SelectResponseTextSuccess{}}
		return connect.NewResponse(resp), nil
	}
	row := highlighted.GetRow()
	_, revisable := s.deps.Feed.RevisableFinalResponse(ws, row)
	if revisable {
		s.setResponseHighlight(ws, &responseHighlight{row: row, words: highlighted.GetWords()})
	}
	// A HIGHLIGHT THAT MET THE RELEASE IS THE SUCCESSOR'S, whether the feed had
	// let the row go already or the highlight was not kept.
	if cerr, late := s.overtaken(subject, rpc, resp); late {
		return answer(resp, cerr)
	}
	if !revisable {
		return answer(resp, s.refuse(subject.Log, rpc, resp, refusal{
			Arm:    "not_a_final_response",
			Reason: fmt.Sprintf("the row %q is not a settled final response of this workspace's root feed", row.GetValue()),
		}))
	}
	subject.Log.Debug(rpc, "words of a final response were highlighted; the next prompt revises it", dlog.Context{
		"row": row.GetValue(), "words": len(highlighted.GetWords()),
	})
	s.responseTextHighlighted(subject.Log, ws, row)
	resp.Result = &zettelv1.SelectResponseTextResponse_Success{Success: &zettelv1.SelectResponseTextSuccess{}}
	return connect.NewResponse(resp), nil
}

// responseTextHighlighted pushes response_text_highlighted onto the
// workspace's host stream: the reader highlighted words the next prompt
// revises, so Emacs puts the keyboard in the composer in insert state. It
// rides the host EVENT stream, never a topic, so a reconnect never focuses
// the composer again for a highlight made long before (as
// chatTextHighlighted).
func (s *server) responseTextHighlighted(log dlog.Logger, ws ids.WorkspaceID, row *frontendv1.FeedId) {
	log.Info("SelectResponseText", "words of a final response were highlighted; asked the host to focus the composer",
		dlog.Context{"row": row.GetValue()})
	s.hostEventStream(ws).Emit(&zettelv1.WatchHostWorkspaceResponse{
		Push: &zettelv1.WatchHostWorkspaceResponse_ResponseTextHighlighted{
			ResponseTextHighlighted: &zettelv1.HostWorkspaceResponseTextHighlighted{},
		},
	})
}

// validateSelectResponseTextRequest requires the workspace and a selection: a
// highlight names its row and words that are not blank.
func validateSelectResponseTextRequest(req *zettelv1.SelectResponseTextRequest) *connect.Error {
	if err := validateWorkspaceRef("workspace", req.GetWorkspace()); err != nil {
		return err
	}
	switch state := req.GetSelection().GetState().(type) {
	case *zettelv1.SelectResponseTextSelection_Cleared:
		return nil
	case *zettelv1.SelectResponseTextSelection_Highlighted:
		if err := validateFeedID("selection.highlighted.row", state.Highlighted.GetRow()); err != nil {
			return err
		}
		if strings.TrimSpace(state.Highlighted.GetWords()) == "" {
			return invalid("selection.highlighted.words", "the highlighted words are required")
		}
		return nil
	}
	return invalid("selection.state", "a selection is highlighted or cleared")
}

// submitRevision is SubmitPrompt's body for a prompt sent while words of a
// final response were highlighted: the response is revised to answer it, and
// no turn is minted.
func (s *server) submitRevision(
	ctx context.Context,
	subject resolved,
	req *zettelv1.SubmitPromptRequest,
	resp *zettelv1.SubmitPromptResponse,
	held responseHighlight,
) (*connect.Response[zettelv1.SubmitPromptResponse], error) {
	const rpc = "SubmitPrompt"
	err := s.handRevision(ctx, subject, held, req.GetIdempotencyKey(), req.GetSaid())
	switch {
	case errors.Is(err, promptapi.ErrNotRevisable):
		if cerr, late := s.submitOvertaken(subject, resp); late {
			return answer(resp, cerr)
		}
		// THE HIGHLIGHTED RESPONSE IS GONE (a rollback took it, a reload
		// dropped it): the prompt is refused rather than delivered as a turn
		// the user did not mean to send.
		return answer(resp, s.refuse(subject.Log, rpc, resp, submitRefusal(s.fill(refusal{
			Arm:      "reference_response_unresolvable",
			Reason:   fmt.Sprintf("the highlighted row %q is no longer a settled final response of this workspace", held.row.GetValue()),
			NotFound: true,
		}))))
	case err != nil:
		return s.handOffFailed(subject, resp, err)
	}
	resp.Result = &zettelv1.SubmitPromptResponse_Success{Success: &zettelv1.SubmitPromptSuccess{
		Outcome: &zettelv1.SubmitPromptSuccess_ResponseRevising{ResponseRevising: &zettelv1.SubmitPromptResponseRevising{Row: held.row}},
	}}
	return connect.NewResponse(resp), nil
}

// handRevision asks for the revision of the response HELD highlights words of,
// as SAID answers them, under the send's KEY. promptapi.ErrNotRevisable is a
// response that is gone.
//
// THE KEY IS CLAIMED FOR THE REVISION as for any submission, so another try of
// this send is a duplicate, never a prompt to the workspace beside the
// revision it already asked for.
func (s *server) handRevision(ctx context.Context, subject resolved, held responseHighlight, key string, said *conversationv1.UserSaid) error {
	err := s.deps.Prompts.HandOff(ctx, subject.Record.ID, key, func() (bool, error) {
		err := s.deps.Revisions.Revise(subject.Record.ID, promptapi.Ask{Row: held.row, Words: held.words, Said: said})
		return err == nil, err
	})
	if err != nil {
		return err
	}
	subject.Log.Info("SubmitPrompt", "the prompt revises the highlighted final response; no turn was minted", dlog.Context{"row": held.row.GetValue()})
	return nil
}
