package server

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/workspacestate"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	learnv1 "zettel/proto/learn/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/chat"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/heldsubmit"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/prompthandler"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/resolve/feed"
	"zettel/daemon/internal/revision"
	"zettel/daemon/internal/workspace"
)

// The references a held prompt of these tests is held with.
func heldReply(row string) *zettelv1.HostWorkspaceNextPromptReference {
	return nextPromptParts{selection: &frontendv1.FeedId{Value: row}}.reference()
}

func heldQuestionAbout(row string) *zettelv1.HostWorkspaceNextPromptReference {
	return nextPromptParts{question: &frontendv1.FeedId{Value: row}}.reference()
}

func heldWords(row, words string) *zettelv1.HostWorkspaceNextPromptReference {
	return nextPromptParts{highlight: &responseHighlight{row: &frontendv1.FeedId{Value: row}, words: words}}.reference()
}

// heldPrompt is the prompt submitRequest sends, held with REFERENCE.
func heldPrompt(h *harness, reference *zettelv1.HostWorkspaceNextPromptReference) heldsubmit.Prompt {
	req := submitRequest()
	return heldsubmit.Prompt{
		Workspace: h.DB.workspaces[testWorkspaceID], Key: req.GetIdempotencyKey(), Said: req.GetSaid(),
		Origin: req.GetOrigin(), Reference: reference,
	}
}

// submitHeld submits P once, waiting for a hand-off that runs on its own and
// answering what the next look at it answers.
func submitHeld(h *harness, p heldsubmit.Prompt) (heldsubmit.Answer, error) {
	answer, err := h.Server.SubmitHeld(context.Background(), p)
	var running *prompthandler.InFlightError
	if !errors.As(err, &running) {
		return answer, err
	}
	<-running.Done
	return h.Server.SubmitHeld(context.Background(), p)
}

func TestAHeldReplyIsDeliveredWithTheQuoteItWasSentWith(t *testing.T) {
	// Arrange: the person has selected another bubble since.
	h := newHarness(t)
	h.Feed.finals = feedIDs("row-1", "row-2")
	h.Prompts.outcome = prompthandler.Outcome{Turn: "turn-1"}
	clickRow(t, h, "row-2")

	// Act
	answer, err := submitHeld(h, heldPrompt(h, heldReply("row-1")))

	// Assert
	if err != nil || answer.Outcome.Turn != "turn-1" {
		t.Fatalf("SubmitHeld = (%+v, %v), want turn-1", answer, err)
	}
	if quoted, words := quotedText(h.Prompts.lastSaid), promptText(h.Prompts.lastSaid); !strings.Contains(quoted, "text of row-1") || words != "hello" {
		t.Fatalf("delivered %q quoting %q, want hello quoting row-1", words, quoted)
	}
	if h.Prompts.lastKey != "k1" {
		t.Fatalf("submitted under %q, want the first try's key", h.Prompts.lastKey)
	}
	if got := nextReference(t, h); got != "reply:row-2" {
		t.Fatalf("the next prompt refers to %q, want the selection made since kept", got)
	}
}

func TestAHeldReplyEndsTheSelectionItWasSentWith(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.Feed.finals = feedIDs("row-1")
	clickRow(t, h, "row-1")

	// Act
	_, err := submitHeld(h, heldPrompt(h, heldReply("row-1")))

	// Assert
	if err != nil {
		t.Fatalf("SubmitHeld: %v", err)
	}
	if got := nextReference(t, h); got != "none" {
		t.Fatalf("the next prompt refers to %q, want nothing", got)
	}
}

