package drain

import (
	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/shimapi"
)

const (
	DefaultStandBound = shimapi.DefaultStandBound
)

var (
	DecodeReason        = deployapi.DecodeReason
	EncodeReason        = deployapi.EncodeReason
	ErrNothingScheduled = deployapi.ErrNothingScheduled
)
