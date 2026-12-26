package prompthandler

import (
	"zettel/daemon/internal/promptapi"
)

type (
	DuplicateSubmission = promptapi.DuplicateSubmission
	InFlightError       = promptapi.InFlightError
	Outcome             = promptapi.Outcome
	PanelFunc           = promptapi.PanelFunc
	Recognition         = promptapi.Recognition
	Submitter           = promptapi.Submitter
	recognized          = promptapi.Recognized
)

const (
	RecognizedAct       = promptapi.RecognizedAct
	RecognizedAskAnswer = promptapi.RecognizedAskAnswer
	RecognizedNone      = promptapi.RecognizedNone
	RecognizedPanel     = promptapi.RecognizedPanel
	RecognizedRefused   = promptapi.RecognizedRefused
)

var (
	ActCommands            = promptapi.ActCommands
	CompactionText         = promptapi.CompactionText
	DeliveryOf             = promptapi.DeliveryOf
	DeliveryToWire         = promptapi.DeliveryToWire
	ErrCompactionKey       = promptapi.ErrCompactionKey
	ErrDuplicateSubmission = promptapi.ErrDuplicateSubmission
	ErrFeedNotInWorkspace  = promptapi.ErrFeedNotInWorkspace
	FailureLevel           = promptapi.FailureLevel
	ForwardedCommands      = promptapi.ForwardedCommands
	MintKey                = promptapi.MintKey
	PanelCommands          = promptapi.PanelCommands
	RecognizeText          = promptapi.RecognizeText
	SubmitCompaction       = promptapi.SubmitCompaction
	TakeStages             = promptapi.TakeStages
	WithStages             = promptapi.WithStages
	recognitionName        = promptapi.RecognitionName
	recognize              = promptapi.Recognize
)
