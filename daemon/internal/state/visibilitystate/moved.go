package visibilitystate

import (
	"zettel/daemon/internal/state/onscreenstate"
)

type (
	ShimHold    = onscreenstate.ShimHold
	Visibility  = onscreenstate.Visibility
	Withholding = onscreenstate.Withholding
)

const (
	Drawn              = onscreenstate.Drawn
	NotVisible         = onscreenstate.NotVisible
	Selected           = onscreenstate.Selected
	UnselectedVisible  = onscreenstate.UnselectedVisible
	WithheldBacklogged = onscreenstate.WithheldBacklogged
	WithheldCollapsed  = onscreenstate.WithheldCollapsed
)