func TestAHeldPromptWithoutAReferenceIsDeliveredAsItWasWritten(t *testing.T) {
	// Arrange: a selection, a highlight and a question stand now, and none did
	// when the prompt was sent.
	h := newHarness(t)
	withAskable(h)
	withRevisable(h)
	h.Feed.finals = feedIDs("row-1")
	clickRow(t, h, "row-1")
	highlight(t, h, "row-1", "entropy")
	ask(t, h, "row-1")

	// Act
	_, err := submitHeld(h, heldPrompt(h, nil))

	// Assert
	if err != nil {
		t.Fatalf("SubmitHeld: %v", err)
	}
	if got := promptText(h.Prompts.lastSaid); got != "hello" {
		t.Fatalf("delivered %q, want hello alone", got)
	}
	if len(h.Verbs.intakeQuestions) != 0 || len(h.Revisions.asks) != 0 {
		t.Fatalf("questions = %v, revisions = %v; want none", h.Verbs.intakeQuestions, h.Revisions.asks)
	}
	if got := nextReference(t, h); got != "question:row-1" {
		t.Fatalf("the next prompt refers to %q, want the question kept", got)
	}
}

func TestAHeldRevisionRevisesTheWordsItWasSentWith(t *testing.T) {
	tests := []struct {
		name, now, wantNext string
	}{
		{name: "still highlighted, which it takes", now: "entropy", wantNext: "none"},
		{name: "with other words highlighted since, which stay", now: "answer", wantNext: "words:row-1:answer"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			withRevisable(h)
			highlight(t, h, "row-1", tc.now)

			// Act
			answer, err := submitHeld(h, heldPrompt(h, heldWords("row-1", "entropy")))

			// Assert
			if err != nil || !answer.Revised {
				t.Fatalf("SubmitHeld = (%+v, %v), want a revision", answer, err)
			}
			if asks := h.Revisions.asks; len(asks) != 1 || asks[0].Words != "entropy" || promptText(asks[0].Said) != "hello" {
				t.Fatalf("revisions asked = %+v, want entropy's", asks)
			}
			if h.Prompts.submits != 0 {
				t.Fatalf("%d prompts delivered beside the revision, want none", h.Prompts.submits)
			}
			if got := nextReference(t, h); got != tc.wantNext {
				t.Fatalf("the next prompt refers to %q, want %q", got, tc.wantNext)
			}
		})
	}
}

func TestAHeldQuestionIsHandedToTheCardsWorkspaceOnItsOwn(t *testing.T) {
	// Arrange
	h := newHarness(t)
	withAskable(h)
	withQuestionIntake(h)
	ask(t, h, "row-1")
	p := heldPrompt(h, heldQuestionAbout("row-1"))

	// Act: the caller is told it runs, and at its end that it is accepted.
	_, first := h.Server.SubmitHeld(context.Background(), p)
	var running *prompthandler.InFlightError
	if !errors.As(first, &running) {
		t.Fatalf("SubmitHeld = %v, want the hand-off running", first)
	}
	<-running.Done
	_, second := h.Server.SubmitHeld(context.Background(), p)

	// Assert
	if !errors.Is(second, prompthandler.ErrDuplicateSubmission) {
		t.Fatalf("SubmitHeld after the hand-off = %v, want a duplicate", second)
	}
	asked := h.Verbs.intakeQuestions
	if len(asked) != 1 || asked[0].row != "row-1" || asked[0].key != "k1" || !strings.HasSuffix(asked[0].question, "hello") {
		t.Fatalf("questions = %+v, want one about row-1 under k1", asked)
	}
	if h.Prompts.submits != 0 {
		t.Fatalf("%d prompts delivered to the asker, want none", h.Prompts.submits)
	}
	if got := nextReference(t, h); got != "none" {
		t.Fatalf("the next prompt refers to %q, want the question taken", got)
	}
}

func TestAHeldQuestionSentOnToAWorkspaceIsNoRedriveThere(t *testing.T) {
	// Arrange: the send on to the card's workspace is a first submission.
	h := newHarness(t)
	withAskable(h)
	work := workspacestate.Workspace{ID: "ws-work", Dir: "/tmp/work", Name: "card-work"}
	h.DB.workspaces[work.ID] = work
	h.Verbs.cardAddressee = &work

	// Act
	_, err := submitHeld(h, heldPrompt(h, heldQuestionAbout("row-1")))

	// Assert
	if !errors.Is(err, prompthandler.ErrDuplicateSubmission) || h.Prompts.submits != 1 || h.Prompts.lastWorkspace != work.ID {
		t.Fatalf("SubmitHeld = %v with %d submissions, the last to %s; want the question sent to %s once", err, h.Prompts.submits, h.Prompts.lastWorkspace, work.ID)
	}
	if h.Prompts.lastRedrive {
		t.Fatal("the send on was marked a re-drive, so its refusal would be recorded below its level")
	}
}

