package desktopnotify

import (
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
