package mergeapi

import (
	"fmt"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
	frontendv1 "zettel/proto/frontend/v1"
)

// TurnSpent is what one main turn of a workspace spent, as the footer's token
// accounting tallied it at the turn's terminal: every agent the turn ran,
// subagents included.
type TurnSpent struct {
	// Turn is the turn that ended.
	Turn ids.TurnID
	// StartedAt is when the turn was accepted; zero when the footer never
	// saw it start (it began under an earlier daemon).
	StartedAt time.Time
	// FreshInput is the input the prompt cache did not serve, cache writes
	// included; CacheRead the input it served; Output every generated
	// token, thinking included.
	FreshInput, CacheRead, Output uint64
}

// DeployCheckHold is a queue's hold for its deploy check.
type DeployCheckHold struct {
	// Since is when the hold began, zero when it is not known.
	Since time.Time
}

// MergeQueue is one repository's merge queue as the roster draws it. It is
// stated whole on every change, so nothing a queue no longer says can linger
// in the roster.
type MergeQueue struct {
	// Repository is the registered repository whose queue this is, empty
	// for a queue no registered repository keys. It places the queue's
	// header, its pause included, in that repository's merge queue space
	// whether or not any merge stands on the queue.
	Repository ids.RepoID
	// Pause is the queue's standing pause, nil while it runs. A row whose
	// merge is on a paused queue carries the `merge_paused` marker beside its
	// merge indicator (frontend.v1.RosterRowMergePaused), and the queue's
	// space header draws it (frontend.v1.RosterOpenRowSpaceMergeQueuePaused).
	Pause *mergestate.MergeQueuePause
	// DeployCheck is the queue's hold for its deploy check, nil while none
	// holds it: from a deploy's start until the merge queue lead approves a
	// deploy, a remediation's finish included (merge.deployHold). It is drawn
	// as the queue's pause by its deploy check
	// (frontend.v1.RosterMergeQueuePauserDeployCheck)
	// and marks its rows as Pause does; a real Pause is drawn over it.
	DeployCheck *DeployCheckHold
	// Workspaces are the workspaces with a row on the queue, in queue order:
	// the queue a `merging` or `merge_queued` row's own merge is on.
	Workspaces []ids.WorkspaceID
	// Line is the merges IN LINE, front first: the running merge (when one
	// runs) first, then every waiting merge in the order it will run --
	// Workspaces less the merges only requested. The queue's space draws an
	// admitted merge at active work and every other one waiting at its place
	// (frontend.v1.RosterRowQueue).
	Line []QueueEntry
	// Remediating are the merges OUT OF LINE (owner rulings, 2026-10-31 and
	// 2026-11-11), in the order they stepped aside, each carrying the repair
	// slot it holds or awaits (QueueEntry.Repair): each drawn in the queue's
	// space at active work, as that repair (frontend.v1.RosterRowQueueActive).
	Remediating []QueueEntry
	// Mediation is the deploy check the queue waits on, nil while no
	// deploy owes one: the queue's space header says what it is at
	// (frontend.v1.RosterOpenRowSpaceMergeQueueDeploy) and releases its
	// escalation (frontend.v1.RosterOpenRowSpaceMergeQueueEscalation).
	Mediation *QueueDeployCheck
	// Deploying is the queue's landed merge whose deploy's check is still
	// owed, nil while none stands. It is drawn nowhere in the queue: it stands
	// under Recently Merged, and the header says what its deploy is at. It
	// holds the queue's head from its landing's teardown (merge.deployHold),
	// so no merge in line is admitted beside it.
	Deploying *QueueEntry
	// Landed are the merges of the queue's landed batches: the queue's header
	// counts each from its landing, though its workspace records it only as it
	// concludes.
	Landed []LandedMerge
	// Mediators are the queue's batches' mediators still to be closed: each
	// belongs to a batch that stands, or to a landed one whose deploy's check
	// is owed. The queue's space draws them, and no other workspace of its
	// lead's.
	Mediators []ids.WorkspaceID
}

// LandedMerge is a merge that landed with its batch, and when.
type LandedMerge struct {
	Workspace ids.WorkspaceID
	At        time.Time
}