func TestAHeldQuestionsFailureIsToldOnceThenTriedAgain(t *testing.T) {
	refused := workspacestate.Workspace{ID: testWorkspaceID, Dir: testWorkspaceDir, Name: "test"}
	tests := []struct {
		name    string
		arrange func(h *harness)
		is      func(error) bool
	}{
		{name: "an intake that cannot be created", arrange: func(h *harness) { h.Verbs.questionIntakeErr = errors.New("git broke") },
			is: func(err error) bool {
				var failed *heldsubmit.HandOffFailedError
				return errors.As(err, &failed) && strings.Contains(err.Error(), "git broke")
			}},
		{name: "an addressee that refuses it", arrange: func(h *harness) { h.Verbs.cardAddressee = &refused },
			is: func(err error) bool {
				var notTaken *heldsubmit.NotTakenError
				return errors.As(err, &notTaken)
			}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			withAskable(h)
			tc.arrange(h)
			p := heldPrompt(h, heldQuestionAbout("row-1"))

			// Act
			_, told := submitHeld(h, p)
			_, again := h.Server.SubmitHeld(context.Background(), p)

			// Assert
			if told == nil || !tc.is(told) {
				t.Fatalf("the look after the hand-off = %v, want its failure", told)
			}
			var running *prompthandler.InFlightError
			if !errors.As(again, &running) {
				t.Fatalf("the look after that = %v, want the question handed over again", again)
			}
			<-running.Done
			if got := len(h.Verbs.intakeQuestions); got != 2 {
				t.Fatalf("handed over %d times, want 2", got)
			}
		})
	}
}

func TestAHeldQuestionInAWorkspaceThatAnswersItsOwnIsDeliveredToIt(t *testing.T) {
	// Arrange
	h := newHarness(t)
	withAskable(h)
	h.DB.bypass = map[ids.WorkspaceID]sessionstate.QueueBypass{testWorkspaceID: {Holds: true}}
	h.Prompts.outcome = prompthandler.Outcome{Turn: "turn-1"}

	// Act
	answer, err := submitHeld(h, heldPrompt(h, heldQuestionAbout("row-1")))

	// Assert
	if err != nil || answer.Outcome.Turn != "turn-1" {
		t.Fatalf("SubmitHeld = (%+v, %v), want turn-1", answer, err)
	}
	if got := promptText(h.Prompts.lastSaid); !strings.Contains(got, "1 🔎 the answer") {
		t.Fatalf("delivered %q, want the card quoted", got)
	}
}

func TestAHeldQuestionAlreadyBeingHandedOverIsNeverDeliveredToItsAsker(t *testing.T) {
	// Arrange: the asker came to answer its own questions after the first try
	// began to hand this one over.
	h := newHarness(t)
	withAskable(h)
	withQuestionIntake(h)
	h.DB.bypass = map[ids.WorkspaceID]sessionstate.QueueBypass{testWorkspaceID: {Holds: true}}
	h.Verbs.questionsBegun = map[string]bool{"k1": true}

	// Act
	_, err := submitHeld(h, heldPrompt(h, heldQuestionAbout("row-1")))

	// Assert
	if !errors.Is(err, prompthandler.ErrDuplicateSubmission) || len(h.Verbs.intakeQuestions) != 1 || h.Prompts.submits != 0 {
		t.Fatalf("SubmitHeld = %v with questions %+v and %d submissions, want the hand-off carried on and nothing sent to the asker", err, h.Verbs.intakeQuestions, h.Prompts.submits)
	}
}

