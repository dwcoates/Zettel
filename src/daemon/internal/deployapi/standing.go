package deployapi

import (
	"time"

	"zettel/daemon/internal/landingbound"
)

// THE SERVING STANDING.
//
// Every per-workspace rpc refuses before it delegates when this daemon is not
// the one serving the workspace, and the two ways that happens are both facts
// the rollout controller already holds: a workspace it TRANSFERRED AWAY during
// a handover, and a workspace a JOINING successor has been told about but has
// not adopted yet. Nothing else in the daemon knows either, so the standing is
// answered here rather than re-derived from the durable serving row — which
// says who owns the workspace but not that a handover is in flight, and
// carries no successor address for the arm that needs one.

// Standing is a workspace's serving standing on THIS daemon.
type Standing int

// The standings.
const (
	// StandingOwned is the ordinary case: this daemon serves the workspace.
	StandingOwned Standing = iota
	// StandingTransferringAway is a workspace this daemon handed to a
	// successor. The successor's address is what the arm carries.
	StandingTransferringAway
	// StandingNotYetAdopted is a workspace a joining daemon knows about from
	// the intent manifest but has not adopted yet.
	StandingNotYetAdopted
)

// String names a standing for a record.
func (s Standing) String() string {
	switch s {
	case StandingTransferringAway:
		return "transferring_away"
	case StandingNotYetAdopted:
		return "not_yet_adopted"
	default:
		return "owned"
	}
}

// DefaultAdoptionWaitBound is how long AwaitAdopted waits for a workspace a joining
// daemon has not adopted yet: the longest its transfer may first wait for
// landings to end, or a merge queue lead's finish to let go, then its adoption.
//
// TWO LANDINGS COST NO MORE THAN ONE. A transfer may have both to wait out, the
// workspace's own merge ending and another merge's landing that closes the
// workspace, but the second began before the transfer did, so they end side by
// side and the transfer waits for both by one deadline
// (merge.SuspendForTransfer).
//
// THE TRANSFER'S WAIT IS INSIDE THIS ONE, so its bound is taken from the same
// number (landingbound.Transfer): the outgoing daemon lets a workspace go only
// once a landing that is ending it has removed its worktrees, or the act its
// lead's finish carries is done, and a caller who gave
// up before that was told of a failure while the handover went as it should.
const DefaultAdoptionWaitBound = landingbound.Transfer + adoptionBound

// adoptionBound is the adoption's own share of DefaultAdoptionWaitBound.
// Measured 2026-11-16 (the 13:32 rollout, 121 workspaces): a workspace's
// adoption landed 3.3s after its transfer was announced at the median and
// 8.05s at the worst, so the bound is about 2.5 times that worst.
const adoptionBound = 20 * time.Second
