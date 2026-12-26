package wsm

// deletedTerminalDDL is the layout-278 step: the session ending "deleted",
// which refused ever bringing the session back, is gone, and a row that holds
// it now reads "killed". Its detail and its instant stand as they were, and
// the session can be brought back as any killed one.
const deletedTerminalDDL = `
UPDATE sessions SET terminal_kind = 'killed' WHERE terminal_kind = 'deleted';
`