func TestAHeldPromptsReferenceIsLookedForInOlderPages(t *testing.T) {
	// Arrange: the feed holds the row only once older pages are loaded.
	h := newHarness(t)
	h.Feed.findRow = func(string) error {
		h.Feed.finals = feedIDs("row-1")
		return nil
	}

	// Act
	_, err := submitHeld(h, heldPrompt(h, heldReply("row-1")))

	// Assert
	if err != nil || !strings.Contains(quotedText(h.Prompts.lastSaid), "text of row-1") {
		t.Fatalf("SubmitHeld = %v, quoted %q; want row-1 quoted", err, quotedText(h.Prompts.lastSaid))
	}
	if got := h.Feed.findRows; !reflect.DeepEqual(got, []string{"row-1"}) {
		t.Fatalf("rows looked for = %v, want row-1 once", got)
	}
}

func TestAHeldPromptWhoseReferenceReadMeetsTheReleaseHasMovedAway(t *testing.T) {
	tests := []struct {
		name  string
		found error
	}{
		{name: "the walk is refused", found: feed.ErrReleased},
		{name: "the walk ends and the row no longer reads"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.Feed.findRow = func(string) error {
				h.Server.ReleaseWorkspace(testWorkspaceID)
				return tc.found
			}

			// Act
			_, err := submitHeld(h, heldPrompt(h, heldReply("row-9")))

			// Assert
			var lost *heldsubmit.LostReferenceError
			if !errors.Is(err, bounce.ErrMovedAway) || errors.As(err, &lost) || h.Prompts.submits != 0 {
				t.Fatalf("SubmitHeld = %v with %d submissions, want moved away and nothing sent", err, h.Prompts.submits)
			}
		})
	}
}

func TestAHeldPromptWhoseReferenceIsGoneIsNeverDelivered(t *testing.T) {
	unread := func(string) error { return feed.ErrHistoryUnavailable }
	tests := []struct {
		name       string
		reference  *zettelv1.HostWorkspaceNextPromptReference
		arrange    func(h *harness)
		wantDetail string
		wantUnread bool
	}{
		{name: "a reply", reference: heldReply("row-9"), wantDetail: lostReply},
		{name: "highlighted words", reference: heldWords("row-9", "entropy"), wantDetail: lostWords},
		{name: "a response revisable no more", reference: heldWords("row-1", "entropy"), wantDetail: lostWords, arrange: func(h *harness) {
			withRevisable(h)
			h.Revisions.err = revision.ErrNotRevisable
		}},
		{name: "a question", reference: heldQuestionAbout("row-9"), wantDetail: lostCard},
		{name: "a row found that no longer reads", reference: heldReply("row-9"), wantDetail: lostReply, arrange: func(h *harness) {
			h.Feed.findRow = func(string) error { return nil }
		}},
		{name: "a question an older entry does not name", wantDetail: lostUnnamedCard, arrange: func(h *harness) {
			h.Verbs.questionsBegun = map[string]bool{"k1": true}
		}},
		{name: "a question its entry calls a reply", reference: heldReply("row-1"), wantDetail: lostUnnamedCard, arrange: func(h *harness) {
			h.Feed.finals = feedIDs("row-1")
			h.Verbs.questionsBegun = map[string]bool{"k1": true}
		}},
		{name: "a question its entry calls highlighted words", reference: heldWords("row-1", "entropy"), wantDetail: lostUnnamedCard, arrange: func(h *harness) {
			withRevisable(h)
			h.Verbs.questionsBegun = map[string]bool{"k1": true}
		}},
		{name: "a reply in a conversation not readable yet", reference: heldReply("row-9"), wantUnread: true, arrange: func(h *harness) { h.Feed.findRow = unread }},
		{name: "a question in one", reference: heldQuestionAbout("row-9"), wantUnread: true, arrange: func(h *harness) { h.Feed.findRow = unread }},
		{name: "highlighted words in one", reference: heldWords("row-9", "x"), wantUnread: true, arrange: func(h *harness) { h.Feed.findRow = unread }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			if tc.arrange != nil {
				tc.arrange(h)
			}

			// Act
			_, err := submitHeld(h, heldPrompt(h, tc.reference))

			// Assert
			var gone *heldsubmit.LostReferenceError
			lost := errors.As(err, &gone)
			if errors.Is(err, heldsubmit.ErrReferenceUnread) != tc.wantUnread || lost == tc.wantUnread {
				t.Fatalf("SubmitHeld = %v, want unread %v", err, tc.wantUnread)
			}
			if lost && gone.Detail != tc.wantDetail {
				t.Fatalf("detail = %q, want %q", gone.Detail, tc.wantDetail)
			}
			if h.Prompts.submits != 0 || len(h.Verbs.intakeQuestions) != 0 || len(h.Verbs.api.takeBacks) != 0 || (tc.wantDetail == lostUnnamedCard && len(h.Revisions.asks) != 0) {
				t.Fatalf("submits = %d, questions = %v, take-backs = %v, revisions = %v; want nothing done",
					h.Prompts.submits, h.Verbs.intakeQuestions, h.Verbs.api.takeBacks, h.Revisions.asks)
			}
		})
	}
}

