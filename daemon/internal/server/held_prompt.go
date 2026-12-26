package server

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	learnv1 "zettel/proto/learn/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/chat"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/heldsubmit"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/prompthandler"
	"zettel/daemon/internal/promptorigin"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/replyquote"
	"zettel/daemon/internal/resolve/feed"
	"zettel/daemon/internal/revision"
	"zettel/daemon/internal/workspace"
)

const (
	opSubmitHeld = "daemon.server.submit_held"
	opStepIn     = "daemon.server.step_in"
)

// What a held prompt's card says when its reference can no longer be found.
const (
	lostReply       = "The message this replied to is no longer in the conversation. Send it again without the reply."
	lostWords       = "The response this highlighted can no longer be changed. Send it again without the highlight."
	lostCard        = "The card this asked about is no longer in the conversation. Send it again without the question about it."
	lostChatAnswer  = "The answer this asked about is no longer in the chat. Send it again."
	lostUnnamedCard = "This asked about a card, and which one was not kept with it. Ask it about the card again."
)

// SubmitHeld submits a prompt the daemon did not take when it was sent
// (heldsubmit.Submitter): SubmitPrompt's body for a prompt of this editor's,
// with the reference the prompt was held with in place of what stands now.
//
// THE EARLIER TRY IS ASKED FOR FIRST. A prompt already accepted is a duplicate
// whatever has become of its reference since, and one whose first try still
// runs is that try's.
//
// WHAT STANDS NOW IS LEFT ALONE. The question, the highlight and the selection
// belong to the prompt the person sends next. The one this prompt was sent with
// ends as a direct send ends it, when it still stands.
func (s *server) SubmitHeld(ctx context.Context, p heldsubmit.Prompt) (_ heldsubmit.Answer, failed error) {
	var none heldsubmit.Answer
	ctx = prompthandler.WithHeldRedrive(ctx)
	subject, refused, err := s.resolveRef(ctx, opSubmitHeld, p.Workspace.Ref())
	switch {
	case err != nil:
		return none, err
	case refused != nil && (refused.Arm == workspace.ArmTransferringAway || refused.Arm == workspace.ArmNotYetAdopted):
		return none, fmt.Errorf("%w: %s", bounce.ErrMovedAway, refused.Reason)
	case refused != nil:
		return none, fmt.Errorf("server: the held prompt's workspace was refused (%s): %s", refused.Arm, refused.Reason)
	}
	ws := subject.Record.ID
	// A RELEASE THAT MEETS THE SEND leaves this feed nothing to read, so what
	// failed to read is the successor's to look for, never a lost reference.
	defer func() {
		var lost *heldsubmit.LostReferenceError
		if (errors.As(failed, &lost) || errors.Is(failed, heldsubmit.ErrReferenceUnread)) && s.isReleased(ws) {
			failed = fmt.Errorf("%w: %v", bounce.ErrMovedAway, failed)
		}
	}()
	if err := s.deps.Prompts.EarlierTry(ctx, ws, p.Key); err != nil {
		return none, err
	}
	if subject.Record.IsThread() {
		return s.submitHeldThreadQuestion(ctx, subject, p)
	}
	if question := p.Reference.GetQuestion(); question != nil {
		return s.submitHeldQuestion(ctx, subject, p, question.GetRow())
	}
	// AN ENTRY THAT NAMES NO QUESTION MAY STILL HAVE BEEN ONE: an entry written
	// before entries named their reference says nothing, and the editor's word
	// for what stood can be older than the daemon's. The first try recorded that
	// it was a question (workspace.Verbs.BeginCardQuestion), and such a prompt is
	// never delivered to the asker, whatever its entry says it refers to.
	asked, err := s.deps.Verbs.CardQuestionBegun(ctx, ws, p.Key)
	if err != nil {
		return none, err
	}
	if asked {
		return none, &heldsubmit.LostReferenceError{Detail: lostUnnamedCard, Cause: errors.New("the first try began to hand over a question, and the entry does not name its card")}
	}
	switch ref := p.Reference.GetReference().(type) {
	case *zettelv1.HostWorkspaceNextPromptReference_ResponseWords:
		return s.submitHeldRevision(ctx, subject, p, responseHighlight{row: ref.ResponseWords.GetRow(), words: ref.ResponseWords.GetWords()})
	case *zettelv1.HostWorkspaceNextPromptReference_Reply:
		return s.submitHeldReply(ctx, subject, p, ref.Reply.GetRow())
	case *zettelv1.HostWorkspaceNextPromptReference_ChatNode:
		return none, fmt.Errorf("server: a held prompt to %s, which is no chat thread, names a chat's answer", ws)
	}
	return s.submitHeldSaid(ctx, subject, p, p.Said)
}

