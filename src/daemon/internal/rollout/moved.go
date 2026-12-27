package rollout

import (
	"zettel/daemon/internal/deployapi"
)

type (
	AttemptFailedError   = deployapi.AttemptFailedError
	ErrAlreadyRollingOut = deployapi.ErrAlreadyRollingOut
	HandoverAcceptance   = deployapi.HandoverAcceptance
	Participants         = deployapi.Participants
	Standing             = deployapi.Standing
)

const (
	DefaultAdoptionWaitBound = deployapi.DefaultAdoptionWaitBound
	StandingNotYetAdopted    = deployapi.StandingNotYetAdopted
	StandingOwned            = deployapi.StandingOwned
	StandingTransferringAway = deployapi.StandingTransferringAway
)

var (
	ErrJoining                = deployapi.ErrJoining
	ErrMidWorkRefused         = deployapi.ErrMidWorkRefused
	ErrNoTransferAnnounced    = deployapi.ErrNoTransferAnnounced
	ErrNotNewest              = deployapi.ErrNotNewest
	ErrNotYetAdopted          = deployapi.ErrNotYetAdopted
	ErrParticipantNotExpected = deployapi.ErrParticipantNotExpected
	ErrReclaimed              = deployapi.ErrReclaimed
	ErrTransferredAway        = deployapi.ErrTransferredAway
)

type (
	AdoptedSession   = deployapi.AdoptedSession
	Ask              = deployapi.Ask
	Disposition      = deployapi.Disposition
	DispositionKind  = deployapi.DispositionKind
	HeldMove         = deployapi.HeldMove
	Intent           = deployapi.Intent
	RelaunchReason   = deployapi.RelaunchReason
	Resumed          = deployapi.Resumed
	StaleCheck       = deployapi.StaleCheck
	Survivors        = deployapi.Survivors
	UnadoptedSession = deployapi.UnadoptedSession
)

const (
	DispositionDied           = deployapi.DispositionDied
	DispositionPreserved      = deployapi.DispositionPreserved
	DispositionRolled         = deployapi.DispositionRolled
	DispositionUnknown        = deployapi.DispositionUnknown
	IntentNoSession           = deployapi.IntentNoSession
	IntentPreserve            = deployapi.IntentPreserve
	IntentStandDown           = deployapi.IntentStandDown
	IntentUnattested          = deployapi.IntentUnattested
	LayoutVersionFlagName     = deployapi.LayoutVersionFlagName
	MigrationKindFromFlagName = deployapi.MigrationKindFromFlagName
	ReasonBuildStale          = deployapi.ReasonBuildStale
	ReasonHandoverTransfer    = deployapi.ReasonHandoverTransfer
	ReasonQueryDied           = deployapi.ReasonQueryDied
	ReasonRename              = deployapi.ReasonRename
	ReasonRestartVerb         = deployapi.ReasonRestartVerb
	ReasonShimLogCeiling      = deployapi.ReasonShimLogCeiling
	ReasonSkillsChanged       = deployapi.ReasonSkillsChanged
)

var (
	ErrResumeRestarted = deployapi.ErrResumeRestarted
	ErrTakenAway       = deployapi.ErrTakenAway
)
