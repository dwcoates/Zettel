package workspaceapi

import (
	"fmt"
	"time"

	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/state/displaystate"
	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/rowvalues"
	"zettel/daemon/internal/state/workspacestate"
	conversationv1 "zettel/proto/conversation/v1"
)

// CreateSpec is a creation request, both forms. Every builder starts from
// NewCreateSpec, the one way to state who the creator is (originator), and
// sets the request's other fields on what it answers.
type CreateSpec struct {
	// RepoDir is the repository the workspace is cut from.
	RepoDir string
	// InitialPrompt is the prompt the workspace starts with; the slug is
	// derived from it by the naming rule. Empty for a workspace created
	// without one.
	InitialPrompt string
	// InitialImages are the images the initial prompt carries, in the order
	// they were composed; they follow the prompt's (decorated) words in the
	// first message. Nil for a prompt of words alone, and never set without
	// an InitialPrompt: an image rides words.
	InitialImages []*conversationv1.ImageBlock
	// OneShot marks the one-shot form: created, prompted, merged, closed.
	OneShot bool
	// StaysOpen, set only on a create that is no one-shot, is the creator's
	// reason the workspace stays open rather than landing itself
	// (zettel.v1.CreateWorkspaceStaysOpen). Empty for a create that owed none:
	// the server refuses a workspace's create that owes one and lacks it. It
	// is recorded in the create's log record and shapes nothing that is built.
	StaysOpen string
	// FinishPlacement, set only on a one-shot, fixes where its finish joins
	// the merge queue (zettel.v1.CreateWorkspaceOneShot.finish_placement);
	// the zero value lets its finish name its own.
	FinishPlacement workspacestate.FinishPlacement
	// FromOrigin cuts a workspace landing on the primary branch from origin's
	// primary branch, fetched as the create runs, rather than from the local
	// primary branch (zettel.v1.WorkspaceLandingTargetPrimary.from_origin).
	// Set only beside an explicit Landing on the primary branch.
	FromOrigin bool
	// Landing is where the workspace is cut from and lands
	// (zettel.v1.WorkspaceLandingTarget), nil for its relationship's
	// default: into Parent when Parent is of the create's repository, the
	// primary branch otherwise.
	Landing *workspacestate.LandingChoice
	// ContextWorkspace, set only on a one-shot, is the registered workspace
	// the commission is about: the one-shot's first message opens with the
	// one-shot context note naming it as the workspace the cited issue
	// corresponds to. It is no parent and no fork source; nothing of it is
	// carried into the one-shot but its identity.
	ContextWorkspace *ids.WorkspaceID
	// ContextSelection, set only beside ContextWorkspace, is the bubble the
	// context workspace's feed had selected when the create was asked for:
	// the one-shot's first message quotes it after the context note, as the
	// part of that workspace's view the commission most likely cites. Nil when
	// nothing was selected.
	ContextSelection *ContextSelection
	// SourceBranch is an existing branch the workspace is cut from, in place
	// of its landing target's tip (zettel.v1.WorkspaceSourceBranch): its
	// own branch is cut at the source's tip as the create runs, a snapshot,
	// and it lands into its landing target like any workspace. Empty cuts it
	// from its landing target's tip.
	SourceBranch string
	// Effects are what a one-shot does once it lands beyond landing
	// (rowvalues.LandingEffects), as its creator asked: nil for none, and set only
	// on a one-shot. Its CleanupDir is resolved here, from SourceBranch, when
	// CleanupSourceWorktree asks for one, and never supplied.
	Effects *rowvalues.LandingEffects
	// CleanupSourceWorktree asks that the worktree that has SourceBranch
	// checked out as the create runs be removed once the one-shot lands
	// (zettel.v1.CreateWorkspaceOneShot.cleanup_source_worktree). Set only
	// beside SourceBranch on a one-shot.
	CleanupSourceWorktree bool
	// ForkSubagent, when set, is the subagent whose OWN conversation is forked
	// into this workspace (zettel.v1.WorkspaceContextOriginSubagent), and
	// ForkFrom is the workspace whose session spawned it, which the server
	// resolved from disk.
	ForkSubagent string
	// Parent, when set, makes the workspace a CHILD of it
	// (zettel.v1.WorkspaceRelationshipChild): the parent is its OWNER,
	// coordinates it, follows its edges, and the roster nests it there. Nil
	// makes it a PEER. Where it lands is Landing, which defaults by it.
	Parent *ids.WorkspaceID
	// ForkFrom, when set, is the workspace whose conversation is forked into
	// this one (zettel.v1.WorkspaceContextOrigin.fork). It is INDEPENDENT
	// of Parent: a child may fork its owner, another workspace, or nothing,
	// and a top-level workspace may fork any workspace. When it is not the
	// branch source (forkedElsewhere), the first message opens with the note
	// naming it.
	ForkFrom *ids.WorkspaceID
	// ForkTranscript, when set, is the absolute path of a vendor transcript
	// FILE whose conversation is forked into this workspace
	// (zettel.v1.WorkspaceContextOriginTranscript). Exclusive of ForkFrom.
	// The create reads it (account.ReadTranscriptSource) before anything is
	// named, refusing a path that is no transcript.
	ForkTranscript string
	// Requester is the workspace whose agent asked for the create, nil when
	// the user asked (zettel.v1.WorkspaceRequester). Recorded on the
	// workspace; it is never told about its own act.
	Requester *ids.WorkspaceID
	// ConsentedUngatedMode is the permission mode the user consented to at
	// creation. An ungated mode with no consent recorded is REFUSED.
	ConsentedUngatedMode string
	// DeployHooks are the deploy hooks the creation supplies, run by every deploy
	// of the workspace in place of its repository's for the same stage.
	DeployHooks workspacestate.DeployHooks
	// Name is the user-supplied workspace name. Empty derives the slug from
	// the initial prompt by the naming rule.
	Name string
	// CreatePrompt is the id of the create prompt InitialPrompt was typed in
	// (zettel.v1.CreateWorkspaceRequest.create_prompt), empty when none was
	// reported: the naming call asks the process ReadyNaming started for it. It
	// shapes nothing that is built, so it is no part of a create's key or of a
	// held create's durable row: the process is gone once an attempt has ended.
	CreatePrompt string
	// SlackThread is the link of the Slack message the workspace was created
	// to act on (zettel.v1.CreateWorkspaceSlackOrigin), empty for a create
	// no Slack message started. The request's validation parsed it.
	SlackThread string
	// SlackSubscribe subscribes the workspace to SlackThread in this mode at
	// creation (zettel.v1.CreateWorkspaceSlackOrigin.subscribe), empty for
	// none. It is set only beside SlackThread.
	SlackSubscribe linkstate.SlackThreadMode
	// originator is who created the workspace (zettel.v1.WorkspaceOriginator),
	// which decides which kind's hooks its stages run. REQUIRED, and settable
	// only by NewCreateSpec: a builder cannot leave it unstated, and the zero
	// value a bare CreateSpec{} carries is no kind, which validateCreate
	// refuses.
	originator mergefacts.Originator
	// Model is the model the session starts under, empty for the vendor's
	// default.
	Model string
	// Effort is the reasoning effort the session starts at, UNSPECIFIED for
	// the login's own level.
	Effort conversationv1.AgentEffortLevel
	// PermissionMode is the permission mode the session starts under, empty
	// for the vendor's default.
	PermissionMode string
	// Priority is the roster priority recorded at creation, nil when unset.
	// A child with none inherits its parent's.
	Priority *workspacestate.Priority
	// Progress receives the create's stage transitions as they happen, for a
	// caller relaying them to a client. Nil for the legacy synchronous create,
	// which emits nothing; the verb never assumes it is set.
	Progress CreateProgress
	// Intake makes this create an EPHEMERAL INTAKE WORKSPACE (intake.go): it
	// is recorded as one and backlogged before its session starts, it runs no
	// creation stage, and the daemon retires it when a turn of it ends. Only
	// CreateIntake sets it, beside a name and an initial prompt, on a peer
	// with a fresh context.
	Intake bool
	// IntakeCard is the feed card an intake workspace is made for, recorded
	// in the insert's own transaction (workspacestate.RegisterFacts.IntakeCard). Only
	// AskAboutCard sets it, beside Intake.
	IntakeCard *workspacestate.IntakeCard
	// Request is the service request an intake workspace is created for,
	// recorded in the insert's own transaction (workspacestate.RegisterFacts.Request).
	// Only an intake has one.
	Request *linkstate.ServiceRequest
	// Backlogged makes the workspace BORN BACKLOGGED: its row is inserted backlogged, in
	// the insert's own transaction (zettel.v1.CreateWorkspaceRequest.backlogged).
	// Intake implies it.
	Backlogged bool
	// Placement files the workspace into a subsection in the insert's own
	// transaction (zettel.v1.CreateWorkspaceRequest.placement), nil for
	// none. It needs a Requester, the creator of a new subsection, and is
	// refused beside Parent. A create with one adds no filing note
	// to the first message: the creator already filed the workspace.
	Placement *CreatePlacement
}

