package heldsubmit

import (
	"zettel/daemon/internal/promptapi"
)

type (
	Answer             = promptapi.HeldAnswer
	HandOffFailedError = promptapi.HandOffFailedError
	LostReferenceError = promptapi.LostReferenceError
	NotTakenError      = promptapi.NotTakenError
	Prompt             = promptapi.HeldPrompt
)

var (
	ErrAwaitingFirstAnswer = promptapi.ErrAwaitingFirstAnswer
	ErrReferenceUnread     = promptapi.ErrReferenceUnread
)
