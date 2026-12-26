package drain

import (
	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/shimclient"
)

const (
	DefaultStandBound = shimclient.DefaultStandBound
)

var (
	DecodeReason        = deployapi.DecodeReason
	EncodeReason        = deployapi.EncodeReason
	ErrNothingScheduled = deployapi.ErrNothingScheduled
)
