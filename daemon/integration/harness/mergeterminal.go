package harness

import (
	frontendv1 "zettel/proto/frontend/v1"
)

// IsMergeTerminal reports whether a feed row is a merge bubble's terminal:
// its head landed (success) or ended in error. It is the one predicate every
// test awaiting a merge's end reads.
func IsMergeTerminal(row *frontendv1.FeedRow) bool {
	m := row.GetActivity().GetMerge()
	return m.GetSuccess() != nil || m.GetError() != nil
}
