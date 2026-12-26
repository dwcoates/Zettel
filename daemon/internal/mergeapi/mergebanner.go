package mergeapi

import (
	"fmt"
)

const (
	// KindDeployChecked is the banner a merge queue lead raises for the user:
	// a deploy it escalated, or one it decided nothing about.
	KindDeployChecked = "deploy_mediated"
)

// MergeEnd is how a merge left the queue for good.
type MergeEnd int

const (
	// MergeLanded is a merge whose branch landed on its target.
	MergeLanded MergeEnd = iota
	// MergeFailed is a merge that ran and gave up.
	MergeFailed
	// MergeAbandoned is a merge taken off the queue, or ended, before it
	// could land.
	MergeAbandoned
)

// String names the end for the log record.
func (e MergeEnd) String() string {
	switch e {
	case MergeLanded:
		return "landed"
	case MergeFailed:
		return "failed"
	case MergeAbandoned:
		return "abandoned"
	}
	return fmt.Sprintf("MergeEnd(%d)", int(e))
}
