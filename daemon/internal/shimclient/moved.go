package shimclient

import (
	"zettel/daemon/internal/shimapi"
	"zettel/daemon/internal/transportcut"
)

type (
	BringUpDeathError = shimapi.BringUpDeathError
	ExitInfo          = shimapi.ExitInfo
	KillAttribution   = shimapi.KillAttribution
	LinkState         = shimapi.LinkState
	StreamOpenError   = shimapi.StreamOpenError
)

const (
	ActorStandDown    = shimapi.ActorStandDown
	DefaultAdoptBound = shimapi.DefaultAdoptBound
	DefaultKillGrace  = shimapi.DefaultKillGrace
	DefaultStandBound = shimapi.DefaultStandBound
	EscalationBound   = shimapi.EscalationBound
	GracefulKillBound = shimapi.GracefulKillBound
	LinkConnected     = shimapi.LinkConnected
	LinkDead          = shimapi.LinkDead
	LinkDialing       = shimapi.LinkDialing
	LinkRedialing     = shimapi.LinkRedialing
)

var (
	ErrDetached         = shimapi.ErrDetached
	ErrSIGKILLed        = shimapi.ErrSIGKILLed
	ErrShimDied         = shimapi.ErrShimDied
	ErrShimUnreachable  = shimapi.ErrShimUnreachable
	ErrStandDownOrdered = shimapi.ErrStandDownOrdered
	ErrStandingDown     = shimapi.ErrStandingDown
	ErrStoreUnreachable = shimapi.ErrStoreUnreachable
)

var (
	Detail = transportcut.Detail
)
