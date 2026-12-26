package feed

import (
	"zettel/daemon/internal/mergeapi"
)

type (
	MergeFoldOutcome = mergeapi.MergeFoldOutcome
)

const (
	MergeFoldKept        = mergeapi.MergeFoldKept
	MergeFoldNoHead      = mergeapi.MergeFoldNoHead
	MergeFoldStoreFailed = mergeapi.MergeFoldStoreFailed
)