func TestAHeldPromptIsAskedAboutItsEarlierTryFirst(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "accepted", err: prompthandler.ErrDuplicateSubmission},
		{name: "still running", err: &prompthandler.InFlightError{Done: make(chan struct{})}},
		{name: "not readable", err: errors.New("the store is gone")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the reference is gone, which must not be what is answered.
			h := newHarness(t)
			h.Prompts.earlierTry = tc.err

			// Act
			_, err := h.Server.SubmitHeld(context.Background(), heldPrompt(h, heldReply("row-9")))

			// Assert
			if !errors.Is(err, tc.err) {
				t.Fatalf("SubmitHeld = %v, want %v", err, tc.err)
			}
			if len(h.Verbs.api.takeBacks) != 0 || len(h.Feed.findRows) != 0 {
				t.Fatalf("take-backs = %v, rows looked for = %v; want neither", h.Verbs.api.takeBacks, h.Feed.findRows)
			}
		})
	}
}

func TestAHeldPromptOfThePersonsStepsInAsADirectOneDoes(t *testing.T) {
	tests := []struct {
		name   string
		origin conversationv1.PromptOrigin
		want   bool
	}{
		{name: "the person's", origin: conversationv1.PromptOrigin_PROMPT_ORIGIN_USER_SENT, want: true},
		{name: "a program's", origin: conversationv1.PromptOrigin_PROMPT_ORIGIN_WORKSPACE_COMPACT},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.Verbs.api.prompts = h.Prompts
			p := heldPrompt(h, nil)
			p.Origin = tc.origin

			// Act
			_, err := submitHeld(h, p)

			// Assert
			if err != nil {
				t.Fatalf("SubmitHeld: %v", err)
			}
			var backs []fakeTakeBack
			var withdrawals []fakeWithdrawal
			if tc.want {
				backs = []fakeTakeBack{{ws: testWorkspaceID, by: workspace.TakenBackByUserPrompt, send: "k1"}}
				withdrawals = []fakeWithdrawal{{ws: testWorkspaceID, by: workspace.WithdrawnByUserPrompt}}
			}
			if !reflect.DeepEqual(h.Verbs.api.takeBacks, backs) || !reflect.DeepEqual(h.Verbs.api.withdrawals, withdrawals) {
				t.Fatalf("take-backs = %+v, withdrawals = %+v; want %+v and %+v, before the prompt",
					h.Verbs.api.takeBacks, h.Verbs.api.withdrawals, backs, withdrawals)
			}
		})
	}
}

