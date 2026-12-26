package deploystate

import (
	"time"

	"zettel/daemon/internal/ids"
)

// DeployCheck is the deploy check a repository owes.
type DeployCheck struct {
	// DeployEnding is how the checked deploy ended (RecordDeployCheckEnding),
	// empty while it has not, or for a check owed before endings were kept.
	DeployEnding DeployEnding
	// OwedAt is the deploy's start, the identity of this deploy check.
	OwedAt time.Time
	// LandingStartedAt is when the landing this deploy belongs to began: the
	// earliest start of the queue's merges still running as the deploy
	// began, since a landing logs from its merge on (owner ruling,
	// 2026-11-16), or the deploy's own start when none was running (a direct
	// landing, a crash). The merge queue lead's window opens here, and the
	// production checks' span between landings closes here (owner ruling,
	// 2026-11-23).
	LandingStartedAt time.Time
	// PromptedAt is when the lead was told of it; nil while it has not
	// been.
	PromptedAt *time.Time
	// Turn is the lead's turn it was told in, set with PromptedAt: the
	// turn whose end, with the deploy check still owed, is a deploy check the
	// lead decided nothing about.
	Turn ids.TurnID
	// Version is the build the deploy installed, as its version names it;
	// empty when the deploy named none.
	Version string
	// ChainStartedAt is when the CHAIN this deploy check belongs to began: the
	// deploy whose deploy check no earlier one was owed beside. A deploy check a
	// newer deploy replaces hands its chain on, so the chain lasts until the
	// queue advances, however many deploys remediated in between.
	ChainStartedAt time.Time
	// ChainRedeploys is how many deploy checks of the chain were replaced while
	// a fix was dispatched for them: the remediations deployed in a row
	// before the queue advanced.
	ChainRedeploys int
	// Dispatched reports that the repository's merge queue lead dispatched a
	// fix of THIS deploy check's deploy to itself: it is at work, and the queue
	// starts no new work until its fix's deploy replaces this deploy check.
	Dispatched bool
	// LastDispatchedAt is when the chain's last fix was dispatched, nil
	// before its first: each remediation is measured from it to the check
	// that ends it.
	LastDispatchedAt *time.Time
	// EscalationBrief is what the check was escalated with: set when it is
	// escalated, which holds the queue until the lead's fix deploys or
	// the user releases it (owner ruling, 2026-11-16), and EscalationTold
	// whether the escalation reached the lead and the user. Empty and
	// false while the check is not escalated.
	EscalationBrief string
	EscalationTold  bool
	// FixerTurn is the latest brief the daemon gave the dispatched fixer:
	// set with the dispatch, and again by each brief after it (a failed
	// gate's). Zero while no fix is dispatched, and on a dispatch an earlier
	// build recorded.
	FixerTurn FixerTurn
	// Resumed reports that the lead's turn on this deploy check ended once
	// deciding nothing, and it was resumed in Turn to decide it (owner
	// ruling, 2026-11-16): a second such end is the lead's fault.
	Resumed bool
}

// Escalated reports whether the check was escalated: it holds the queue for
// the user, and the lead decides it no more.
func (m DeployCheck) Escalated() bool { return m.EscalationBrief != "" }

// ReplacedDeployCheck is a deploy check a newer deploy replaced
// (Store.OweDeployCheck), and whether the fix dispatched for it carries on into
// the newer deploy's deploy check: true when the newer deploy is not that fix's.
type ReplacedDeployCheck struct {
	DeployCheck
	DispatchCarried bool
}

// Prompted reports whether the lead was told of this deploy check.
func (m DeployCheck) Prompted() bool { return m.PromptedAt != nil }

// DeployCheckRelease is what a check's release did: whether it released the
// check, and the landed merge still deploying it ended with it, nil for none.
type DeployCheckRelease struct {
	Released  bool
	Deploying *DeployingMerge
}
