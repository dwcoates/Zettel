package promptstate

import (
	"zettel/daemon/internal/state/rowvalues"
)

type (
	OwedStartWork = rowvalues.OwedStartWork
	TurnResult    = rowvalues.TurnResult
	TurnResultEnd = rowvalues.TurnResultEnd
)

const (
	TurnResultDone        = rowvalues.TurnResultDone
	TurnResultFailed      = rowvalues.TurnResultFailed
	TurnResultInterrupted = rowvalues.TurnResultInterrupted
)