func TestAOneShotTakenBackIsDrawnOnceThePromptWasHandedOn(t *testing.T) {
	// THE PUBLISH READS EVERY WORKSPACE, so the prompt's own row never waits on
	// it; and every take-back is drawn, however the prompt fared.
	broken := errors.New("the store is gone")
	ways := []struct {
		name string
		send func(ctx context.Context, h *harness) error
	}{
		{name: "held", send: func(ctx context.Context, h *harness) error {
			_, err := h.Server.SubmitHeld(ctx, heldPrompt(h, nil))
			return err
		}},
		{name: "sent directly", send: func(ctx context.Context, h *harness) error {
			_, err := h.Server.(*server).submitPrompt(ctx, connect.NewRequest(submitRequest()))
			return err
		}},
	}
	tests := []struct {
		name    string
		arrange func(h *harness, leave context.CancelFunc)
		wantErr bool
		// want is how many prompts had been handed on at each publish.
		want []int
	}{
		{name: "the prompt went", arrange: func(*harness, context.CancelFunc) {}, want: []int{1}},
		{name: "no mark was cleared", arrange: func(h *harness, _ context.CancelFunc) { h.Verbs.api.tookBack = false }},
		{name: "the prompt failed", arrange: func(h *harness, _ context.CancelFunc) { h.Prompts.err = broken }, wantErr: true, want: []int{1}},
		{name: "the withdrawal after it failed", arrange: func(h *harness, _ context.CancelFunc) { h.Verbs.api.withdrawErr = broken }, wantErr: true, want: []int{0}},
		{name: "the caller went away", arrange: func(_ *harness, leave context.CancelFunc) { leave() }, want: []int{1}},
	}
	for _, way := range ways {
		for _, tc := range tests {
			t.Run(way.name+"/"+tc.name, func(t *testing.T) {
				// Arrange
				h := newHarness(t)
				h.Verbs.api.prompts = h.Prompts
				h.Verbs.api.tookBack = true
				ctx, leave := context.WithCancel(context.Background())
				defer leave()
				tc.arrange(h, leave)

				// Act
				err := way.send(ctx, h)

				// Assert
				if (err != nil) != tc.wantErr || !reflect.DeepEqual(h.Verbs.api.rosterPublishes, tc.want) {
					t.Fatalf("send = %v with publishes after %v prompts, want failure %v and %v", err, h.Verbs.api.rosterPublishes, tc.wantErr, tc.want)
				}
			})
		}
	}
}

func TestAPromptTriedBeforeStepsInNoMore(t *testing.T) {
	// THE PERSON ASKED FOR A FINISH OR A ONE-SHOT since the first try, which a
	// later try of the older prompt must not undo.
	tests := []struct {
		name string
		try  func(h *harness) error
	}{
		{name: "held", try: func(h *harness) error {
			_, err := submitHeld(h, heldPrompt(h, nil))
			return err
		}},
		{name: "sent directly", try: func(h *harness) error {
			_, err := h.Client.SubmitPrompt(context.Background(), connect.NewRequest(submitRequest()))
			return err
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.Prompts.outcome = prompthandler.Outcome{Turn: "turn-1", Disposition: promptqueue.Disposition{Delivered: true}}
			h.DB.claimed = map[handOffKey]bool{{testWorkspaceID, "k1"}: true}

			// Act
			err := tc.try(h)

			// Assert
			if err != nil || h.Prompts.submits != 1 {
				t.Fatalf("the try = %v with %d submissions, want the prompt submitted", err, h.Prompts.submits)
			}
			if len(h.Verbs.api.takeBacks) != 0 || len(h.Verbs.api.withdrawals) != 0 {
				t.Fatalf("take-backs = %+v, withdrawals = %+v; want neither", h.Verbs.api.takeBacks, h.Verbs.api.withdrawals)
			}
		})
	}
}

