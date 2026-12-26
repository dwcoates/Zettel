package server

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"connectrpc.com/connect"

	"zettel/daemon/internal/promptapi"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/viewapi"
	"zettel/daemon/internal/workspaceapi"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/publish"
	"zettel/daemon/internal/replyquote"
)

const opResponseQuestion = "daemon.server.response_question"

// A QUESTION ABOUT A CARD of the feed (a final response's first, every card's
// since 2026-11-09). The daemon is the only holder of each workspace's question (endpoint_ask_about_response.proto): the webapp's
// question-mark control toggles it (AskAboutResponse), the root feed's watch
// draws it (frontend.v1.FeedResponseQuestion), Emacs edits its composer on
// each transition (HostWorkspaceResponseQuestion), and the prompt the user
// sends while it stands is taken by it: handed, quoting the card, to an
// ephemeral intake workspace created for it in the home repository, or to the
// workspace already addressing that card's questions (submitQuestion). A
// workspace that is the merge queue lead or holds its queue's bypass mode
// answers its own questions: the prompt goes to it directly
// (questionStaysHere).

// responseQuestions is every workspace's held question: the asked card's
// row, ABSENT for none.
type responseQuestions struct {
	mu   sync.Mutex
	held map[ids.WorkspaceID]*frontendv1.FeedId
	// next is told every change, under mu.
	next *nextPrompts
}

// set holds ROW as WS's question, none for nil. The caller holds q.mu.
func (q *responseQuestions) set(ws ids.WorkspaceID, row *frontendv1.FeedId) {
	if row == nil {
		delete(q.held, ws)
	} else {
		q.held[ws] = row
	}
	q.next.change(ws, func(p *nextPromptParts) { p.question = row })
}

// questionToggle is which transition a toggle made.
type questionToggle int

const (
	// questionAsked: none stood, and one about the row stands now.
	questionAsked questionToggle = iota
	// questionMoved: one about another row stood, and it moved to the row.
	questionMoved
	// questionWithdrawn: one about the row stood, and none stands now.
	questionWithdrawn
)

// toggle applies a click on ROW to WS's question: the asked row withdraws it,
// any other row asks about that one. Answers the transition made.
func (q *responseQuestions) toggle(ws ids.WorkspaceID, row *frontendv1.FeedId) questionToggle {
	q.mu.Lock()
	defer q.mu.Unlock()
	held, ok := q.held[ws]
	switch {
	case ok && held.GetValue() == row.GetValue():
		q.set(ws, nil)
		return questionWithdrawn
	case ok:
		q.set(ws, row)
		return questionMoved
	default:
		q.set(ws, row)
		return questionAsked
	}
}

// take answers WS's question and ends it, false when none stands.
func (q *responseQuestions) take(ws ids.WorkspaceID) (*frontendv1.FeedId, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	held, ok := q.held[ws]
	if ok {
		q.set(ws, nil)
	}
	return held, ok
}

// takeOnly ends WS's question if it is about ROW, reporting whether it was.
func (q *responseQuestions) takeOnly(ws ids.WorkspaceID, row *frontendv1.FeedId) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	held, ok := q.held[ws]
	if !ok || held.GetValue() != row.GetValue() {
		return false
	}
	q.set(ws, nil)
	return true
}

