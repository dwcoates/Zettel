package wsm

import (
	"google.golang.org/protobuf/encoding/protowire"

	frontendv1 "zettel/proto/frontend/v1"
)

// A STORED MERGE HEAD'S FOLD IS DROPPED AS THE ROW IS READ. A merge bubble is
// always expanded (owner ruling, 2026-12-26), so frontend.v1.FeedMergeHead
// reserves its fold and nothing draws a stored one. The read drops it, not a
// layout step: the previous build goes on writing folds beside its successor
// after the successor's steps have run, and a step would miss those rows.

// retiredHeadFoldTag is the retired FeedMergeHead.fold.
const retiredHeadFoldTag protowire.Number = 4

// dropRetiredMergeFold re-encodes one stored frontend.v1.FeedRow whose merge
// head carries the retired fold, and reports whether it did. Every other row is
// answered as it is.
func dropRetiredMergeFold(raw []byte) ([]byte, bool, error) {
	return editFeedRow(raw, func(row *frontendv1.FeedRow) (bool, error) {
		head := row.GetActivity().GetMerge().GetHead()
		if head == nil {
			return false, nil
		}
		return dropRetired(head.ProtoReflect(), retiredHeadFoldTag)
	})
}