// submitHeldSaid submits SAID, P's words with what they refer to, to SUBJECT
// itself.
func (s *server) submitHeldSaid(ctx context.Context, subject resolved, p heldsubmit.Prompt, said *conversationv1.UserSaid) (heldsubmit.Answer, error) {
	// A DISABLED WORKSPACE REFUSES A PROMPT BEFORE ITS KEY IS CLAIMED
	// (prompthandler.Handler.Submit), so each of the entry's retries would step
	// in again. It is refused here first, and steps in once it is taken.
	if p.Workspace.Disabled() {
		return heldsubmit.Answer{}, fmt.Errorf("submit the held prompt to %q: %w", subject.Record.ID, promptqueue.ErrWorkspaceDisabled)
	}
	if promptorigin.UserSent(p.Origin) {
		tookBack, err := s.personStepsIn(ctx, subject, p.Key)
		if tookBack {
			defer s.drawTakenBack(ctx)
		}
		if err != nil {
			return heldsubmit.Answer{}, err
		}
	}
	outcome, err := s.deps.Prompts.Submit(ctx, subject.Record.ID, said, p.Key, p.Origin, nil, p.Delivery, nil)
	return heldsubmit.Answer{Outcome: outcome}, err
}

// personStepsIn records that the person's prompt, sent under KEY, takes SUBJECT
// up again. IT TAKES A ONE-SHOT BACK, before the prompt reaches the agent, so it
// no longer finishes unattended, and WITHDRAWS A STANDING FINISH, so the
// workspace is never finished under them.
//
// ONE SEND STEPS IN ONCE. Every prompt SUBJECT takes claims its key right after
// stepping in, a command the daemon answers included
// (prompthandler.Handler.Submit); a disabled SUBJECT takes none, so a held prompt
// to one never comes here (submitHeldSaid). A question handed to another workspace,
// which claims its key without stepping in, never comes back here either
// (workspace.Verbs.BeginCardQuestion). So a send whose key is claimed has
// stepped in, and a later try changes nothing: a finish or a one-shot the person
// asked for since is newer than the prompt. A revision claims its key without
// stepping in too (handRevision), and a later try whose entry names the
// highlighted words is a revision again.
//
// It answers whether it took a one-shot back, a failure to withdraw a finish
// after it included: the caller then draws it (drawTakenBack).
func (s *server) personStepsIn(ctx context.Context, subject resolved, key string) (tookBack bool, err error) {
	ws := subject.Record.ID
	tried, err := s.deps.DB.SubmissionClaimed(ctx, ws, key)
	if err != nil {
		subject.Log.Error(opStepIn, "could not read whether the person's prompt was tried before; it was not submitted", dlog.WithCause(dlog.Context{"idempotency_key": key}, err))
		return false, fmt.Errorf("read whether the prompt sent to %s under %q was tried before: %w", ws, key, err)
	}
	if tried {
		return false, nil
	}
	tookBack, err = s.deps.Verbs.TakeBackOneShot(ctx, ws, workspace.TakenBackByUserPrompt, key)
	if err != nil {
		return tookBack, err
	}
	_, err = s.deps.Verbs.WithdrawFinishRequest(ctx, ws, workspace.WithdrawnByUserPrompt)
	return tookBack, err
}

// drawTakenBack publishes the roster for a one-shot the person's prompt took
// back, so its row stops drawing the mark. IT RUNS ONCE THE PROMPT WAS HANDED
// ON, however that ended: the publish reads every workspace, and the prompt's
// row would wait on it (workspace.Verbs.TakeBackOneShot). The mark is cleared
// already, so a caller that went away since does not stop the publish. A
// publish that fails is recorded where it reads.
func (s *server) drawTakenBack(ctx context.Context) {
	_ = s.deps.Verbs.RepublishRoster(context.WithoutCancel(ctx), "one_shot_taken_back")
}

// submitHeldReply submits P quoting the bubble ROW.
func (s *server) submitHeldReply(ctx context.Context, subject resolved, p heldsubmit.Prompt, row *frontendv1.FeedId) (heldsubmit.Answer, error) {
	ws := subject.Record.ID
	quoted, err := heldText(ctx, s, ws, row, lostReply, func() (feed.RowText, bool) { return s.deps.Feed.BubbleText(ws, row) })
	if err != nil {
		return heldsubmit.Answer{}, err
	}
	said, err := s.quoteBubble(ctx, ws, p.Said, quoted, row)
	if err != nil {
		return heldsubmit.Answer{}, err
	}
	answer, err := s.submitHeldSaid(ctx, subject, p, said)
	if err != nil {
		return answer, err
	}
	s.endSelection(subject.Log, ws, row, returnToTail(), "held_prompt_sent")
	return answer, nil
}