// NewCreateSpec starts a creation request made by ORIGINATOR: the only way a
// spec states who its creator is, so no builder can omit it.
func NewCreateSpec(originator mergefacts.Originator) CreateSpec {
	return CreateSpec{originator: originator}
}

// Originator answers who the spec's creator is (NewCreateSpec).
func (s CreateSpec) Originator() mergefacts.Originator {
	return s.originator
}

// CreateStage is one stage a Create passes through between acceptance and its
// terminal outcome. It is the verb's own vocabulary, proto-free: the caller
// maps it onto whatever channel carries progress.
type CreateStage int

const (
	// CreateStageDerivingName: the daemon is minting the workspace's name with
	// a headless naming call. Reported only when the create supplied no name.
	CreateStageDerivingName CreateStage = iota
	// CreateStageCreatingWorktree: the daemon is materializing the git
	// worktree (`git worktree add`), the step a cancelled request context used
	// to kill mid-run.
	CreateStageCreatingWorktree
	// CreateStageStartingSession: the daemon is starting the workspace's
	// session — registering the workspace, copying a fork's transcript,
	// spawning the shim and bringing the vendor session up, then submitting
	// the initial prompt when there is one. Reported by EVERY create that gets
	// past the worktree, and ended by the create's terminal outcome.
	CreateStageStartingSession
)