func TestAHeldPromptToADisabledWorkspaceStepsInNowhere(t *testing.T) {
	// Arrange
	h := newHarness(t)
	record := h.DB.workspaces[testWorkspaceID]
	at := time.Unix(1, 0)
	record.DisabledAt = &at
	h.DB.workspaces[testWorkspaceID] = record

	// Act
	_, err := submitHeld(h, heldPrompt(h, nil))

	// Assert
	if !errors.Is(err, promptqueue.ErrWorkspaceDisabled) || h.Prompts.submits != 0 {
		t.Fatalf("SubmitHeld = %v with %d submissions, want ErrWorkspaceDisabled and none", err, h.Prompts.submits)
	}
	if len(h.Verbs.api.takeBacks) != 0 || len(h.Verbs.api.withdrawals) != 0 {
		t.Fatalf("take-backs = %+v, withdrawals = %+v; want neither", h.Verbs.api.takeBacks, h.Verbs.api.withdrawals)
	}
}

func TestAnEarlierTryThatCannotBeReadIsRecordedAndStepsInNowhere(t *testing.T) {
	// Arrange
	h := newHarness(t)
	log := dlog.NewTestLogger()
	h.Surfaces.workspace = log
	h.DB.claimedErr = errors.New("the store is gone")

	// Act
	_, err := submitHeld(h, heldPrompt(h, nil))

	// Assert
	if !errors.Is(err, h.DB.claimedErr) || h.Prompts.submits != 0 || len(h.Verbs.api.takeBacks) != 0 {
		t.Fatalf("SubmitHeld = %v with %d submissions and take-backs %v, want the read's failure and nothing done", err, h.Prompts.submits, h.Verbs.api.takeBacks)
	}
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opStepIn}); !ok {
		t.Fatalf("want an ERROR %s record, got %+v", opStepIn, log.Records())
	}
}

