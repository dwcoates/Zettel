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
	return s.write(ctx, "daemon.wsm.set_disabled", dlog.Context{"workspace": string(id), "disabled": disabled}, func(ctx context.Context, tx *sql.Tx) error {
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
		return updateWorkspaceColumns(ctx, tx, id, workspaceColumn{"disabled_at", since})
	})
}
