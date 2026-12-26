package mergeapi

import (
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
	frontendv1 "zettel/proto/frontend/v1"
)

// MergeFacts is what the merge orchestrator tells the footer and the sidebar
// about a workspace's merge. The footer and the roster read the SAME value, so
// the two can never disagree about a merge; the roster reads State alone.
//
// A MERGE RUNS IN THE WORKSPACE THAT ASKED FOR IT, so these are the requesting
// workspace's facts, and nothing about a merge is told before the turn that
// asked for it has ended: the first State a workspace is ever given is
// "queued" (or later).
type MergeFacts struct {
	// State names the merge's standing: "none", "queued", "merging",
	// "failed", "merged".
	State string
	// QueuedAt is when the merge joined its repository's queue: the queue
	// entry's durable EnqueuedAt, so a restart does not move it. Set for
	// "queued" and "merging" alike, and zero otherwise. The roster's
	// when-column counts a sync merge from it (MergeStartedAt).
	QueuedAt time.Time
	// Step is the merging substatus: the step the merge is on. Set for
	// "queued" (always StepEnqueued) and "merging"; empty otherwise.
	Step MergeStep
	// Held says the step stands still: the merge is suspended at it, or its
	// queue holds every merge in it (frontend.v1.FooterStatusMerging.held).
	// It is the merge's one view's hold, which the bubble and the roster draw
	// too (merge.viewOf), and is never set by a step.
	Held bool
	// QueuePlace and QueueWaiting are "enqueued k/n": this merge's 1-based
	// place among the merges WAITING in its repository's queue (the one being
	// worked on is not counted) and how many are waiting, this one included.
	QueuePlace   int
	QueueWaiting int
	// GithubPlace and GithubTotal are "GitHub queue k/n": the owned pull
	// request's 1-based place in its GitHub merge queue and the queue's
	// length. Set for StepGithubMergeQueue alone.
	GithubPlace int
	GithubTotal int
	// Ahead is "awaiting turn": how many deploys queued ahead of this one
	// still have their one-at-a-time stages to run. Set for StepAwaitingTurn
	// alone.
	Ahead int
	// Replayed and Total are "rebasing k/n": commits replayed onto the
	// target's tip, and commits to replay in all.
	Replayed int
	Total    int
	// Attempt and MaxAttempts are "fixing attempt x/y". MaxAttempts is the
	// merge's ONE fix bound, the same one that decides failure.
	Attempt     int
	MaxAttempts int
	// FailedArea is WHERE a failed merge failed, the merge_failed substatus;
	// empty for any other state.
	FailedArea MergeFailedArea
	// Line is the step's own activity line, nil when none stands. The
	// orchestrator composes it; its arm is the step it narrates.
	Line *frontendv1.FooterStatusActivityMergeStep
	// LineAt is when Line began standing.
	LineAt time.Time
	// Detail is the evidence a failed or landed merge carries.
	Detail string
	// AwaitOther is the workspace a StepAwaitingFree merge waits on when it is
	// NOT the requester (the one whose worktree it rebases in), empty when it
	// waits on the requester itself; AwaitOtherName is its name, as drawn.
	// What either one runs is read from the footer's own state of it, so the
	// counts are always the watcher's live-work set and turn now.
	AwaitOther     ids.WorkspaceID
	AwaitOtherName string
}

// MergeStep is a merge's step, the merging substatus, spelled as the
// FooterStatusMerging.substatus arm that draws it.
type MergeStep string

// The merge steps, in the order a merge goes through them.
const (
	// StepAwaitingFree is a merge that holds the workspace and waits for it
	// to fall free before it starts (owner ruling, 2026-10-08): its bubble is
	// not placed until it starts, so nothing lands in the feed after it.
	StepAwaitingFree MergeStep = "awaiting_free"
	// StepFinishing is a deploy running its workspace's finish hooks
	// (repoconfig.v1.LifecycleConfig.finish): after the turn that asked for
	// it ended, before it is put in line.
	StepFinishing          MergeStep = "finishing"
	StepEnqueued           MergeStep = "enqueued"
	StepPreDeploy          MergeStep = "pre_deploy"
	StepRebasing           MergeStep = "rebasing"
	StepConflictResolution MergeStep = "conflict_resolution"
	StepTesting            MergeStep = "testing"
	StepFixing             MergeStep = "fixing"
	StepCommitting         MergeStep = "committing"
	StepDeploying          MergeStep = "deploying"
	StepPostDeploy         MergeStep = "post_deploy"
	// StepAwaitingTurn is a deploy that finished its concurrent stages
	// (repoconfig.v1.LifecycleConfig.concurrent) and waits for the deploys queued
	// ahead of it to finish their one-at-a-time stages.
	StepAwaitingTurn MergeStep = "awaiting_turn"
	// StepGithubMergeQueue is no merge the orchestrator runs: the workspace's
	// owned pull request stands in its GitHub merge queue, and GitHub lands it
	// (merge.GithubDeployment). GithubPlace and GithubTotal carry its place.
	StepGithubMergeQueue MergeStep = "github_merge_queue"
	// StepTestingFix and StepDeployingFix are no queue's merge: the
	// repository's merge queue lead finished its fix, which runs its gate and
	// lands directly, then deploys, while the lead stands by with its
	// session ended (merge.remediationfinish.go).
	StepTestingFix   MergeStep = "testing_fix"
	StepDeployingFix MergeStep = "deploying_fix"
)

// Words is the step in the footer's plain words, as a person reads it: the
// "enqueued" line names the merge ahead's step this way.
func (s MergeStep) Words() string {
	switch s {
	case StepConflictResolution:
		return "conflict resolution"
	case StepPreDeploy:
		return "pre-deploy"
	case StepPostDeploy:
		return "post-deploy"
	case StepAwaitingFree:
		return "waiting for the workspace to be free"
	case StepAwaitingTurn:
		return "waiting for the deploys ahead"
	case StepGithubMergeQueue:
		return "in the GitHub merge queue"
	case StepTestingFix:
		return "testing fix"
	case StepDeployingFix:
		return "deploying fix"
	}
	return string(s)
}

// MergeFailedArea is where a failed merge failed, spelled as the
// FooterStatusMergeFailed.substatus arm that draws it.
type MergeFailedArea string

// The failure areas.
const (
	// FailedConflicts is a conflict resolution that gave up; the rebase is
	// left in progress where it stopped.
	FailedConflicts MergeFailedArea = "conflicts"
	// FailedTests is the last fixing attempt leaving suites failing.
	FailedTests MergeFailedArea = "tests"
	// FailedOther is any other step failing.
	FailedOther MergeFailedArea = "other"
	// FailedHook is a hook of any stage failing; the workspace is prompted to
	// investigate it.
	FailedHook MergeFailedArea = "hook"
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
	// BatchWaiting: it waits for its tests to be fixed, or, fixed, for the head.
	BatchWaiting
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