// submitHeldRevision asks for the revision P's highlighted words name.
func (s *server) submitHeldRevision(ctx context.Context, subject resolved, p heldsubmit.Prompt, held responseHighlight) (heldsubmit.Answer, error) {
	ws := subject.Record.ID
	if _, err := heldText(ctx, s, ws, held.row, lostWords, func() (feed.RevisableResponse, bool) {
		return s.deps.Feed.RevisableFinalResponse(ws, held.row)
	}); err != nil {
		return heldsubmit.Answer{}, err
	}
	err := s.handRevision(ctx, subject, held, p.Key, p.Said)
	if errors.Is(err, revision.ErrNotRevisable) {
		return heldsubmit.Answer{}, &heldsubmit.LostReferenceError{Detail: lostWords, Cause: err}
	}
	if err != nil {
		return heldsubmit.Answer{}, err
	}
	s.takeResponseHighlightIf(ws, func(now responseHighlight) bool {
		return now.row.GetValue() == held.row.GetValue() && now.words == held.words
	})
	return heldsubmit.Answer{Revised: true}, nil
}

// submitHeldQuestion submits P, the question about the card ROW: to SUBJECT
// itself when it answers its own questions, and otherwise to the workspace
// answering the card's. A question whose first try began to hand it over goes on
// that way, even in a workspace that has come to answer its own since: the first
// try may have delivered it.
//
// HANDING IT TO ANOTHER WORKSPACE RUNS ON ITS OWN, since it may create that
// workspace, which takes minutes, and the caller goes through every
// workspace's entries one after another. The caller is told the submission is
// running and looks again when it ends: at an accepted key, or at the failure
// kept for it.
func (s *server) submitHeldQuestion(ctx context.Context, subject resolved, p heldsubmit.Prompt, row *frontendv1.FeedId) (heldsubmit.Answer, error) {
	var none heldsubmit.Answer
	ws := subject.Record.ID
	card, err := heldText(ctx, s, ws, row, lostCard, func() (feed.CardText, bool) { return s.deps.Feed.CardText(ws, row) })
	if err != nil {
		return none, err
	}
	direct, err := s.questionStaysHere(ctx, subject)
	if err != nil {
		return none, err
	}
	if direct {
		begun, err := s.deps.Verbs.CardQuestionBegun(ctx, ws, p.Key)
		if err != nil {
			return none, err
		}
		direct = !begun
	}
	taken := func() {
		if s.questions.takeOnly(ws, row) {
			s.questionTaken(subject.Log, ws)
		}
	}
	if direct {
		answer, err := s.submitHeldSaid(ctx, subject, p, s.ownQuestionSaid(subject, row, card, p.Said))
		if err == nil {
			taken()
		}
		return answer, err
	}
	life, cancel := s.backgroundContext(ctx)
	return none, s.heldQuestions.hand(ws, p.Key, func() error {
		defer cancel()
		handed, err := s.handQuestion(life, subject, row, card, p.Key, p.Said)
		switch {
		case errors.Is(err, prompthandler.ErrDuplicateSubmission):
			return nil
		case err != nil:
			return &heldsubmit.HandOffFailedError{Cause: err}
		case handed.Refused != nil:
			return &heldsubmit.NotTakenError{Reason: handed.Refused.String()}
		}
		taken()
		return nil
	}, cancel)
}

// submitHeldThreadQuestion submits P, a chat thread's question, asked of the
// answer it was sent about.
func (s *server) submitHeldThreadQuestion(ctx context.Context, subject resolved, p heldsubmit.Prompt) (heldsubmit.Answer, error) {
	var none heldsubmit.Answer
	asked := p.Reference.GetChatNode()
	if ref := p.Reference.GetReference(); ref != nil && asked == nil && p.Reference.GetNone() == nil {
		return none, fmt.Errorf("server: a held question of the chat thread %s names a workspace feed's row", subject.Record.ID)
	}
	from, err := s.deps.Chat.AskFrom(ctx, subject.Record.ID, chat.NodeID(asked.GetNode().GetId()), asked.GetQuote())
	if errors.Is(err, chat.ErrUnknownNode) {
		return none, &heldsubmit.LostReferenceError{Detail: lostChatAnswer, Cause: err}
	}
	if errors.Is(err, chat.ErrAwaitingFirstAnswer) {
		return none, fmt.Errorf("%w: %w", heldsubmit.ErrAwaitingFirstAnswer, err)
	}
	if err != nil {
		return none, err
	}
	outcome, err := s.askThread(ctx, subject, p.Said, p.Key, p.Origin, from)
	if err != nil {
		return none, err
	}
	s.threadAsked(ctx, subject, from)
	return heldsubmit.Answer{Outcome: outcome}, nil
}