// LineWorkspaces answers the workspace each merge in line runs in, front
// first.
func (q MergeQueue) LineWorkspaces() []ids.WorkspaceID {
	out := make([]ids.WorkspaceID, 0, len(q.Line))
	for _, entry := range q.Line {
		out = append(out, entry.Workspace)
	}
	return out
}

// GithubQueueEntry is one workspace standing in a GitHub merge queue through
// the pull request it owns.
type GithubQueueEntry struct {
	Workspace ids.WorkspaceID
	// Place is the pull request's 1-based place in its GitHub queue; Total
	// the queue's length, every pull request included.
	Place, Total int
}

// OffQueueEntry is one merge off its queue, as its repository's merge queue
// space draws it.
type OffQueueEntry struct {
	// Workspace is the merge's own workspace: what its requeue and discard
	// controls name, what a click on its name selects, and the workspace
	// whose repository places it.
	Workspace ids.WorkspaceID
}

// QueueRepair is what a merge out of line for a repair is doing.
type QueueRepair int

const (
	// QueueRepairNone is a merge in line: it stands at no repair.
	QueueRepairNone QueueRepair = iota
	// QueueRepairFixingTests is the merge fixing its failing tests.
	QueueRepairFixingTests
	// QueueRepairResolvingConflicts is a merge resolving its rebase's
	// conflicts.
	QueueRepairResolvingConflicts
	// QueueRepairWaiting is a merge waiting for the merge fixing its tests to
	// end before it fixes its own.
	QueueRepairWaiting
)

// QueueEntry is one merge in line, as its repository's merge queue space
// draws it.
type QueueEntry struct {
	// Workspace is the workspace landing its own branch, which a click on the
	// merge selects. The roster reads its merge facts.
	Workspace ids.WorkspaceID
	// Admitted reports that the merge's run was admitted: it is being worked
	// on rather than waiting.
	Admitted bool
	// Repair is what a merge out of line is doing (MergeQueue.Remediating),
	// QueueRepairNone for one in line.
	Repair QueueRepair
	// Batch is where the batch the merge is in stands, BatchNone for a merge in
	// none. A batch's merges run one after another and land together, so each is
	// drawn at its batch's work, whichever of them runs.
	Batch BatchStep
	// Mediator is the workspace that repairs the batch the merge is in, whose row
	// stands for the batch and holds its merges' rows. Empty for a merge in no
	// batch, in a landed one, or in one with no mediator.
	Mediator ids.WorkspaceID
	// Stages are the merge's stages so far, read from its ledger, as the
	// row's detail panel draws them (frontend.v1.RosterRowDetail.merge_stages).
	// Only a merge at active work carries them.
	Stages []*frontendv1.RosterRowDetailMergeStage
}

// BatchStep is where a batch of merges landed together stands.
type BatchStep int

const (
	// BatchNone is no batch.
	BatchNone BatchStep = iota
	// BatchRunning: it is at the head, and stands at the step of the merge of it
	// that runs.
	BatchRunning
	// BatchFixingTests: its tests are being fixed while others run.
	BatchFixingTests
	// BatchWaiting: nothing of it is at work, and it takes more merges unless its
	// tests passed.
	BatchWaiting
	// BatchRebasing: its merges are rebased while another batch holds the head.
	BatchRebasing
	// BatchResolvingConflicts: a conflict met rebasing it so is being resolved.
	BatchResolvingConflicts
	// BatchLanded: it landed, and its merges wait to conclude one by one.
	BatchLanded
)

// QueueDeployCheck is a deploy check a queue waits on: the repository whose
// queue it holds, where the check stands, and the workspaces at work on it.
type QueueDeployCheck struct {
	Repo  ids.RepoID
	Stage MediationStage
	// Lead is the repository's merge queue lead, the label's target at
	// every stage; empty only while the repository's first check rolls out,
	// before the lead is made.
	Lead ids.WorkspaceID
}

// MediationStage is where a deploy check stands, as its label draws it.
type MediationStage int

