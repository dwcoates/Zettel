//go:build integration

package integration

// relaunchTurn is the ONE turn a stored conversation holds in these tests: the
// delivered prompt and the settled answer, which are the two bubbles the
// conversation must still be drawing once a later daemon or session reads it
// back.
const (
	relaunchTurnID = "turn-relaunch"
	relaunchPrompt = "what did we decide"
	relaunchAnswer = "we decided to rehydrate"
)