// AskAboutResponse toggles the workspace's question about one card.
// See endpoint_ask_about_response.proto.
func (s *server) AskAboutResponse(
	ctx context.Context,
	req *connect.Request[zettelv1.AskAboutResponseRequest],
) (*connect.Response[zettelv1.AskAboutResponseResponse], error) {
	const rpc = "AskAboutResponse"
	if err := validateAskAboutResponseRequest(req.Msg); err != nil {
		return nil, err
	}
	resp := &zettelv1.AskAboutResponseResponse{}
	subject, cerr, done := s.subjectFor(ctx, rpc, req.Msg.GetWorkspace(), resp)
	if done {
		return answer(resp, cerr)
	}
	ws := subject.Record.ID
	row := req.Msg.GetRow()
	if _, ok := s.deps.Feed.CardText(ws, row); !ok && !s.isReleased(ws) {
		return answer(resp, s.refuse(subject.Log, rpc, resp, refusal{
			Arm:    "not_a_card",
			Reason: fmt.Sprintf("the row %q is no card on any of this workspace's feeds", row.GetValue()),
		}))
	}
	change := s.questions.toggle(ws, row)
	if s.lateChange(opResponseQuestion, ws) {
		// The release already took what stood; what this toggle left goes too,
		// and the question is the successor's to ask.
		s.questions.take(ws)
		return answer(resp, s.refuse(subject.Log, rpc, resp, s.transferringAway(ws)))
	}
	success := &zettelv1.AskAboutResponseSuccess{}
	switch change {
	case questionAsked, questionMoved:
		success.State = &zettelv1.AskAboutResponseSuccess_Asking{Asking: &zettelv1.AskAboutResponseAsking{Row: row}}
		s.publishQuestion(ws, row)
	case questionWithdrawn:
		success.State = &zettelv1.AskAboutResponseSuccess_Withdrawn{Withdrawn: &zettelv1.AskAboutResponseWithdrawn{}}
		s.publishQuestion(ws, nil)
	}
	s.questionChanged(subject.Log, ws, hostQuestionChangeOf(change))
	subject.Log.Info(opResponseQuestion, "the question about a card was toggled", dlog.Context{
		"row": row.GetValue(), "change": hostQuestionChangeName(hostQuestionChangeOf(change)),
	})
	resp.Result = &zettelv1.AskAboutResponseResponse_Success{Success: success}
	return connect.NewResponse(resp), nil
}

// validateAskAboutResponseRequest requires the workspace and the row.
func validateAskAboutResponseRequest(req *zettelv1.AskAboutResponseRequest) *connect.Error {
	if err := validateWorkspaceRef("workspace", req.GetWorkspace()); err != nil {
		return err
	}
	return validateFeedID("row", req.GetRow())
}

// hostQuestionChange is one HostWorkspaceResponseQuestion arm.
type hostQuestionChange int

const (
	hostQuestionAsked hostQuestionChange = iota
	hostQuestionMoved
	hostQuestionWithdrawn
	hostQuestionTaken
)

// hostQuestionChangeOf is the host arm a toggle's transition pushes.
func hostQuestionChangeOf(t questionToggle) hostQuestionChange {
	switch t {
	case questionAsked:
		return hostQuestionAsked
	case questionMoved:
		return hostQuestionMoved
	case questionWithdrawn:
		return hostQuestionWithdrawn
	}
	panic(fmt.Sprintf("hostQuestionChangeOf: questionToggle %d is no transition", t))
}

// hostQuestionChangeName is CHANGE's arm name, for the log.
func hostQuestionChangeName(change hostQuestionChange) string {
	return [...]string{"asked", "moved", "withdrawn", "taken"}[change]
}

// hostQuestionPush is CHANGE as the host watch's push.
func hostQuestionPush(change hostQuestionChange) *zettelv1.HostWorkspaceResponseQuestion {
	push := &zettelv1.HostWorkspaceResponseQuestion{}
	switch change {
	case hostQuestionAsked:
		push.Change = &zettelv1.HostWorkspaceResponseQuestion_Asked{Asked: &zettelv1.HostWorkspaceResponseQuestionAsked{}}
	case hostQuestionMoved:
		push.Change = &zettelv1.HostWorkspaceResponseQuestion_Moved{Moved: &zettelv1.HostWorkspaceResponseQuestionMoved{}}
	case hostQuestionWithdrawn:
		push.Change = &zettelv1.HostWorkspaceResponseQuestion_Withdrawn{Withdrawn: &zettelv1.HostWorkspaceResponseQuestionWithdrawn{}}
	case hostQuestionTaken:
		push.Change = &zettelv1.HostWorkspaceResponseQuestion_Taken{Taken: &zettelv1.HostWorkspaceResponseQuestionTaken{}}
	}
	return push
}

// questionChanged pushes CHANGE onto the workspace's host EVENT stream, never
// a topic: each arm asks Emacs for an edit of the composer made now, which a
// reconnect must not repeat.
func (s *server) questionChanged(log dlog.Logger, ws ids.WorkspaceID, change hostQuestionChange) {
	log.Debug(opResponseQuestion, "told the host how the question changed", dlog.Context{"change": hostQuestionChangeName(change)})
	s.hostEventStream(ws).Emit(&zettelv1.WatchHostWorkspaceResponse{
		Push: &zettelv1.WatchHostWorkspaceResponse_ResponseQuestion{ResponseQuestion: hostQuestionPush(change)},
	})
}