const (
	// MediationWaiting: a deploy rolls out, a landing's or a landed fix's
	// (`HOT-LOADING LEARN`).
	MediationWaiting MediationStage = iota + 1
	// MediationChecking: the lead checks it (`ASSESSING LEARN HEALTH`).
	MediationChecking
	// MediationFixing: the lead fixes it, or what its own finish's gate
	// failed on (`FIXING LEARN`).
	MediationFixing
	// MediationTesting: the lead's finished fix runs its full gate and
	// lands while the lead stands by (`TESTING LEARN FIXES`).
	MediationTesting
	// MediationEscalated: the check was escalated, and the queue waits on the
	// user until the lead's fix deploys and is approved or the user
	// releases the hold (`LEARN NEEDS YOU`).
	MediationEscalated
)

// QueueOfferAnswer is the user's answer to the merge-queue question
// (zettel.v1.AnswerMergeQueueOfferRequest's decision arms).
type QueueOfferAnswer int

// The answers. The zero value is no answer, so an answer left unset is never
// read as one of them.
const (
	// QueueOfferEvict takes the merge out of the queue.
	QueueOfferEvict QueueOfferAnswer = iota + 1
	// QueueOfferPrioritize moves the merge to the front of the merges waiting.
	QueueOfferPrioritize
	// QueueOfferCancel leaves the queue as it is.
	QueueOfferCancel
)

// String names the answer in log records.
func (a QueueOfferAnswer) String() string {
	switch a {
	case QueueOfferEvict:
		return "evict"
	case QueueOfferPrioritize:
		return "prioritize"
	case QueueOfferCancel:
		return "cancel"
	}
	return fmt.Sprintf("QueueOfferAnswer(%d)", int(a))
}

// Request is one merge request: the REQUESTING workspace, which the merge
// runs in, and the SOURCE, which is what it lands.
type Request struct {
	// Workspace is the requester.
	Workspace ids.WorkspaceID
	// Source is what the requester merges.
	Source mergestate.MergeSource
	// By says who asked, which decides whether the admission may displace the
	// requester's turn in flight (see Requester).
	By Requester
	// Asker is the workspace whose agent asked, set exactly when By is
	// RequestedByAgent (zettel.v1.WorkspaceRequesterWorkspace). An
	// in-place merge lands only on the ask of the workspace itself, of its
	// owner, of the workspace it lands into, or of the user (checkAsker).
	Asker ids.WorkspaceID
	// OneShot ANNOUNCES the requester a one-shot: its own branch merges in
	// place once the requesting turn ends and the requester closes once it
	// lands, and the request marks the requester a one-shot on its creation
	// job (workspacestate.CreationJob.OneShot), the fact every surface draws a one-shot
	// from. It is legal on an in-place own-branch source that does not keep
	// the requester open, alone.
	OneShot bool
	// PlaceBehind names the merge, as the queue lists it (QueueMember.Name),
	// this one is put in line directly behind (mergestate.MergeSource.Behind); ""
	// places it at the back or, with Source.Front, at the front. The named
	// merge must stand in the requester's queue when it is asked.
	PlaceBehind string
}

// Requester names who asked for a merge.
//
// IT DECIDES WHEN THE MERGE IS PUT IN LINE AND WHETHER ITS ADMISSION MAY
// DISPLACE THE WORKSPACE'S TURN. A merge an AGENT asks for (the command-file
// ingress, which is what a turn writes to) is put in line only once the
// requesting workspace's turn in flight has ended -- nothing about it reaches
// any client before that (owner, 2026-09-29) -- and it never displaces
// anything: ending the turn in flight would kill the very turn that asked
// (2026-09-28, prompt-bubble-height: "the turn was interrupted"). A merge the
// USER asks for (MergeWorkspace, from Emacs or the webapp) has no requesting
// turn: it is put in line at once, and its admission takes the session away
// from the turn in flight, which is captured, ended unforced and resubmitted
// at the lease's release.
type Requester int

const (
	// RequestedByAgent is a merge an agent's turn asked for over the agent
	// API (zettel.v1.WorkspaceRequesterWorkspace). It is the zero value on purpose: a merge whose
	// requester is not known (one the boot recovery put back) never
	// displaces anything either.
	RequestedByAgent Requester = iota
	// RequestedByUser is a merge the user asked for
	// (zettel.v1.WorkspaceRequesterUser).
	RequestedByUser
)

