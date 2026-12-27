package desktopnotify

import (
	"zettel/daemon/internal/hostapi"
	"zettel/daemon/internal/mergeapi"
)

type (
	MergeEnd = mergeapi.MergeEnd
)

const (
	KindDeployChecked = mergeapi.KindDeployChecked
	MergeAbandoned    = mergeapi.MergeAbandoned
	MergeFailed       = mergeapi.MergeFailed
	MergeLanded       = mergeapi.MergeLanded
)

type (
	Claim    = hostapi.Claim
	Decision = hostapi.Decision
	Target   = hostapi.Target
)

const (
	Dispatched    = hostapi.Dispatched
	EditorFocused = hostapi.EditorFocused
	NoProgram     = hostapi.NoProgram
	StandingDown  = hostapi.StandingDown
)

var (
	ErrNoEmacsStream = hostapi.ErrNoEmacsStream
)