// feedQuestion is the root feed's FeedResponseQuestion for ROW, none for nil.
func feedQuestion(row *frontendv1.FeedId) *frontendv1.FeedResponseQuestion {
	if row == nil {
		return &frontendv1.FeedResponseQuestion{State: &frontendv1.FeedResponseQuestion_None{None: &frontendv1.FeedResponseQuestionNone{}}}
	}
	return &frontendv1.FeedResponseQuestion{State: &frontendv1.FeedResponseQuestion_Asking{Asking: &frontendv1.FeedResponseQuestionAsking{Row: row}}}
}

// publishQuestion publishes WS's question, about ROW or none for nil, on its
// root feed's watch.
func (s *server) publishQuestion(ws ids.WorkspaceID, row *frontendv1.FeedId) {
	s.responseQuestionTopic(ws).Publish(feedQuestion(row))
}

// responseQuestionTopic answers a workspace's response-question topic,
// creating it on first use. It replays its latest value, so a root feed watch
// accepted while a question stands draws it at once.
func (s *server) responseQuestionTopic(ws ids.WorkspaceID) *publish.Topic[*frontendv1.FeedResponseQuestion] {
	return perWorkspace(s, s.responseQuestionTopics, ws)
}

// submitQuestion is SubmitPrompt's body for a user prompt sent while a
// question about ROW stood: the question has been taken, so it ends here
// whatever happens, and the prompt, quoting the card, is handed to the
// workspace already addressing the card's questions, or to an ephemeral intake
// workspace created for it in the home repository
// (workspace.Verbs.AskAboutCard). No turn is minted in this workspace.
func (s *server) submitQuestion(
	ctx context.Context,
	subject resolved,
	req *zettelv1.SubmitPromptRequest,
	resp *zettelv1.SubmitPromptResponse,
	row *frontendv1.FeedId,
) (*connect.Response[zettelv1.SubmitPromptResponse], error) {
	const rpc = "SubmitPrompt"
	ws := subject.Record.ID
	s.questionTaken(subject.Log, ws)
	card, ok := s.deps.Feed.CardText(ws, row)
	if !ok {
		if cerr, late := s.submitOvertaken(subject, resp); late {
			return answer(resp, cerr)
		}
		// THE ASKED CARD IS GONE (a rollback took it): the prompt is
		// refused rather than asked unquoted, which would answer a question
		// about nothing the person can see.
		return answer(resp, s.refuse(subject.Log, rpc, resp, submitRefusal(s.fill(refusal{
			Arm:      "reference_response_unresolvable",
			Reason:   fmt.Sprintf("the asked row %q is no longer a card on any of this workspace's feeds", row.GetValue()),
			NotFound: true,
		}))))
	}
	handed, err := s.handQuestionDetached(ctx, subject, row, card, req.GetIdempotencyKey(), req.GetSaid())
	if err != nil {
		return s.handOffFailed(subject, resp, err)
	}
	if handed.Refused != nil {
		// THE ADDRESSEE'S REFUSAL IS THE ASKER'S: the question was for it, so
		// the composer keeps the text exactly as that refusal says.
		resp.Result = &zettelv1.SubmitPromptResponse_Error{Error: handed.Refused}
		return connect.NewResponse(resp), nil
	}
	resp.Result = &zettelv1.SubmitPromptResponse_Success{Success: &zettelv1.SubmitPromptSuccess{
		Outcome: &zettelv1.SubmitPromptSuccess_QuestionSent{QuestionSent: &zettelv1.SubmitPromptQuestionSent{Row: row, Recipient: handed.Recipient.Name}},
	}}
	return connect.NewResponse(resp), nil
}