// Pauser is who asked for a pause: the user, or the agent of the workspace
// Asker names.
type Pauser struct {
	By Requester
	// Asker is the asking workspace; empty for the user.
	Asker ids.WorkspaceID
	// ToLand marks a pause made to land a change
	// (zettel.v1.UpdateMergeQueuePause.to_land), the only pause the queue
	// bypass holder's end-of-turn let-through lifts (ResumeOwnPause).
	ToLand bool
}

// String names a requester for the log record.
func (r Requester) String() string {
	if r == RequestedByUser {
		return "user"
	}
	return "agent"
}

// RepositoryScope names WHICH repository's merge queue a pause or a resume
// addresses. It is the daemon-side spelling of the optional
// workspace.v1.RepositoryRef the request carries, so merge never imports the
// wire types: nil means every repository (the unset ref), and a value is
// resolved against the registry, which is what makes an unknown ref a refusal
// rather than a pause of a queue nobody has.
type RepositoryScope struct {
	// ID is the daemon-minted repository id the ref carried, empty when the
	// ref named only a dir.
	ID ids.RepoID
	// Dir is the repository's common dir the ref carried, empty when the ref
	// named only an id.
	Dir string
}

// Ending is how a merge ended, for its handback and its resolved banner.
// THE KIND IS THE END; Summary is its one-line account, and Branch is the
// workspace's branch the merge was asked for.
type Ending struct {
	Kind    EndingKind
	Summary string
	Branch  string
	// MergedInto is the branch a landing merged the source into, empty for
	// every end that merged nothing (a branch already on its target among
	// them). The resolved banner says it in place of Summary.
	MergedInto string
	// Deploy is what became of a landing's deploy: the report of a landing
	// the deploy was told of is owed until that deploy has run.
	Deploy LandingDeploy
	// Cause is why an abandoned merge left the queue, empty for every other
	// end.
	Cause AbandonCause
}

// Released reports whether the outcome is a merge the user or the operator
// RELEASED themselves (an evict, a dequeue), queued or running. NOBODY IS TOLD OF IT (2026-11-17): whoever released it already
// knows, and its bubble already shows the abandoned terminal, so it hands no
// report back to its requester and raises no resolved banner.
func (o Ending) Released() bool {
	return o.Kind == EndingAbandoned && o.Cause.Releases()
}

// LandingDeploy names what a deploy did about the runtime's rollout.
type LandingDeploy int

const (
	// LandingNotDeployed is a deploy whose end rolls nothing out: it failed,
	// or its deploy hook asked for no rollout.
	LandingNotDeployed LandingDeploy = iota
	// LandingDeployOwed is a deploy whose deploy hook asked for the rollout
	// of its landing (RollOutLanding): its report waits until the build that
	// carries it runs.
	LandingDeployOwed
	// LandingRolloutsHeld is a deploy whose repository's deploy stage is
	// held, so its deploy hook was skipped.
	LandingRolloutsHeld
	// LandingHoldUnread is a deploy whose repository's hold could not be
	// read, so its deploy hook was not run.
	LandingHoldUnread
)

// EndingKind names how a merge ended.
type EndingKind int

const (
	// EndingLanded is a merge whose branch landed on its target.
	EndingLanded EndingKind = iota
	// EndingFailed is a merge that ran and gave up; its workspace is left
	// open where it stopped.
	EndingFailed
	// EndingAbandoned is a merge taken off the queue before it ran.
	EndingAbandoned
)

// MergeEnd is the kind's resolved banner end. A kind outside the three is a
// defect in the caller, and panics.
func (k EndingKind) MergeEnd() MergeEnd {
	switch k {
	case EndingLanded:
		return MergeLanded
	case EndingFailed:
		return MergeFailed
	case EndingAbandoned:
		return MergeAbandoned
	}
	panic(fmt.Sprintf("merge: no banner end for %s", k))
}

// BannerLine is the outcome's line on its resolved desktop banner: where a
// landing merged the source, and Summary for every other end.
func (o Ending) BannerLine() string {
	if o.MergedInto != "" {
		return "Merged into " + o.MergedInto
	}
	return o.Summary
}

// String names the kind for the log record.
func (k EndingKind) String() string {
	switch k {
	case EndingLanded:
		return "landed"
	case EndingFailed:
		return "failed"
	case EndingAbandoned:
		return "abandoned"
	}
	return fmt.Sprintf("EndingKind(%d)", int(k))
}
