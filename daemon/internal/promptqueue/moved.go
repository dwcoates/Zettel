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
