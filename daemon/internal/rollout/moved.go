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
