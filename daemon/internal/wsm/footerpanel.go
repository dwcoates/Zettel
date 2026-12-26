package wsm

import (
	"context"
	"database/sql"
	"fmt"

	"zettel/daemon/internal/dlog"
)

// footerPanelDDL is the layout-277 addition: footer_panel, what the
// workspace's reader has open in the footer, NULL while no page has told. IT IS
// ADDITIVE: the previous build names no such column. The fresh-file schema
// appends this same text (schemareplay_test.go).
const footerPanelDDL = `
ALTER TABLE workspaces ADD COLUMN footer_panel TEXT;
`

// FooterPanel answers what workspace ID's reader has open in the footer,
// FooterPanelNeverTold while no page has said. A workspace the registry does
// not hold is ErrNotFound.
func (s *store) FooterPanel(ctx context.Context, id WorkspaceID) (FooterPanel, error) {
	var panel sql.NullString
	err := s.read(ctx, "daemon.wsm.footer_panel", dlog.Context{dlog.KeyWorkspaceID: string(id)}, func(ctx context.Context) error {
		return scanWorkspaceRow(ctx, s.q(ctx), id, "footer_panel", &panel)
	})
	if err != nil {
		return FooterPanelNeverTold, err
	}
	return FooterPanel(panel.String), nil
}

// SetFooterPanel records PANEL as what workspace ID's reader has open in the
// footer. A choice no page can tell is a defect in the caller: refused, logged
// here, and the choice left as it was.
func (s *store) SetFooterPanel(ctx context.Context, id WorkspaceID, panel FooterPanel) error {
	const op = "daemon.wsm.set_footer_panel"
	fields := dlog.Context{dlog.KeyWorkspaceID: string(id), "panel": string(panel)}
	if !panel.Tellable() {
		err := fmt.Errorf("wsm: %q is no footer panel a page can tell", panel)
		s.log.Error(op, "refused a footer panel no page can tell", withError(fields, err))
		return err
	}
	return s.write(ctx, op, fields, func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE workspaces SET footer_panel = ? WHERE id = ?`, string(panel), id)
		if err != nil {
			return err
		}
		return requireOneRow(res, fmt.Sprintf("wsm: workspace %s", id))
	})
}
