package wsm

import (
	"database/sql"
	"fmt"
)

// mergeQueuePauserKindOf decodes a paused_by value: NULL is a pause written
// before layout 83.
func mergeQueuePauserKindOf(by sql.NullString) (MergeQueuePauserKind, error) {
	if !by.Valid {
		return MergeQueuePauserUnrecorded, nil
	}
	switch by.String {
	case "user":
		return MergeQueuePauserUser, nil
	case "workspace":
		return MergeQueuePauserWorkspace, nil
	case "host":
		return MergeQueuePauserHost, nil
	}
	return 0, fmt.Errorf("undeclared pauser %q", by.String)
}

// mergeQueuePauseRecordDDL is the layout-83 addition: who paused a queue,
// when, and whether it was a hard stop, on the row that holds its pause. IT IS
// ADDITIVE: the previous build's pause writes name none of these columns, so a
// pause it writes reads back unrecorded, which is what a pause it wrote is.
const mergeQueuePauseRecordDDL = `
ALTER TABLE merge_queue_repos ADD COLUMN paused_at INTEGER;
ALTER TABLE merge_queue_repos ADD COLUMN paused_by TEXT;
ALTER TABLE merge_queue_repos ADD COLUMN paused_by_name TEXT;
ALTER TABLE merge_queue_repos ADD COLUMN paused_hard INTEGER NOT NULL DEFAULT 0;
`

// mergeQueuePauserWorkspaceDDL is the layout-131 addition: the id of the
// workspace that paused a queue, beside its name, so a pause is known as a
// workspace's own across a rename (the queue bypass holder lets through only
// its own pause at its turn's end). IT IS ADDITIVE: the previous build's
// pause writes name no such column, and a workspace pause read back with none
// is no workspace's own.
const mergeQueuePauserWorkspaceDDL = `
ALTER TABLE merge_queue_repos ADD COLUMN paused_by_workspace TEXT;
`

// mergeQueuePausePurposeDDL is the layout-137 addition: whether a pause was
// made to land a change, and the cause of a pause the host's fault made. IT IS
// ADDITIVE: the previous build's pause writes name neither column, so a pause
// it writes reads back as not made to land, which only keeps it standing.
const mergeQueuePausePurposeDDL = `
ALTER TABLE merge_queue_repos ADD COLUMN paused_to_land INTEGER NOT NULL DEFAULT 0;
ALTER TABLE merge_queue_repos ADD COLUMN paused_cause TEXT;
`
