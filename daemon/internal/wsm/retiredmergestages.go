package wsm

import (
	"context"
	"database/sql"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"

	"zettel/logging/logsite"
	frontendv1 "zettel/proto/frontend/v1"
	"zettel/shared/dlog"
)

// LAYOUT 281 DROPS A MERGE HEAD'S STAGE AND PAUSED BADGE (owner ruling,
// 2026-12-26): a merge's status is its record's alone
// (frontend.v1.FeedMergeHead.record), so frontend.v1.FeedMergeUpdate reserves
// both. A stored live head keeps its live arm and loses what worded it; recovery
// restates it with its record. NOTHING IS CARRIED: a stored head names no
// history a record could be made from.

// The retired fields of frontend.v1.FeedMergeUpdate: its paused badge and its
// two stage arms.
const (
	retiredUpdatePausedTag  protowire.Number = 1
	retiredUpdateWaitingTag protowire.Number = 2
	retiredUpdateMergingTag protowire.Number = 3
)

// dropRetiredMergeStageRows is layout 281's row rewrite.
func dropRetiredMergeStageRows(ctx context.Context, tx *sql.Tx, log dlog.Logger) error {
	return rewriteDurableRows(ctx, tx, log, logsite.Msg("dropped the retired stage and paused badge from the stored merge heads"), dropRetiredMergeStages)
}

// dropRetiredMergeStages re-encodes one stored frontend.v1.FeedRow whose merge
// head carries a retired stage or badge, and reports whether it did.
func dropRetiredMergeStages(raw []byte) ([]byte, bool, error) {
	return editFeedRow(raw, func(row *frontendv1.FeedRow) (bool, error) {
		return walkMessages(row.ProtoReflect(), func(m protoreflect.Message) (bool, error) {
			if _, head := m.Interface().(*frontendv1.FeedMergeUpdate); !head {
				return false, nil
			}
			return dropRetired(m, retiredUpdatePausedTag, retiredUpdateWaitingTag, retiredUpdateMergingTag)
		})
	})
}