// CreateProgress receives a Create's stage transitions in order, for one
// caller's op. A create with no reporter leaves this nil.
//
// THE TERMINAL OUTCOME OF AN ATTEMPT IS THE VERB'S OWN RETURN VALUE, which the
// caller maps. Created and Failed are told only to a caller whose create was
// HELD for the network: that caller was already answered that it waits, so
// the outcome reaches it here, possibly from a successor daemon.
type CreateProgress interface {
	// Stage is a stage the create has just entered.
	Stage(CreateStage)
	// WaitingForNetwork says the create is held until the network is
	// restored (NetworkWaitError).
	WaitingForNetwork(PendingCreateID)
	// WaitingForRequesterTurn says the create is held until its requesting
	// workspace's turn ends (RequesterTurnWaitError).
	WaitingForRequesterTurn(PendingCreateID)
	// Created is a held create's workspace.
	Created(workspacestate.Workspace)
	// Failed is a held create's failure.
	Failed(error)
	// OpID is the op the reporter answers, which a held create records so a
	// successor daemon answers the same op (Deps.CreateProgressFor).
	OpID() string
}

// OpenStage is one stage an Open passes through while its rpc is in flight.
// Like CreateStage it is the verb's own vocabulary, proto-free: the caller maps
// it onto whatever channel carries progress.
//
// THE TERMINAL OUTCOME IS NOT A STAGE. An open is answered synchronously by its
// own rpc, so success and every refusal already reach the caller there; what
// the answer cannot carry is the wait inside it, which is what these are.
type OpenStage int

