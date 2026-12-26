package workspacestate

import (
	"errors"
)

// THE ONE-SHOTS SUBSECTION GATHERS THE ONE-SHOTS THE USER DISPATCHED (owner
// request, 2026-11-24). A top-level one-shot the user commissions from the
// editor (`SPC TAB o', `SPC TAB O', `SPC TAB M-o') is filed by the insert that
// registers it (RegisterPlacement.OneShots) into its repository's one-shots
// subsection, created by that same insert when the repository has none. So the
// one-shot is never drawn unsectioned, and its agent is never asked to file
// itself.
//
// THE DAEMON OWNS IT, so it records no creating workspace (CreatedBy stays
// nil) and is marked instead (Subsection.OneShots). Like an agent's subsection
// it lasts only while it has a constituent: the prune every write runs
// (agentsubsections.go) removes it once its last workspace closes, is killed,
// lands, or is dragged out.
//
// A REPOSITORY HOLDS AT MOST ONE, which the unique index enforces: two
// one-shots registered at once cannot each create their own, because the
// second insert's transaction finds the first's subsection or fails on the
// index.

// OneShotsSubsectionName is the one-shots subsection's name when the daemon
// creates it. The user may rename it; it stays the one-shots subsection.
const OneShotsSubsectionName = "One-shots"

// ErrNoOneShotsSpace is a repository with no one-shots space: a built-in
// space made with the repository itself is missing. It is a broken store,
// never an ordinary answer.
var ErrNoOneShotsSpace = errors.New("wsm: the repository has no one-shots space")