func TestAHeldPromptThatCannotBeSubmittedAnswersWhy(t *testing.T) {
	broken := errors.New("the store is gone")
	tests := []struct {
		name      string
		arrange   func(h *harness)
		reference *zettelv1.HostWorkspaceNextPromptReference
		want      error
	}{
		{name: "a merge", arrange: func(h *harness) { h.Prompts.err = promptqueue.ErrMerging }, want: promptqueue.ErrMerging},
		{name: "a take-back that fails", arrange: func(h *harness) { h.Verbs.api.takeBackErr = broken }, want: broken},
		{name: "a withdrawal that fails", arrange: func(h *harness) { h.Verbs.api.withdrawErr = broken }, want: broken},
		{name: "an earlier try that cannot be read", arrange: func(h *harness) { h.DB.claimedErr = broken }, want: broken},
		{name: "a question's record that cannot be read", arrange: func(h *harness) { h.Verbs.questionBegunErr = broken }, want: broken},
		{name: "a workspace that moved away", arrange: func(h *harness) { h.Ownership.standing = workspace.StandingTransferringAway }, want: bounce.ErrMovedAway},
		{name: "a question's record that cannot be read in a workspace that answers its own", reference: heldQuestionAbout("row-1"), want: broken, arrange: func(h *harness) {
			withAskable(h)
			h.DB.bypass = map[ids.WorkspaceID]sessionstate.QueueBypass{testWorkspaceID: {Holds: true}}
			h.Verbs.questionBegunErr = broken
		}},
		{name: "a bypass standing that cannot be read", reference: heldQuestionAbout("row-1"), want: broken, arrange: func(h *harness) {
			withAskable(h)
			h.DB.bypassErr = broken
		}},
		{name: "a revision that fails", reference: heldWords("row-1", "entropy"), want: broken, arrange: func(h *harness) {
			withRevisable(h)
			h.Revisions.err = broken
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			tc.arrange(h)

			// Act
			_, err := submitHeld(h, heldPrompt(h, tc.reference))

			// Assert
			if !errors.Is(err, tc.want) {
				t.Fatalf("SubmitHeld = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestAHeldPromptNamingAnotherKindOfConversationFails(t *testing.T) {
	node := chatReference(nodeParent("n1", ""))
	tests := []struct {
		name      string
		thread    bool
		reference *zettelv1.HostWorkspaceNextPromptReference
	}{
		{name: "a chat's answer in a workspace", reference: node},
		{name: "a feed's row in a chat thread", thread: true, reference: heldReply("row-1")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			withThread(h)
			p := heldPrompt(h, tc.reference)
			if tc.thread {
				p.Workspace = h.DB.workspaces[testThreadID]
			}

			// Act
			_, err := submitHeld(h, p)

			// Assert
			if err == nil || h.Prompts.submits != 0 || len(h.Prompts.threadSubmissions) != 0 {
				t.Fatalf("SubmitHeld = %v with %d and %d submissions, want a failure and none", err, h.Prompts.submits, len(h.Prompts.threadSubmissions))
			}
		})
	}
}

func TestAHeldChatQuestionIsAskedOfTheAnswerItWasSentAbout(t *testing.T) {
	tests := []struct {
		name      string
		reference *zettelv1.HostWorkspaceNextPromptReference
		wantFrom  string
		from      *learnv1.NodeParent
	}{
		{name: "an answer's words", reference: chatReference(nodeParent("n1", "blue")), wantFrom: "n1/blue", from: nodeParent("n1", "blue")},
		{name: "none named", wantFrom: "/", from: nodeParent("n2", "")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			withThread(h)
			h.Chat.from = tc.from
			p := heldPrompt(h, tc.reference)
			p.Workspace = h.DB.workspaces[testThreadID]

			// Act
			_, err := submitHeld(h, p)

			// Assert
			if err != nil {
				t.Fatalf("SubmitHeld: %v", err)
			}
			if got := h.Chat.askFroms; !reflect.DeepEqual(got, []string{tc.wantFrom}) {
				t.Fatalf("asked from %v, want %q", got, tc.wantFrom)
			}
			sent := h.Prompts.threadSubmissions
			if len(sent) != 1 || sent[0].key != "k1" || sent[0].ask.Parent != tc.from {
				t.Fatalf("thread questions = %+v, want one under k1 of %v", sent, tc.from)
			}
			if words := tc.from.GetNode().GetQuote().GetText(); words != "" && !strings.Contains(quotedText(sent[0].said), words) {
				t.Fatalf("quoted %q, want %q quoted", quotedText(sent[0].said), words)
			}
			if len(h.Chat.asked) != 1 {
				t.Fatalf("the thread was told of %d questions, want 1", len(h.Chat.asked))
			}
		})
	}
}

func TestAHeldChatQuestionThatCannotBeAskedNowSaysWhy(t *testing.T) {
	tests := []struct {
		name string
		err  error
		is   func(error) bool
	}{
		{name: "its answer is gone", err: chat.ErrUnknownNode, is: func(err error) bool {
			var gone *heldsubmit.LostReferenceError
			return errors.As(err, &gone) && gone.Detail == lostChatAnswer
		}},
		{name: "the first answer still runs", err: chat.ErrAwaitingFirstAnswer, is: func(err error) bool { return errors.Is(err, heldsubmit.ErrAwaitingFirstAnswer) }},
		{name: "the thread cannot be read", err: connect.NewError(connect.CodeUnavailable, errors.New("down")), is: func(err error) bool { return connect.CodeOf(err) == connect.CodeUnavailable }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			withThread(h)
			h.Chat.askFromErr = tc.err
			p := heldPrompt(h, chatReference(nodeParent("n1", "")))
			p.Workspace = h.DB.workspaces[testThreadID]

			// Act
			_, err := submitHeld(h, p)

			// Assert
			if err == nil || !tc.is(err) || len(h.Prompts.threadSubmissions) != 0 {
				t.Fatalf("SubmitHeld = %v with %d questions asked, want that condition and none", err, len(h.Prompts.threadSubmissions))
			}
		})
	}
}

func TestNewRefusesAMissingHeldPromptIngress(t *testing.T) {
	// Arrange
	h := newHarness(t)
	deps := h.withoutDep(func(d *Deps) { d.HeldPrompts = nil })

	// Act
	_, err := New(deps)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "the held-prompt ingress") {
		t.Fatalf("New = %v, want the refusal naming the held-prompt ingress", err)
	}
}
