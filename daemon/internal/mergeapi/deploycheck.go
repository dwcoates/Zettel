package mergeapi

import (
	"fmt"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/deploystate"
)

const (
	// ArmNotMergeQueueLead refuses a decision from a workspace that is not the
	// intake of a chain whose check is owed.
	ArmNotMergeQueueLead = "not_merge_queue_lead"
	// ArmNoEscalationHeld refuses a release of an escalation's hold when no
	// escalation holds the queue.
	ArmNoEscalationHeld = "no_escalation_held"
	// ArmRemediationBoundReached is DEPRECATED and never answered
	// (2026-11-20): it refused a dispatch once the chain deployed as many
	// remediations in a row as its repository allowed. No dispatch is refused
	// for what its deploy holds now (dispatch.go). It stays named because the
	// protobuf still declares its arm.
	ArmRemediationBoundReached = "remediation_bound_reached"
	// ArmProblemsUnowned is DEPRECATED and never answered (2026-11-19): it
	// refused an approval while the check's window held a group no one owned.
	// The lead alone decides an approval now. It stays named because the
	// protobuf still declares its arm.
	ArmProblemsUnowned = "problems_unowned"
	// ArmProblemsRecurring is DEPRECATED and never answered (2026-11-20): it
	// refused a dispatch while the check's window held a group that came back
	// after more than five of its fixes deployed. It stays named because the
	// protobuf still declares its arm.
	ArmProblemsRecurring = "problems_recurring"
	// ArmUnknownRaceFinding refuses a decision naming a queue race finding
	// its repository does not hold (DeployProblem.RaceFindings); its
	// `finding` field names the first.
	ArmUnknownRaceFinding = "unknown_race_finding"
)

// DeployCheckDecision is what an intake decided of a deploy.
type DeployCheckDecision int

const (
	// DeployCheckApprove passes the deploy: the queue advances.
	DeployCheckApprove DeployCheckDecision = iota + 1
	// DeployCheckEscalate puts the deploy before the user, and the queue
	// advances.
	DeployCheckEscalate
	// DeployCheckDispatch hands the problems the deploy caused to a
	// remediation workspace; the queue stays held.
	DeployCheckDispatch
)

// String names the decision in records.
func (d DeployCheckDecision) String() string {
	switch d {
	case DeployCheckApprove:
		return "approve"
	case DeployCheckEscalate:
		return "escalate"
	case DeployCheckDispatch:
		return "dispatch"
	}
	return fmt.Sprintf("DeployCheckDecision(%d)", int(d))
}

// DeployProblem is one problem a deploy caused, as the intake states it
// (zettel.v1.DeployProblem).
type DeployProblem struct {
	Statement string
	Evidence  []string
	// RaceFindings are the queue race findings the problem is
	// (racefindings.go), empty for a problem the deploy's logs show.
	RaceFindings []deploystate.RaceFindingRef `json:"race_findings,omitempty"`
}

// Decision is an intake's decision on the deploy its chain owes a check of
// (zettel.v1.UpdateMergeQueueDeployCheck).
type Decision struct {
	Kind    DeployCheckDecision
	Summary string
	// Problems are a dispatch's or an escalation's findings, with their
	// evidence.
	Problems []DeployProblem
}

// CheckStage is where an owed deploy check stands.
type CheckStage int

const (
	// CheckRollingOut: the deploy still rolls out; the lead is not told.
	CheckRollingOut CheckStage = iota + 1
	// CheckAssessing: the lead is checking the deploy.
	CheckAssessing
	// CheckFixing: the lead fixes what it dispatched to itself.
	CheckFixing
	// CheckEscalated: the check waits on the user's escalation.
	CheckEscalated
)

// OwedDeployCheck is the deploy check a queue waits on.
type OwedDeployCheck struct {
	// Repository is the registered repository whose queue it holds.
	Repository ids.RepoID
	// Stage is where the check stands.
	Stage CheckStage
	// Lead is the repository's merge queue lead, empty only while the
	// repository's first check rolls out, before the lead is made.
	Lead ids.WorkspaceID
	// InARow is how many remediations the chain deployed so far.
	InARow int
}