// handQuestionDetached is handQuestion for a caller that may hang up: the
// hand-off runs on its own, and the caller is answered when it ends or when the
// caller leaves, whichever is first.
//
// THE HAND-OFF OUTLIVES THE CALL AND ENDS WITH THE DAEMON. The editor hangs up
// after 10s, which used to cancel a slow create and undo it. A stand-down that
// ends the daemon ends the hand-off. An asker moved to another daemon meanwhile
// is covered by what the hand-off records (workspace.Verbs.AskAboutCard), never
// by this wait: the intake's insert is refused a second time for one request, so
// of two daemons trying one send only one makes a workspace. The caller is not
// kept once it has left, so a request nobody waits for never holds up the
// daemon's exit.
func (s *server) handQuestionDetached(ctx context.Context, subject resolved, row *frontendv1.FeedId, card viewapi.CardText, key string, said *conversationv1.UserSaid) (workspaceapi.CardQuestionAnswer, error) {
	var (
		handed workspaceapi.CardQuestionAnswer
		err    error
	)
	life, cancel := s.backgroundContext(ctx)
	ended := make(chan struct{})
	inflight.ForWorkspace(string(subject.Record.ID)).Go(func() {
		defer close(ended)
		defer cancel()
		handed, err = s.handQuestion(life, subject, row, card, key, said)
	})
	select {
	case <-ended:
		return handed, err
	case <-ctx.Done():
		return workspaceapi.CardQuestionAnswer{}, fmt.Errorf("the caller left while the question of %s was handed over: %w", subject.Record.ID, ctx.Err())
	}
}

// handQuestion hands the question SUBJECT's person asked about ROW, which reads
// as CARD, in the words SAID, to the workspace answering that card's questions,
// under the send's KEY. CTX is the daemon's own (backgroundContext), never a
// request's.
func (s *server) handQuestion(ctx context.Context, subject resolved, row *frontendv1.FeedId, card viewapi.CardText, key string, said *conversationv1.UserSaid) (workspaceapi.CardQuestionAnswer, error) {
	ws := subject.Record.ID
	question := questionPrompt(card, s.saidText(subject.Log, "said", said))
	// THE PROMPT IS RECORDED A QUESTION BEFORE ITS KEY IS CLAIMED, so no later
	// try of it is taken for a prompt that was submitted to the asker.
	if err := s.deps.Verbs.BeginCardQuestion(ctx, ws, key); err != nil {
		return workspaceapi.CardQuestionAnswer{}, err
	}
	var handed workspaceapi.CardQuestionAnswer
	// THE KEY IS THE ASKER'S CLAIM for the whole hand-off, as an ordinary
	// prompt's is for its delivery, so another try of this send waits for this
	// one and is then a duplicate, never a prompt to the asker.
	err := s.deps.Prompts.HandOff(ctx, ws, key, func() (bool, error) {
		answer, err := s.deps.Verbs.AskAboutCard(ctx, workspacestate.IntakeCard{Asker: ws, Row: row.GetValue()}, key, question, s.cardQuestionSend(subject, key, question))
		handed = answer
		return err == nil && answer.Refused == nil, err
	})
	if err != nil || handed.Refused != nil {
		return handed, err
	}
	subject.Log.Info(opResponseQuestion, "the prompt asks about a card; handed it to the workspace addressing the card", dlog.Context{
		"row": row.GetValue(), "card": card.Arm, "recipient": string(handed.Recipient.ID), "recipient_name": handed.Recipient.Name,
	})
	return handed, nil
}

// questionStaysHere reports whether a question asked in SUBJECT is answered
// by SUBJECT itself, never by an intake workspace or any other: a standing
// lead and the holder of its repository's queue bypass mode are standing
// workspaces that act on their own repository directly, so the question
// reaches the one the person is looking at.
func (s *server) questionStaysHere(ctx context.Context, subject resolved) (bool, error) {
	record, err := s.wholeRow(ctx, subject)
	if err != nil {
		subject.Log.Error(opResponseQuestion, "could not read the workspace's row to route its question", dlog.WithCause(dlog.Context{dlog.KeyWorkspaceID: string(subject.Record.ID)}, err))
		return false, fmt.Errorf("route a question of %s: %w", subject.Record.ID, err)
	}
	if record.LeadsMergeQueue() {
		return true, nil
	}
	standing, err := s.deps.DB.QueueBypass(ctx, subject.Record.ID)
	if err != nil {
		subject.Log.Error(opResponseQuestion, "could not read the workspace's queue bypass standing to route its question", dlog.WithCause(dlog.Context{dlog.KeyWorkspaceID: string(subject.Record.ID)}, err))
		return false, fmt.Errorf("route a question of %s: read its queue bypass standing: %w", subject.Record.ID, err)
	}
	return standing.Holds, nil
}

