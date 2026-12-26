package wsm

import (
	"context"
	"database/sql"

	"zettel/daemon/internal/dlog"
)

// A PROMPT'S PASS OF A COLD GATE IS SPENT ONCE, ACROSS DAEMONS. A prompt an
// agent sent passes the gate it waits at by one compaction
// (promptqueue/gatepass.go). A compaction that began and failed is never made
// again for that prompt, whichever daemon serves the workspace next, so the
// failure is recorded on the prompt's own row: its arrival wait, or its hold
// when it is a workspace's create prompt. The mark goes with the row.

// gatePassSpentDDL is the layout-275 addition.
const gatePassSpentDDL = `
ALTER TABLE arrival_waits ADD COLUMN gate_pass_spent INTEGER NOT NULL DEFAULT 0;
ALTER TABLE held_prompts ADD COLUMN gate_pass_spent INTEGER NOT NULL DEFAULT 0;
`

// SpendGatePasses implements DB. A turn delivered or dropped meanwhile has no
// row, and needs no mark.
func (s *store) SpendGatePasses(ctx context.Context, turns []TurnID) error {
	names := make([]string, 0, len(turns))
	for _, turn := range turns {
		names = append(names, string(turn))
	}
	return s.write(ctx, "daemon.wsm.spend_gate_passes", dlog.Context{"turns": names}, func(ctx context.Context, tx *sql.Tx) error {
		for _, turn := range turns {
			for _, update := range []string{
				`UPDATE arrival_waits SET gate_pass_spent = 1 WHERE turn_id = ?`,
				`UPDATE held_prompts SET gate_pass_spent = 1 WHERE turn_id = ?`,
			} {
				if _, err := tx.ExecContext(ctx, update, turn); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