const (
	// OpenStageCheckingWorktree: the daemon is confirming the workspace's
	// directory is still on disk. An open whose directory is gone goes on to
	// OpenStageRestoringWorktree when its branch survives, and is refused at
	// this stage when there is nothing to restore it from.
	OpenStageCheckingWorktree OpenStage = iota
	// OpenStageClearingClosed: the daemon is clearing the closed flag, which
	// is what puts the row back among the open ones. Reported only for a
	// workspace that was actually closed.
	OpenStageClearingClosed
	// OpenStageCheckingBuild: the daemon is checking the shim against the
	// deployed build and bouncing it when stale.
	OpenStageCheckingBuild
	// OpenStageRestoringWorktree: the workspace's directory was gone and its
	// branch still exists, so the daemon is checking the branch out at the
	// recorded directory again. Reported only by such an open, right after
	// OpenStageCheckingWorktree.
	OpenStageRestoringWorktree
)

// OpenProgress receives an Open's stage transitions in order. The terminal
// outcome is NOT reported here: it is the verb's own return value, which the
// caller maps. An open with no reporter leaves this nil.
type OpenProgress interface {
	Stage(OpenStage)
}

// BindStage is one stage a BindSession passes through while its rpc is in
// flight. Like OpenStage it is the verb's own vocabulary, proto-free: the
// caller maps it onto whatever channel carries progress.
//
// THE TERMINAL OUTCOME IS NOT A STAGE. A bind is answered synchronously by its
// own rpc, so success and every refusal already reach the caller there; what
// the answer cannot carry is the wait inside it, which is what these are.
type BindStage int

const (
	// BindStageReadingTranscripts: the daemon is asking the workspace's shim
	// for a fresh listing, which is what the choice is validated against.
	BindStageReadingTranscripts BindStage = iota
	// BindStageStoppingSession: the daemon is ending the current session. A
	// bind is a session swap, and this is its first half.
	BindStageStoppingSession
	// BindStageRecordingBinding: the daemon is writing the chosen conversation
	// onto the workspace's session record, which is what makes the choice
	// survive a restart.
	BindStageRecordingBinding
	// BindStageStartingSession: the daemon is bringing the session up on the
	// bound conversation through the ordinary resume. THE SLOW STAGE.
	BindStageStartingSession
)

// BindProgress receives a BindSession's stage transitions in order. The
// terminal outcome is NOT reported here: it is the verb's own return value,
// which the caller maps. A bind with no reporter leaves this nil.
type BindProgress interface {
	Stage(BindStage)
}

// InterruptTarget names what an Interrupt aims at. Exactly one is set.
type InterruptTarget struct {
	// Turn interrupts the running turn: KillTurn{force: confirm}, with the
	// confirm_required challenge raised first when detached agents are live.
	// Unconfirmed, it leaves a live detached shell running.
	Turn bool
	// Detached interrupts one detached bubble, addressed by its FeedId, which
	// decodes to either UpdateAgent.stop or StopBash.
	Detached *feedid.Ref
	// AllAgents interrupts fan-wide.
	AllAgents bool
	// Only, on a Turn stop, names the one turn the stop may end: a running
	// turn that is any other is left running and the stop answers nothing
	// running, and the stop withdraws no turn waiting on a bring-up (a held
	// turn is retired by its own turn, promptqueue.Queue.Supersede). The kill
	// it sends names that turn too, so a turn begun after the read is never
	// ended by it. nil: the stop ends whichever turn runs.
	Only *ids.TurnID
	// RollBack, on a Turn stop, rolls the running turn's prompt back instead
	// of killing the turn, when no detached agent is live: the rollback's own
	// interrupt stops the turn and no interrupted ending is drawn. The caller
	// sets it only for a prompt nothing has answered yet. A refused rollback
	// stops the turn by the ordinary kill. nil: the turn is only stopped.
	RollBack *RollbackRequest
}