// directQuestionSaid ends SUBJECT's question about ROW and answers the prompt
// SubmitPrompt delivers to SUBJECT itself in place of the person's words: the
// same quoted question an intake workspace would have been handed
// (questionPrompt). A card gone since it was asked is refused as
// submitQuestion refuses it.
func (s *server) directQuestionSaid(subject resolved, req *zettelv1.SubmitPromptRequest, row *frontendv1.FeedId) (*conversationv1.UserSaid, *refusal) {
	ws := subject.Record.ID
	s.questionTaken(subject.Log, ws)
	card, ok := s.deps.Feed.CardText(ws, row)
	if !ok {
		r := submitRefusal(s.fill(refusal{
			Arm:      "reference_response_unresolvable",
			Reason:   fmt.Sprintf("the asked row %q is no longer a card on any of this workspace's feeds", row.GetValue()),
			NotFound: true,
		}))
		return nil, &r
	}
	return s.ownQuestionSaid(subject, row, card, req.GetSaid()), nil
}

// ownQuestionSaid is the question SAID about ROW, which reads as CARD, as it is
// delivered to SUBJECT itself.
func (s *server) ownQuestionSaid(subject resolved, row *frontendv1.FeedId, card viewapi.CardText, said *conversationv1.UserSaid) *conversationv1.UserSaid {
	subject.Log.Info(opResponseQuestion, "the prompt asks about a card of a workspace that answers its own questions; it is delivered to that workspace", dlog.Context{
		"row": row.GetValue(), "card": card.Arm,
	})
	return promptstate.SaidText(questionPrompt(card, s.saidText(subject.Log, "said", said)))
}

// questionTaken tells WS's page and its composer that a sent prompt took the
// question that stood.
func (s *server) questionTaken(log dlog.Logger, ws ids.WorkspaceID) {
	s.publishQuestion(ws, nil)
	s.questionChanged(log, ws, hostQuestionTaken)
}

// handOffFailed answers SubmitPrompt for a hand-off that ended in ERR: the
// send's key was already accepted, which is the duplicate it is for any
// submission, or the hand-off failed.
func (s *server) handOffFailed(subject resolved, resp *zettelv1.SubmitPromptResponse, err error) (*connect.Response[zettelv1.SubmitPromptResponse], error) {
	const rpc = "SubmitPrompt"
	if errors.Is(err, promptapi.ErrDuplicateSubmission) {
		return answer(resp, s.refuse(subject.Log, rpc, resp, submitRefusal(s.fill(refusal{
			Arm: "duplicate_submission", Reason: err.Error(),
		}))))
	}
	return nil, fail(subject.Log, rpc, err)
}

// cardQuestionSend sends QUESTION, asked under KEY, to the workspace already
// addressing its card, as an agent-sent prompt from the asker SUBJECT,
// through submitAgentSent, so the recipient meets exactly the refusals
// `workspace prompt` meets and both feeds draw the send. The person pressed
// `?`, so the send is the user's (as_user), and its key is derived from the
// asker's, so a resent submission is not delivered twice. It is a submission of
// its own, never the re-drive a held question's hand-off is.
func (s *server) cardQuestionSend(subject resolved, key, question string) workspaceapi.CardQuestionSend {
	return func(ctx context.Context, to workspacestate.Workspace) (*zettelv1.SubmitPromptError, error) {
		resp, err := s.submitAgentSent(promptapi.WithoutRedrive(ctx), agentSentPrompt(to.Ref(), subject.Record.Ref(), promptstate.SaidText(question), workspaceapi.CardQuestionKey(key), true))
		if err != nil {
			return nil, err
		}
		return resp.Msg.GetError(), nil
	}
}

// questionPrompt is the question handed to the intake workspace for a question about
// CARD, asked in WORDS: a response's and a prompt's markdown under their own
// preambles, and every other card's row as JSON under its kind's.
func questionPrompt(card viewapi.CardText, words string) string {
	switch card.Kind {
	case viewapi.CardResponse:
		return replyquote.QuestionText(card.Text, words)
	case viewapi.CardPrompt:
		return replyquote.PromptQuestionText(card.Text, words)
	case viewapi.CardRow:
		return replyquote.CardQuestionText(card.Arm, card.Text, words)
	}
	panic(fmt.Sprintf("questionPrompt: feed.CardKind %d is no card kind", card.Kind))
}
