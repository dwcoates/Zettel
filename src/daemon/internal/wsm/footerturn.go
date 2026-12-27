package wsm

import (
	"context"
	"database/sql"
	"fmt"

	"zettel/shared/dlog"
)

// footerTurnDDL is the layout-282 addition: footer_turn, the open turn's record
// the footer keeps for the daemon that takes the turn over, NULL while none was
// kept. IT IS ADDITIVE: the previous build names no such column. The fresh-file
// schema appends this same text (schemareplay_test.go).
const footerTurnDDL = `
ALTER TABLE workspaces ADD COLUMN footer_turn TEXT;
`

// FooterTurnRecord answers the open turn's record kept for workspace ID, empty
// when none was. A workspace the registry does not hold is ErrNotFound.
func (s *store) FooterTurnRecord(ctx context.Context, id WorkspaceID) (string, error) {
	var record sql.NullString
	err := s.read(ctx, "daemon.wsm.footer_turn_record", dlog.Context{dlog.KeyWorkspaceID: string(id)}, func(ctx context.Context) error {
		return scanWorkspaceRow(ctx, s.q(ctx), id, "footer_turn", &record)
	})
	if err != nil {
		return "", err
	}
	return record.String, nil
}

// SetFooterTurnRecord keeps RECORD as workspace ID's open turn's.
func (s *store) SetFooterTurnRecord(ctx context.Context, id WorkspaceID, record string) error {
	return s.write(ctx, "daemon.wsm.set_footer_turn_record", dlog.Context{dlog.KeyWorkspaceID: string(id)}, func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE workspaces SET footer_turn = ? WHERE id = ?`, record, id)
		if err != nil {
			return err
		}
		return requireOneRow(res, fmt.Sprintf("wsm: workspace %s", id))
	})
}
