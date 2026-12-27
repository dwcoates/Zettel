package promptqueue

import (
	"zettel/daemon/internal/promptapi"
)

type (
	ColdGateRefusal = promptapi.ColdGateRefusal
	Disposition     = promptapi.Disposition
	Submission      = promptapi.Submission
)

const (
	tombstoneDelivered = promptapi.TombstoneDelivered
)

var (
	ErrColdGate   = promptapi.ErrColdGate
	RetiredUnsent = promptapi.RetiredUnsent
)

type (
	AboveMovedError     = promptapi.AboveMovedError
	Act                 = promptapi.Act
	BeingEditedError    = promptapi.BeingEditedError
	Edit                = promptapi.Edit
	EditorProbe         = promptapi.EditorProbe
	NoSessionError      = promptapi.NoSessionError
	ReleaseRefusal      = promptapi.ReleaseRefusal
	ReleaseRefusedError = promptapi.ReleaseRefusedError
)

const (
	ActClear              = promptapi.ActClear
	ActCompact            = promptapi.ActCompact
	ActSetModel           = promptapi.ActSetModel
	ArmMerging            = promptapi.ArmMerging
	RefusedBehindEdit     = promptapi.RefusedBehindEdit
	RefusedBeingEdited    = promptapi.RefusedBeingEdited
	RefusedColdGate       = promptapi.RefusedColdGate
	RefusedSessionRefused = promptapi.RefusedSessionRefused
)

var (
	ErrAboveMoved        = promptapi.ErrAboveMoved
	ErrAboveNotAPrompt   = promptapi.ErrAboveNotAPrompt
	ErrAboveOtherAuthor  = promptapi.ErrAboveOtherAuthor
	ErrAlreadyDelivered  = promptapi.ErrAlreadyDelivered
	ErrAskOpen           = promptapi.ErrAskOpen
	ErrBeingDelivered    = promptapi.ErrBeingDelivered
	ErrBeingEdited       = promptapi.ErrBeingEdited
	ErrHoldsChanged      = promptapi.ErrHoldsChanged
	ErrMerging           = promptapi.ErrMerging
	ErrNoEditor          = promptapi.ErrNoEditor
	ErrNoSession         = promptapi.ErrNoSession
	ErrNoSuchHold        = promptapi.ErrNoSuchHold
	ErrNoTurnToJoin      = promptapi.ErrNoTurnToJoin
	ErrNotAPrompt        = promptapi.ErrNotAPrompt
	ErrNotEditing        = promptapi.ErrNotEditing
	ErrNotHeld           = promptapi.ErrNotHeld
	ErrPromptRecorded    = promptapi.ErrPromptRecorded
	ErrReleaseRefused    = promptapi.ErrReleaseRefused
	ErrShimHasNoSession  = promptapi.ErrShimHasNoSession
	ErrShimQueryDead     = promptapi.ErrShimQueryDead
	ErrThreadQuestion    = promptapi.ErrThreadQuestion
	ErrWorkspaceDisabled = promptapi.ErrWorkspaceDisabled
	IsHeldRedrive        = promptapi.IsHeldRedrive
	IsRedrive            = promptapi.IsRedrive
	WithHeldRedrive      = promptapi.WithHeldRedrive
	WithRedrive          = promptapi.WithRedrive
	WithoutRedrive       = promptapi.WithoutRedrive
)

type (
	GateFate    = promptapi.GateFate
	GatePass    = promptapi.GatePass
	GatePassEnd = promptapi.GatePassEnd
	SentBy      = promptapi.SentBy
)

const (
	ActSetPermissionMode = promptapi.ActSetPermissionMode
	GateDiscard          = promptapi.GateDiscard
	GatePassFailed       = promptapi.GatePassFailed
	GatePassNone         = promptapi.GatePassNone
	GatePassNotBegun     = promptapi.GatePassNotBegun
	GatePassUp           = promptapi.GatePassUp
	GateSend             = promptapi.GateSend
)

var (
	ErrPromptNotRecorded = promptapi.ErrPromptNotRecorded
	ErrSessionNotWatched = promptapi.ErrSessionNotWatched
	ErrShimDied          = promptapi.ErrShimDied
	ErrShimStoodDown     = promptapi.ErrShimStoodDown
	ErrWouldEndWork      = promptapi.ErrWouldEndWork
)
