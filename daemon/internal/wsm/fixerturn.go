package wsm

import "errors"

// mediationFixerTurnDDL is the layout-166 addition: the latest brief the
// daemon gave the fixer a check's fix is dispatched to (DeployCheck.FixerTurn),
// so the check waits on that turn and is escalated when it ends with no fix
// under way (owner ruling, 2026-11-17), across restarts. IT IS ADDITIVE:
// defaulted columns the previous build never names.
const mediationFixerTurnDDL = `
ALTER TABLE merge_queue_repos ADD COLUMN mediation_fixer_turn TEXT NOT NULL DEFAULT '';
ALTER TABLE merge_queue_repos ADD COLUMN mediation_fixer_brief TEXT NOT NULL DEFAULT '';
ALTER TABLE merge_queue_repos ADD COLUMN mediation_fixer_origin INTEGER NOT NULL DEFAULT 0;
`

// FixerTurn is one brief the daemon gave a dispatched fixer: the turn it
// was submitted as, its text, and its prompt origin (the contract's
// conversation.v1.PromptOrigin value), so a turn a restart cut before it
// reached the queue is submitted again as it was.
type FixerTurn struct {
	ID     TurnID
	Brief  string
	Origin int32
}

// valid refuses a brief with no turn or no text.
func (t FixerTurn) valid() error {
	if t.ID == "" || t.Brief == "" {
		return errors.New("wsm: a fixer's brief names its turn and its text")
	}
	return nil
}