// Registered is one dir's answer from RegisterAll: the record it registered
// as, or the error (a typed refusal, or a fault) that ended its registration.
type Registered struct {
	// Dir is the dir exactly as the caller named it.
	Dir string
	// Record is the registered workspace; zero when Err is set.
	Record workspacestate.Workspace
	// Err is why the dir was not registered; nil when it was.
	Err error
}

// Standing is whether this daemon still serves a workspace.
type Standing int

// The standings. Anything but StandingOwned refuses every per-workspace verb:
// acting on a workspace this daemon does not serve would race the daemon that
// does.
const (
	// StandingOwned is a workspace this daemon serves.
	StandingOwned Standing = iota
	// StandingTransferringAway is a workspace handed to a successor.
	StandingTransferringAway
	// StandingNotYetAdopted is a workspace a joining daemon has not adopted.
	StandingNotYetAdopted
)

// SelectionHistory says what a select does to the durable selection history
// (workspacestate.Workspace.LastSelectedAt, the roster row's last-selected instant).
type SelectionHistory int

const (
	// RecordSelection stamps the selection instant: the user chose the
	// workspace.
	RecordSelection SelectionHistory = iota
	// KeepSelectionHistory leaves the instant standing: the switch is a step
	// of Emacs's walk through the selection history (zettel.v1
	// SelectWorkspaceRequest.keep_selection_history), which must not reorder
	// the history it walks.
	KeepSelectionHistory
)

// Write is the store write the history asks for.
func (h SelectionHistory) Write() displaystate.SelectionWrite {
	switch h {
	case RecordSelection:
		return displaystate.SelectRecording
	case KeepSelectionHistory:
		return displaystate.SelectKeepingHistory
	}
	panic(fmt.Sprintf("workspace: unknown selection history %d", int(h)))
}

// Switch is what the user's switch states about one select.
type Switch struct {
	// History says what the select does to the selection history.
	History SelectionHistory
	// StartedAt is when the user's switch began (zettel.v1
	// SelectWorkspaceRequest.switch_started_at_ms), nil when the request
	// carried none.
	StartedAt *time.Time
	// NarrowKeys is a shift-click's ask to narrow the number keys to the
	// selected space whatever they are narrowed to now (zettel.v1
	// SelectWorkspaceRequest.narrow_keys); unset, the select narrows by the
	// selection's one rule (sidebar.Resolver.KeysNarrowedAfter).
	NarrowKeys bool
	// Rollback, when set, makes the select the editor's taking back of a
	// selection it could not show (zettel.v1 SelectWorkspaceRequest.rollback):
	// it applies only while Rollback.Unshown is still current.
	Rollback *Rollback
}

// Rollback is the editor's report that it could not show the selected
// workspace Unshown, for Cause; the select it rides on puts the selection back
// on the workspace the editor shows.
type Rollback struct {
	// Unshown is the workspace the roster selected and the editor could not show.
	Unshown ids.WorkspaceID
	// Cause says why, for the record ("no_perspective", or the switch's error).
	Cause string
}

// String names the history for the log.
func (h SelectionHistory) String() string {
	switch h {
	case RecordSelection:
		return "record"
	case KeepSelectionHistory:
		return "keep"
	}
	panic(fmt.Sprintf("workspace: unknown SelectionHistory %d", int(h)))
}

// TurnEnds answers latches on workspaces' turn ends (turnlatch.Latches).
type TurnEnds interface {
	// Next answers a latch closed when a turn of WS next ends, or when WS
	// closes.
	Next(ws ids.WorkspaceID) <-chan struct{}
}
