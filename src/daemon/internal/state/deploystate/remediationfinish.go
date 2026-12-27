package deploystate

import (
	"errors"
	"time"

	"zettel/daemon/internal/state/mergestate"
	"zettel/shared/ids"
)

// RemediationStep is where a remediation workspace's finish stands.
type RemediationStep string

const (
	// RemediationGating: the full gate runs on the workspace's branch,
	// rebased onto the main branch.
	RemediationGating RemediationStep = "gating"
	// RemediationFixing: the gate failed and the workspace was resumed with
	// the failures; its next finish gates again.
	RemediationFixing RemediationStep = "fixing"
	// RemediationLanding: the gate passed and the branch is landing directly
	// on the main branch.
	RemediationLanding RemediationStep = "landing"
	// RemediationDeploying: the branch landed and the deploy is starting; the
	// deploy owes the chain's next check.
	RemediationDeploying RemediationStep = "deploying"
	// RemediationDeployed: the deploy began and owes the chain's next check.
	// The row stays until the chain ends, so the intake's brief names what
	// the chain's fixes landed; a restored workspace's next finish gates
	// again from it.
	RemediationDeployed RemediationStep = "deployed"
)

// Valid reports whether the step is one of the four.
func (s RemediationStep) Valid() bool {
	switch s {
	case RemediationGating, RemediationFixing, RemediationLanding, RemediationDeploying, RemediationDeployed:
		return true
	}
	return false
}

// RemediationFinish is one remediation workspace's finish.
type RemediationFinish struct {
	// Workspace is the remediation workspace finishing.
	Workspace ids.WorkspaceID
	// Repo is the queue whose check the remediation answers.
	Repo mergestate.RepoKey
	// Step is where the finish stands, and StepAt when it got there.
	Step   RemediationStep
	StepAt time.Time
	// GateRounds counts the gates that failed and resumed the workspace.
	GateRounds int
	// Version is how the landing moves the repository's version, nil when
	// the repository versions nothing.
	Version *mergestate.VersionIncrement
	// StartedAt is the first finish's instant.
	StartedAt time.Time
	// LandingStartedAt is when the landing under way began: the first
	// finish's instant, and a restored workspace's own finish's after each
	// deploy. A finish sent back to fix is the same landing. The lead's bubble
	// of the landing is keyed by it (internal/merge/leadbubble.go).
	LandingStartedAt time.Time
	// LandedHead is the main branch's head the last landing made, empty
	// before one; LandedPaths every path the workspace's landings changed.
	LandedHead string
	// GatedHead is the commit the finish's full gate passed on, which its
	// landing lands without running the suite again (tools/deploy/land-direct.sh
	// --gated-at); empty until a gate passes.
	GatedHead   string
	LandedPaths []string
	// ServesEscalation is whether the finish settles an escalated check:
	// it outlives its chain until its own deploy. A finish of a fix
	// dispatched for a check is its chain's, kept until the chain ends, so
	// the next check's brief names what it landed. It is the check's at the
	// finish's start, never its workspace's: the merge queue lead does both.
	ServesEscalation bool
	// SentBack is the brief the finish's failed step sent its lead back to work
	// with, recorded in the write that moved the finish to fixing
	// (SendRemediationBack), so whoever finds the finish there can bring that
	// turn on. Nil when no brief sent it back since its last gate began, and at
	// fixing only in a row an older build wrote.
	SentBack *FixerTurn
	// Covered is whether a deploy committed over the finish's landing while
	// it deploys (CoverDeployingLandings): only that deploy's check takes the
	// finish's hold on (OweDeployCheck). Every landing clears it.
	Covered bool
}

// ErrRemediationFinishing refuses a finish of a remediation workspace whose
// finish is already gating, landing or deploying.
var ErrRemediationFinishing = errors.New("wsm: the remediation workspace's finish is already running")

// DeployCheckHold is everything that may hold a queue for its deploy
// lead, read together: the check its last deploy owes, nil for none,
// every remediation finish of the queue, oldest first, and its landed merge
// still deploying, nil for none.
type DeployCheckHold struct {
	DeployCheck *DeployCheck
	Finishes    []RemediationFinish
	Deploying   *DeployingMerge
}