// askThread submits SAID as SUBJECT's question asked FROM an answer or the
// thread's start, quoting the words it is about.
func (s *server) askThread(ctx context.Context, subject resolved, said *conversationv1.UserSaid, key string, origin conversationv1.PromptOrigin, from *learnv1.NodeParent) (prompthandler.Outcome, error) {
	if words := from.GetNode().GetQuote().GetText(); words != "" {
		said = replyquote.Highlighted(said, words)
	}
	return s.deps.Prompts.SubmitThreadQuestion(ctx, subject.Record.ID, said, key, origin, &promptstate.ThreadAsk{Parent: from})
}

// heldText reads the text of ROW, which a held prompt refers to, loading the
// conversation back to it when the feed does not hold it. A row the
// conversation does not hold is a lost reference, told to the person as DETAIL.
// A conversation that cannot be read is heldsubmit.ErrReferenceUnread, never a
// lost reference.
func heldText[T any](ctx context.Context, s *server, ws ids.WorkspaceID, row *frontendv1.FeedId, detail string, read func() (T, bool)) (T, error) {
	if text, ok := read(); ok {
		return text, nil
	}
	var none T
	err := s.deps.Feed.FindRow(ctx, ws, row)
	switch {
	case errors.Is(err, feed.ErrTargetNotFound):
		return none, &heldsubmit.LostReferenceError{Detail: detail, Cause: err}
	case err != nil:
		return none, fmt.Errorf("%w: %w", heldsubmit.ErrReferenceUnread, err)
	}
	text, ok := read()
	if !ok {
		return none, &heldsubmit.LostReferenceError{Detail: detail, Cause: fmt.Errorf("the row %q is in the conversation and no longer reads as what the prompt referred to", row.GetValue())}
	}
	return text, nil
}

// heldQuestions are the hand-offs of held questions this daemon runs.
type heldQuestions struct {
	mu sync.Mutex
	// running holds the channel that closes when a hand-off ends.
	running map[heldQuestion]chan struct{}
	// failed keeps why a hand-off ended without its question being taken,
	// until the next look at it. So a failure is told once, and the question
	// is handed over again only at a look after that, which the ingress spaces
	// out (heldsubmit.HandOffFailedError).
	failed map[heldQuestion]error
}

// heldQuestion names one held question: the asker and the send's key.
type heldQuestion struct {
	ws  ids.WorkspaceID
	key string
}

func newHeldQuestions() *heldQuestions {
	return &heldQuestions{running: map[heldQuestion]chan struct{}{}, failed: map[heldQuestion]error{}}
}

// hand starts HANDOVER for the question WS's person sent under KEY and answers
// that it runs (prompthandler.InFlightError). It starts nothing, and calls
// UNUSED, when one already runs or when the last one's failure is still to be
// told.
func (q *heldQuestions) hand(ws ids.WorkspaceID, key string, handover func() error, unused func()) error {
	k := heldQuestion{ws: ws, key: key}
	q.mu.Lock()
	defer q.mu.Unlock()
	if err, ok := q.failed[k]; ok {
		delete(q.failed, k)
		unused()
		return err
	}
	if done, ok := q.running[k]; ok {
		unused()
		return &prompthandler.InFlightError{Done: done}
	}
	done := make(chan struct{})
	q.running[k] = done
	inflight.ForWorkspace(string(ws)).Go(func() {
		err := handover()
		q.mu.Lock()
		delete(q.running, k)
		if err != nil {
			q.failed[k] = err
		}
		q.mu.Unlock()
		close(done)
	})
	return &prompthandler.InFlightError{Done: done}
}

// threadAsked tells the chat service a question asked FROM was submitted, which
// ends the highlight it quoted and reads the thread's view again for the
// question now in flight. The chat service logged a failure where it happened;
// the question is submitted either way, and the next edge reads the view again.
func (s *server) threadAsked(ctx context.Context, subject resolved, from *learnv1.NodeParent) {
	if err := s.deps.Chat.Asked(ctx, subject.Record.ID, from); err != nil && !errors.Is(err, context.Canceled) {
		subject.Log.Debug("SubmitPrompt", "the thread's view was not read again after the submission", dlog.Context{"cause": err.Error()})
	}
}
