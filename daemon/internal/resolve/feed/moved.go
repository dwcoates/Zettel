package feed

import (
	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/viewapi"
)

type (
	MergeFoldOutcome = mergefacts.MergeFoldOutcome
)

const (
	MergeFoldKept        = mergefacts.MergeFoldKept
	MergeFoldNoHead      = mergefacts.MergeFoldNoHead
	MergeFoldStoreFailed = mergefacts.MergeFoldStoreFailed
)

type (
	CardKind          = viewapi.CardKind
	CardText          = viewapi.CardText
	NeighborWay       = viewapi.NeighborWay
	Publication       = viewapi.Publication
	QuestionEdit      = viewapi.QuestionEdit
	QuestionEditKind  = viewapi.QuestionEditKind
	RevisableResponse = viewapi.RevisableResponse
	RollbackChoice    = viewapi.RollbackChoice
	RollbackTarget    = viewapi.RollbackTarget
	RowText           = viewapi.RowText
	SentFate          = viewapi.SentFate
	SentTo            = viewapi.SentTo
	Tail              = viewapi.Tail
	TurnBoundary      = viewapi.TurnBoundary
	TurnBoundaryKind  = viewapi.TurnBoundaryKind
)

const (
	CardPrompt           = viewapi.CardPrompt
	CardResponse         = viewapi.CardResponse
	CardRow              = viewapi.CardRow
	EditConfirm          = viewapi.EditConfirm
	EditPick             = viewapi.EditPick
	EditShow             = viewapi.EditShow
	EditType             = viewapi.EditType
	NeighborEnclosing    = viewapi.NeighborEnclosing
	NeighborFollowing    = viewapi.NeighborFollowing
	NeighborNext         = viewapi.NeighborNext
	NeighborPrevious     = viewapi.NeighborPrevious
	TurnBoundaryPrompt   = viewapi.TurnBoundaryPrompt
	TurnBoundaryResponse = viewapi.TurnBoundaryResponse
)

var (
	ErrHistoryUnavailable = viewapi.ErrHistoryUnavailable
	ErrNoHistorySource    = viewapi.ErrNoHistorySource
	ErrReleased           = viewapi.ErrReleased
	ErrTargetNotFound     = viewapi.ErrTargetNotFound
	ErrTokenExpired       = viewapi.ErrTokenExpired
	ErrUnknownFeed        = viewapi.ErrUnknownFeed
	ErrUnknownToken       = viewapi.ErrUnknownToken
	QuestionSelection     = viewapi.QuestionSelection
	SaidText              = promptstate.SaidText
	SaidTextWithImages    = promptstate.SaidTextWithImages
)

type (
	AskKind                    = viewapi.AskKind
	ImageResolver              = viewapi.ImageResolver
	LineageSegment             = viewapi.LineageSegment
	PeerDeliveryEnds           = viewapi.PeerDeliveryEnds
	QuestionDraftOutcome       = viewapi.QuestionDraftOutcome
	StandingAsk                = viewapi.StandingAsk
	TurnEnding                 = viewapi.TurnEnding
	UnservedQuestionValueError = viewapi.UnservedQuestionValueError
	VendorTaskAgent            = viewapi.VendorTaskAgent
)

const (
	AskPermission = viewapi.AskPermission
	AskQuestion   = viewapi.AskQuestion
)

var (
	ErrQuestionNotStanding = viewapi.ErrQuestionNotStanding
)
