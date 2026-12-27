// Package landingbound holds how long a landing's end, and a transfer, may take: the numbers the
// merge queue waits by, and every wait that encloses one is derived from.
//
// THE NUMBERS LIVE IN ONE LEAF PACKAGE because two packages that never import
// each other need them. A handover's transfer waits for a landing to end
// (merge.SuspendForTransfer), and a caller of the joining daemon waits for that
// transfer and the adoption after it (rollout.AwaitAdopted). Written down
// twice, the caller's bound stayed at 20s while the wait inside it grew to 22s.
package landingbound

import "time"

const (
	// GitStop bounds one git command of a merge (merge.MergeGitStopBound,
	// which says why it is this long).
	GitStop = 10 * time.Second

	// TerminalDrain bounds a merge's terminal writes to the store
	// (merge.TerminalDrainBound, which says why it is this long).
	TerminalDrain = 2 * time.Second

	// Worktrees is how many worktrees a landing removes at most: its own
	// workspace's, and that of the other workspace it closes.
	Worktrees = 2

	// End bounds a landing's end: git's bound for each worktree it removes,
	// and the drain's for the store.
	End = Worktrees*GitStop + TerminalDrain

	// LandDirect bounds the wait for the script of a merge queue lead's landing
	// (merge/landingscript.go, which says why it is this long).
	LandDirect = 16 * time.Second

	// FinishStore bounds one act of a lead's finish that writes the store and
	// redraws the queue (merge/finishrun.go, which says why it is this long).
	FinishStore = 10 * time.Second

	// FinishCarry bounds the longest act a merge queue lead's finish carries
	// whole while its workspace's transfer waits: its landing, whose script is
	// waited for and then recorded.
	FinishCarry = LandDirect + FinishStore

	// Transfer bounds what a transfer waits for before its workspace leaves:
	// the longer of a landing's end and a lead's finish letting go, its act
	// carried and then the time a cut run has to let go.
	Transfer = max(End, FinishCarry+TerminalDrain)
)
