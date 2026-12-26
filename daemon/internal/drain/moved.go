package drain

import (
	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/shimapi"
	"zettel/daemon/internal/state/deploystate"
)

const (
	DefaultStandBound = shimapi.DefaultStandBound
)

var (
	DecodeReason        = deployapi.DecodeReason
	EncodeReason        = deployapi.EncodeReason
	ErrNothingScheduled = deployapi.ErrNothingScheduled
)

type (
	CycleOutcome    = deployapi.CycleOutcome
	WithheldTrigger = deployapi.WithheldTrigger
)

const (
	WithheldCacheLapse = deployapi.WithheldCacheLapse
	WithheldCollapse   = deployapi.WithheldCollapse
)

var (
	ErrNoLiveSession = deployapi.ErrNoLiveSession
	ErrSessionLive   = deployapi.ErrSessionLive
)

var (
	ScheduleID = deploystate.ScheduleID
)
