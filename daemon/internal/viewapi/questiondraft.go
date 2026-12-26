package viewapi

import (
	"errors"
	"fmt"

	conversationv1 "zettel/proto/conversation/v1"
)

// THE QUESTION DRAFT: what a standing question batch has been given so far,
// and which question the card shows.
//
// ONE RECORD, TWO INPUTS. The webapp's clicks (zettel.v1.UpdateQuestionDraft)
// and the editor's typed answer (zettel.v1.SubmitPromptAskAnswered) both
// edit the draft held on the ask's questionState, and the open card is drawn
// from it (frontend.v1.FeedQuestionOpen). There is no submit: the edit that
// answers the batch's last question CLAIMS the batch for delivery and hands the
// answers back to its caller, under the resolver's lock, so two edits racing to
// finish the batch cannot both deliver it.

// QuestionEditKind names what one edit does.
type QuestionEditKind int

// The edits.
const (
	// EditShow shows one question (a tab click).
	EditShow QuestionEditKind = iota + 1
	// EditPick clicks one option: a single-select's answer, or a multi-select's
	// tick toggled.
	EditPick
	// EditConfirm confirms a multi-select: its ticks are its answer.
	EditConfirm
	// EditType answers the ACTIVE question with typed text (an editor send).
	// A send of ONLY option numbers (optionNumbers) picks those options
	// instead: the card numbers them from 1, in the served order.
	EditType
)

// String names the kind for the log.
func (k QuestionEditKind) String() string {
	switch k {
	case EditShow:
		return "show"
	case EditPick:
		return "pick"
	case EditConfirm:
		return "confirm"
	case EditType:
		return "type"
	}
	return fmt.Sprintf("QuestionEditKind(%d)", int(k))
}

// QuestionEdit is one edit to a standing batch's draft.
type QuestionEdit struct {
	// Kind is what the edit does.
	Kind QuestionEditKind
	// Question is the served question text the edit names, ECHOED. Unused by
	// EditType, which edits the active question.
	Question string
	// Label is the served option label EditPick clicks, echoed.
	Label string
	// Text is EditType's typed answer.
	Text string
}

// QuestionSelection builds ONE question's answer for the producer: the question
// named by its served text, the chosen labels in order, and the typed answer
// when other is non-nil (nil is "nothing typed", never the empty string). It
// is the one builder of the shape, for the card's own draft and for a client's
// whole-batch answer alike.
func QuestionSelection(question string, chosen []string, other *string) *conversationv1.AgentQuestionSelection {
	selection := &conversationv1.AgentQuestionSelection{
		Question: &conversationv1.AgentQuestionText{Text: question},
	}
	for _, label := range chosen {
		selection.Chosen = append(selection.Chosen, &conversationv1.AgentQuestionChoice{
			Label: &conversationv1.AgentQuestionOptionLabel{Label: label},
		})
	}
	if other != nil {
		selection.FreeText = &conversationv1.AgentQuestionFreeText{Text: *other}
	}
	return selection
}

// QuestionDraftOutcome is what an applied edit left to do.
type QuestionDraftOutcome struct {
	// Deliver is non-nil when the edit answered the batch's last question: the
	// answers to deliver, and the batch is now CLAIMED. The caller delivers
	// them and, when the delivery fails, releases the claim
	// (ReleaseQuestionDelivery) so the batch can be finished again.
	Deliver *conversationv1.AgentQuestionAnswers
	// Agent is who asked, set with Deliver: the delivery's addressee.
	Agent *conversationv1.AgentId
}

// ErrQuestionNotStanding is an edit to an ask that is not standing — never
// drawn, already settled, or claimed by a delivery in flight.
var ErrQuestionNotStanding = errors.New("feed: the question ask is not standing")

// UnservedQuestionValueError is an edit naming a question text or option label
// the standing batch never served, or confirming a question that is not a
// multi-select.
type UnservedQuestionValueError struct {
	// Text is the unserved value, as echoed.
	Text string
	// Why says what was wrong with it.
	Why string
}

// Error implements error.
func (e *UnservedQuestionValueError) Error() string {
	return fmt.Sprintf("feed: %s: %q", e.Why, e.Text)
}

// AskKind names which card a standing ask is.
type AskKind int

// The kinds.
const (
	// AskPermission is a consent card.
	AskPermission AskKind = iota + 1
	// AskQuestion is a question card.
	AskQuestion
)

// StandingAsk names the ask a typed answer goes to.
type StandingAsk struct {
	// Kind is which card it is.
	Kind AskKind
	// ID is the ask's identity (the conversation ask id).
	ID string
}
