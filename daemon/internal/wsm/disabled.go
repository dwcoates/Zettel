package wsm

import (
	"context"
	"database/sql"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/sqlrows"
)

// disabledDDL is the layout-267 addition: when a workspace was disabled, NULL
// while it is enabled. IT IS ADDITIVE: the previous build neither reads nor
// writes the column.
const disabledDDL = `
ALTER TABLE workspaces ADD COLUMN disabled_at INTEGER;
`

// Disabled reports whether the workspace is disabled: it accepts no prompt
// and runs no session until it is enabled (zettel.v1.SetWorkspaceDisabled).
func (w Workspace) Disabled() bool { return w.DisabledAt != nil }

// SetDisabled records a workspace disabled as of AT, or enabled. Disabling one
// already disabled keeps the instant it was first disabled at. An unknown
// workspace is refused (ErrNotFound).
func (s *store) SetDisabled(ctx context.Context, id WorkspaceID, disabled bool, at time.Time) error {
	return s.write(ctx, "daemon.wsm.set_disabled", dlog.Context{dlog.KeyWorkspaceID: string(id), "disabled": disabled}, func(ctx context.Context, tx *sql.Tx) error {
		var since sql.NullInt64
		if err := scanWorkspaceRow(ctx, tx, id, "disabled_at", &since); err != nil {
			return err
		}
		switch {
		case !disabled:
			since = sql.NullInt64{}
		case !since.Valid:
			since = sql.NullInt64{Int64: sqlrows.Nanos(at), Valid: true}
		}
		if err := updateWorkspaceColumns(ctx, tx, id, workspaceColumn{"disabled_at", since}); err != nil {
			return err
		}
		// ITS MERGES' SLOTS MOVE WITH IT: a disabled workspace's merge waits
		// and never heads (mergeSlotsOf).
		queues, err := queuesOf(ctx, tx, id)
		if err != nil {
			return err
		}
		for _, key := range queues {
			if err := restampMergeSlots(ctx, tx, key, at); err != nil {
				return err
			}
		}
		return nil
	})
}

// queuesOf answers every queue a merge of workspace ID stands in.
func queuesOf(ctx context.Context, tx *sql.Tx, id WorkspaceID) ([]RepoKey, error) {
	rows, err := tx.QueryContext(ctx, `SELECT repo_key FROM merge_queue WHERE workspace_id = ?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RepoKey
	for rows.Next() {
		var key RepoKey
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		out = append(out, key)
	}
	return out, rows.Err()
}
