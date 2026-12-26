package server

// This file is what the server calls of the packages it answers for, each as an
// interface of the methods it calls and no others, and what it is to them itself
// (HostRelay, WorkspacePusher, DeployClients). cmd/zettel hands it the real ones. So the server links none of them, and a change to one reruns none of the
// server's tests (daemon/AGENTS.md, "The daemon's components and their
// boundaries").

import (
	"context"
	"time"

	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/promptapi"
	"zettel/daemon/internal/promptroute"
	"zettel/daemon/internal/publish"
	"zettel/daemon/internal/sidebarapi"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/onscreenstate"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/viewapi"
	"zettel/daemon/internal/watchkeys"
	"zettel/daemon/internal/workspaceapi"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	shimv1 "zettel/proto/shim/v1"
	testrunv1 "zettel/proto/testrun/v1"
	zettelv1 "zettel/proto/zettel/v1"
)

// PromptHandler is what submits a prompt into a workspace's session
// (prompthandler.Handler).
type PromptHandler interface {
	// Submitter submits one prompt, as every package that submits holds it.
	promptapi.Submitter
	// SubmitThreadQuestion runs one submission to a learn chat thread: exactly
	// Submit, except that an ordinary prompt reaches the queue carrying ASK,
	// where its question was asked from, so the turn it is delivered as records
	// the question whole.
	SubmitThreadQuestion(ctx context.Context, ws ids.WorkspaceID, said *conversationv1.UserSaid, idempotencyKey string, origin conversationv1.PromptOrigin, ask *promptstate.ThreadAsk) (promptapi.Outcome, error)
	// HandOff runs SEND, a submission to WS under IDEMPOTENCYKEY that starts no
	// turn there: a question handed to another workspace, or a revision of a
	// response.
	HandOff(ctx context.Context, ws ids.WorkspaceID, idempotencyKey string, send func() (taken bool, err error)) error
	// EarlierTry reports how an earlier try of the submission IDEMPOTENCYKEY
	// names stands, claiming nothing: ErrDuplicateSubmission when it was
	// accepted, *InFlightError while it runs in this process, nil when there is
	// none to be answered by.
	EarlierTry(ctx context.Context, ws ids.WorkspaceID, idempotencyKey string) error
}

// PromptQueue is the held prompts of every workspace (promptqueue.Queue).
type PromptQueue interface {
	// HeldSince answers the held prompts queued at or after a time, in queue
	// order: what a rollback to a prompt sent then drops.
	HeldSince(ctx context.Context, ws ids.WorkspaceID, since time.Time) ([]ids.TurnID, error)
	// Release delivers a held prompt now (UpdateHeldPrompt.release).
	Release(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID) error
	// Drop discards a held prompt (UpdateHeldPrompt.drop).
	Drop(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID) error
	// BeginEdit claims a held prompt as being edited (EditHeldPrompt.begin).
	BeginEdit(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID, editor promptapi.EditorProbe) error
	// CommitEdit replaces the edited prompt's content, discards its verdict,
	// retires the claim and reclassifies the prompt through the ordinary
	// classifier path (EditHeldPrompt.commit).
	CommitEdit(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID, said *conversationv1.UserSaid) error
	// CancelEdit retires the claim with the content unchanged and resumes the
	// queue (EditHeldPrompt.cancel).
	CancelEdit(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID) error
	// Fold folds the held prompt TURN into ABOVE, the entry the client saw
	// directly ahead of it (FoldHeldPrompt): ABOVE takes TURN's content after a
	// blank line, keeps its place, has its verdict discarded and is
	// reclassified, and TURN leaves the queue, in one store transaction.
	Fold(ctx context.Context, ws ids.WorkspaceID, turn, above ids.TurnID) error
	// EditorGone retires the workspace's claim, as a cancel would, because no
	// editor's host stream stands for it any more.
	EditorGone(ws ids.WorkspaceID)
	// Editing answers the workspace's standing edit, false when none stands.
	Editing(ws ids.WorkspaceID) (promptapi.Edit, bool)
	// ComposerEdited says the person typed in ws's composer.
	ComposerEdited(ws ids.WorkspaceID)
}

// HeldRollback takes a held prompt back as a turn is stopped
// (promptqueue.HeldRollback).
type HeldRollback interface {
	// RollBackHeld takes back the newest prompt the user sent that stands held
	// while a turn runs, when nothing answering has been drawn in the root feed
	// since it was queued: it is retired as rolled back and answered with ok
	// true. ok is false, and nothing changes, otherwise.
	RollBackHeld(ctx context.Context, ws ids.WorkspaceID) (held promptstate.HeldPrompt, ok bool, err error)
}

// WorkspaceVerbs are the verbs a user or an agent asks of a workspace
// (workspace.Verbs).
type WorkspaceVerbs interface {
	// Register records a workspace Emacs announced.
	Register(ctx context.Context, dir string, facts workspacestate.RegisterFacts) (workspacestate.Workspace, error)
	// RegisterAll records every dir as Register would, one after another, and
	// republishes the roster once after the last.
	RegisterAll(ctx context.Context, dirs []string) []workspaceapi.Registered
	// RegisterRepository records a repository resolved from ANY path inside it
	// (a file or a directory) through git's main worktree, AND registers that
	// main worktree as an open workspace through the same registration
	// RegisterWorkspace runs (owner ruling, 2026-09-14): a repository with no
	// workspace is not selectable, because `SPC p p' completes over live
	// workspaces.
	RegisterRepository(ctx context.Context, path string) (workspaceapi.RegisteredRepository, error)
	// ForgetRepository makes Zettel stop knowing the repository PATH lies in,
	// resolved as RegisterRepository resolves it: every live session of its
	// workspaces is stood down, then the repository and every workspace record
	// under it are deleted in one transaction.
	ForgetRepository(ctx context.Context, path string) (workspaceapi.ForgottenRepository, error)
	// ForgetRepositoriesUnder forgets, as ForgetRepository does, every
	// registered repository whose main worktree is DIR or lies beneath it,
	// judging every refusal before any session is stood down.
	ForgetRepositoriesUnder(ctx context.Context, dir string) ([]workspaceapi.ForgottenRepository, error)
	// CreateProject makes a NEW project from nothing: the directory NAME under
	// the tree KIND names, `git init` with an empty first commit, and then the
	// repository registered exactly as RegisterRepository registers one, its
	// main worktree opened as a workspace.
	CreateProject(ctx context.Context, name string, kind workspaceapi.ProjectKind) (workspaceapi.RegisteredRepository, error)
	// ReadyNaming says the user opened the create prompt PROMPT for a create in
	// REPODIR that will supply no name, so the naming call's process is started
	// while they type (namingready.go).
	ReadyNaming(repoDir, prompt string) error
	// UnreadyNaming says no create will ask the process started for the create
	// prompt PROMPT, because the prompt closed or its create was refused before
	// it was entered, and ends the process.
	UnreadyNaming(prompt string)
	// EnterCreate puts a create's request in the pending-create set, making the
	// create or joining the identical one already pending (pendingcreates.go).
	EnterCreate(spec workspaceapi.CreateSpec) *workspaceapi.CreateTicket
	// CreationCatalog answers the login a create in a repository spends as and
	// the model catalog that login last served (creationmodels.go): the models a
	// create may name.
	CreationCatalog(ctx context.Context, repoDir string) (workspaceapi.CreationCatalog, error)
	// CreateThread makes a new learn chat thread named after its first question
	// and brings its session up (thread.go); the caller submits the question.
	CreateThread(ctx context.Context, question string) (workspacestate.Workspace, error)
	// RequestCommandSupport composes the add-support brief from
	// prompts/add-support-slash-command.md — LOUD when the brief is absent —
	// and creates a support workspace through the ordinary standard form with
	// that brief as its initial prompt.
	RequestCommandSupport(ctx context.Context, ws ids.WorkspaceID, command string) (workspacestate.Workspace, error)
	// Open spawns a registered-but-closed workspace's session (spawn on mount
	// semantics). progress receives the open's stages as it reaches them, for a
	// caller relaying them to a client; nil reports nothing.
	Open(ctx context.Context, ws ids.WorkspaceID, progress workspaceapi.OpenProgress) error
	// OpenToRevertMerge reopens a MERGED workspace as Open does and queues the
	// merge-revert brief into its session (OpenWorkspaceRequest.revert_merge).
	OpenToRevertMerge(ctx context.Context, ws ids.WorkspaceID, progress workspaceapi.OpenProgress) error
	// Finish ends a workspace whose work was delivered or abandoned (finish.go):
	// its session ends, the finish is recorded with BY and OUTCOME, and its
	// worktree is removed in the background after the answer.
	Finish(ctx context.Context, ws ids.WorkspaceID, by workspacestate.FinishCause, outcome workspacestate.FinishOutcome, children workspacestate.ChildrenPolicy) error
	// FinishForced is Finish by the user over unfinished work (finish.go): the
	// running turn is interrupted, live work ends with the session, the merges
	// in the way leave their queues and the worktree goes with whatever it
	// holds.
	FinishForced(ctx context.Context, ws ids.WorkspaceID, outcome workspacestate.FinishOutcome, children workspacestate.ChildrenPolicy) error
	// SetOneShot marks a workspace a one-shot, or unmarks it, as the asker (nil
	// for the user) asks, answering the completion directive a marked workspace
	// follows (standings.go).
	SetOneShot(ctx context.Context, ws ids.WorkspaceID, asker *ids.WorkspaceID, oneShot bool) (string, error)
	// TakeBackOneShot clears a marked workspace's one-shot mark because the
	// user took it back, as BY says (standings.go). SEND is the idempotency key
	// of the prompt that took it back, empty for a reopen: every try of one
	// send is one step in, so a prompt tried again does no more than it did
	// the first time. It answers whether it cleared a mark: the caller then
	// owes the roster a publish (RepublishRoster), once nobody waits on it.
	TakeBackOneShot(ctx context.Context, ws ids.WorkspaceID, by workspaceapi.OneShotTakeBack, send string) (bool, error)
	// RepublishRoster re-reads the registry and installs the roster from it,
	// and does nothing else: no workspace's resolvers are bound again, no
	// naming or account is published again, and no missing directory is
	// settled. It is the republish for a component that changed one durable
	// fact (a branch's commit count, a park, a cache lapse), whose cost must
	// not grow with every workspace the registry holds, as PublishRegistry's
	// walk does. CAUSE names what changed, as `changed` on the install's records.
	RepublishRoster(ctx context.Context, cause string) error
	// SetCorrespondence marks a workspace awaiting another, or clears the mark
	// with nil, as the asker (nil for the user) asks (standings.go).
	SetCorrespondence(ctx context.Context, ws ids.WorkspaceID, asker *ids.WorkspaceID, awaited *ids.WorkspaceID) error
	// FinishSelf is the workspace's own agent finishing it as OUTCOME, which
	// always stands (finish.go): it finishes now when nothing blocks it and no
	// turn runs, and otherwise registers the standing finish request, answering
	// true when the asking turn is all it waits on, and what else it waits on
	// otherwise.
	FinishSelf(ctx context.Context, ws ids.WorkspaceID, outcome workspacestate.FinishOutcome, children workspacestate.ChildrenPolicy) (bool, *workspaceapi.FinishWaits, error)
	// FinishStanding is a finish by BY as OUTCOME that stands when something
	// that clears on its own blocks it (standingfinish.go), answering nil when
	// it finished now and what the standing request waits on otherwise.
	FinishStanding(ctx context.Context, ws ids.WorkspaceID, by workspacestate.FinishCause, outcome workspacestate.FinishOutcome, children workspacestate.ChildrenPolicy) (*workspaceapi.FinishWaits, error)
	// WithdrawFinishRequest withdraws WS's standing finish request, as BY says,
	// answering whether one stood.
	WithdrawFinishRequest(ctx context.Context, ws ids.WorkspaceID, by workspaceapi.FinishWithdrawal) (bool, error)
	// RepublishLinks reads WS's links again and hands the topbar and the sidebar
	// what each draws of them, for a change to their pull requests'
	// subscriptions no links verb made (workspacelinks.go).
	RepublishLinks(ctx context.Context, ws ids.WorkspaceID) error
	// LinkFollowsOf asks the Watcher for the subscriptions WS's owned links draw
	// their follow with (LinksView).
	LinkFollowsOf(ctx context.Context, ws ids.WorkspaceID, links []linkstate.WorkspaceLink) workspaceapi.LinkFollows
	// BeginKill is a kill's fast half: every refusal.
	BeginKill(ctx context.Context, ws ids.WorkspaceID) (workspaceapi.Teardown, error)
	// Restart bounces the workspace's shim IMMEDIATELY, always: it ends any
	// vendor-start retry run, force-ends the running turn with a bounded call,
	// asks the rollout for a FORCED bounce, and pushes the reload_webapp once
	// the bounce is done.
	Restart(ctx context.Context, ws ids.WorkspaceID) error
	// RestartWhenIdle restarts the workspace once it is idle, interrupting
	// nothing: at once (answering the outcome) when nothing is in flight,
	// otherwise SCHEDULED with the bounce registry, which runs it when the
	// running turn and the detached work end.
	RestartWhenIdle(ctx context.Context, ws ids.WorkspaceID) (workspaceapi.IdleRestart, error)
	// Status answers the workspace's status as an agent reads it, open or closed
	// (zettel.v1.WorkspaceStatus).
	Status(ctx context.Context, ws ids.WorkspaceID) (*zettelv1.WorkspaceStatus, error)
	// Select records the user's switch to this workspace and clears its
	// attention marker.
	Select(ctx context.Context, ws ids.WorkspaceID, sw workspaceapi.Switch) error
	// RecordInteraction records that the user interacted with this workspace
	// (KIND names how): its interaction instant is stamped durably and the
	// roster draws its row viewed until its next turn starts, on any status
	// (sidebar.Resolver.SetInteracted).
	RecordInteraction(ctx context.Context, ws ids.WorkspaceID, kind workspaceapi.Interaction) error
	// RecordLinkFollowed is RecordInteraction for a link the reader followed in
	// the workspace's page AT, which is told after the click is answered.
	RecordLinkFollowed(ctx context.Context, ws ids.WorkspaceID, at time.Time) error
	// SetPriority sets or clears the roster priority badge.
	SetPriority(ctx context.Context, ws ids.WorkspaceID, p *watchkeys.Priority) error
	// SetLink stores a link under its label and ownership, or relabels a stored
	// one (zettel.v1.ChangeWorkspaceLinksSet), subscribing the workspace to an
	// owned pull request, answering every link the workspace then holds and
	// republishing the name's link menu.
	SetLink(ctx context.Context, ws ids.WorkspaceID, url, label string, owned bool, announces string) ([]linkstate.WorkspaceLink, error)
	// RemoveLink removes one stored link, answering the rest.
	RemoveLink(ctx context.Context, ws ids.WorkspaceID, url string) ([]linkstate.WorkspaceLink, error)
	// ShowLinks names exactly the links the name's link menu shows, answering
	// every link.
	ShowLinks(ctx context.Context, ws ids.WorkspaceID, urls []string) ([]linkstate.WorkspaceLink, error)
	// RelabelLinks gives several stored links new labels in one write, keeping
	// their ownership, placement and recency.
	RelabelLinks(ctx context.Context, ws ids.WorkspaceID, labels []linkstate.LinkLabel) ([]linkstate.WorkspaceLink, error)
	// ClearLinks removes every stored link.
	ClearLinks(ctx context.Context, ws ids.WorkspaceID) ([]linkstate.WorkspaceLink, error)
	// SetName renames the workspace (zettel.v1.SetWorkspaceName), totally: its
	// branch and its worktree directory move with its name, at once when nothing
	// serves its session and at its next freeness otherwise.
	SetName(ctx context.Context, ws ids.WorkspaceID, name string) (workspaceapi.Renamed, error)
	// SetSummary records the workspace's long and short summary of its task and
	// draws it in the topbar (zettel.v1.SetWorkspaceSummary), answering the
	// summary the workspace now has.
	SetSummary(ctx context.Context, ws ids.WorkspaceID, summary workspacestate.WorkspaceSummary) (workspacestate.WorkspaceSummary, error)
	// SetActivity records the one sentence saying what the workspace's last turn
	// did, which its status reads answer (zettel.v1.SetWorkspaceActivity),
	// answering the activity the workspace now has.
	SetActivity(ctx context.Context, ws ids.WorkspaceID, activity string) (string, error)
	// SetBacklogged moves the workspace into the roster's backlog, or back out
	// of it, and republishes the roster.
	SetBacklogged(ctx context.Context, ws ids.WorkspaceID, backlogged bool) error
	// SetDisabled disables the workspace -- it accepts no prompt and runs no
	// session, and the one it runs is ended -- or enables it (disabled.go).
	SetDisabled(ctx context.Context, ws ids.WorkspaceID, disabled bool) error
	// FileIntoSpace files a workspace into a space, or into a new subsection
	// made with it, telling nobody (filing.go).
	FileIntoSpace(ctx context.Context, ws ids.WorkspaceID, filing workspacestate.Filing) error
	// Swap exchanges the places of workspaces ws and target in the registry
	// order, every other workspace keeping its own.
	Swap(ctx context.Context, ws, target ids.WorkspaceID) error
	// Move puts workspace ws onto target's tab in the arrangement's walk, the
	// tabs between shifting over; the two must be siblings there.
	Move(ctx context.Context, ws, target ids.WorkspaceID) error
	// FoldSpace records whether the space workspace lead leads (a repository's,
	// a subsection's, the one-shots', the merge queue's, or a parent's children)
	// is collapsed, republishes the roster, and on a collapse hides the space's
	// open workspaces, standing down those it does not spare.
	FoldSpace(ctx context.Context, lead ids.WorkspaceID, folded bool, requester workspaceapi.FoldRequester) error
	// FoldMergedSection records whether the Recently Merged section is collapsed
	// and republishes the roster.
	FoldMergedSection(ctx context.Context, folded bool) error
	// FoldBacklog records whether the backlog is collapsed and republishes the
	// roster.
	FoldBacklog(ctx context.Context, folded bool) error
	// FoldOpenSection records whether the open-workspaces section is collapsed
	// and republishes the roster.
	FoldOpenSection(ctx context.Context, folded bool) error
	// ShowSection records which of Open, Recently Merged and Backlog the section
	// heading shows, and republishes the roster.
	ShowSection(ctx context.Context, section viewstate.ShownSection) error
	// SizeSections records the heights of the band sections a drag of the rules
	// between them changed, in one write, and republishes the roster.
	SizeSections(ctx context.Context, changes []viewstate.SectionHeightChange) error
	// CreateSubsection adds a named subsection at the bottom of a repository's
	// section and republishes the roster (arrange.go).
	CreateSubsection(ctx context.Context, repo ids.RepoID, name string) (workspacestate.Subsection, error)
	// CreateAgentSubsection adds a subsection a workspace's agent creates, with
	// the workspaces it gathers, and republishes the roster; it is deleted once
	// it holds no open workspace.
	CreateAgentSubsection(ctx context.Context, creator ids.WorkspaceID, name string, members []ids.WorkspaceID) (workspacestate.Subsection, error)
	// RenameSubsection relabels one subsection and republishes the roster.
	RenameSubsection(ctx context.Context, id ids.SubsectionID, name string) error
	// DeleteSubsection removes one subsection, its workspaces returning to none,
	// and republishes the roster.
	DeleteSubsection(ctx context.Context, id ids.SubsectionID) error
	// MoveSubsection moves one subsection among its repository's entries (before
	// a subsection, before a root in no subsection, or last) and republishes the
	// roster.
	MoveSubsection(ctx context.Context, id ids.SubsectionID, to viewstate.Anchor) error
	// MoveRepository moves one repository before another (nil: last) and
	// republishes the roster.
	MoveRepository(ctx context.Context, id ids.RepoID, before *ids.RepoID) error
	// MoveRepositoryBlock moves a parent's block of one other repository before
	// another of its blocks (nil: last) and republishes the roster.
	MoveRepositoryBlock(ctx context.Context, parent ids.WorkspaceID, repo ids.RepoID, before *ids.RepoID) error
	// MoveChild reorders a child among its parent's children, before a sibling
	// (nil: last), and republishes the roster.
	MoveChild(ctx context.Context, ws ids.WorkspaceID, before *ids.WorkspaceID) error
	// PlaceWorkspaces puts root workspaces, with their families, into a
	// subsection of their repository (nil: none) as one block at an anchor
	// (before a root there, before a subsection when into none, or last), and
	// republishes the roster.
	PlaceWorkspaces(ctx context.Context, ws []ids.WorkspaceID, into *ids.SubsectionID, at viewstate.Anchor) error
	// PlaceWorkspacesByAgent is PlaceWorkspaces for an agent's request, which
	// never moves a main workspace's family
	// (workspacestate.ErrMainWorkspaceNotSortable).
	PlaceWorkspacesByAgent(ctx context.Context, ws []ids.WorkspaceID, into *ids.SubsectionID, at viewstate.Anchor) error
	// SidebarArrangement reads the repository grouping's arrangement, for an
	// agent organizing it (GetSidebarArrangement).
	SidebarArrangement(ctx context.Context) ([]sidebarapi.ArrangedRepository, error)
	// CreateTask records a new task.
	CreateTask(ctx context.Context, title string) (workspacestate.Task, error)
	// UpdateTask retitles, completes or reopens a task.
	UpdateTask(ctx context.Context, id ids.TaskID, change workspacestate.TaskChange) error
	// AssignTask assigns a workspace to a task, or unassigns it.
	AssignTask(ctx context.Context, ws ids.WorkspaceID, task *ids.TaskID) error
	// AnswerColdGate resolves a standing cold gate with the request's choice:
	// pay, clear or compact{model, scope}.
	AnswerColdGate(ctx context.Context, ws ids.WorkspaceID, answer *zettelv1.AnswerColdGateRequest) error
	// PassColdGate is another workspace's agent passing WS's standing cold gate:
	// answered compact by the default summarizer (Haiku, all the context), the
	// one answer an agent may give (answers.go).
	PassColdGate(ctx context.Context, ws ids.WorkspaceID) error
	// SetModel switches the session's model through the QUEUE's session-act
	// path, so it cannot overtake a queued prompt.
	SetModel(ctx context.Context, ws ids.WorkspaceID, model string) error
	// RequireCatalogModel refuses MODEL as not_in_catalog unless the catalog the
	// session's login last served offers it: the check a model a session will
	// START under passes, which needs no live selector (a backlogged workspace
	// serves none).
	RequireCatalogModel(ctx context.Context, ws ids.WorkspaceID, model string) error
	// SetEffort switches the session's reasoning effort to a level the topbar's
	// selector served.
	SetEffort(ctx context.Context, ws ids.WorkspaceID, level conversationv1.AgentEffortLevel) error
	// UpdateRemoteControlMode records the remote-control mode a change leaves on
	// the workspace (a toggle resolved from the mode read at that moment) and
	// answers it, putting it in force on the live shim, or starting a shim for
	// an on with none.
	UpdateRemoteControlMode(ctx context.Context, ws ids.WorkspaceID, change sessionstate.RemoteControlChange) (bool, error)
	// UpdateTreeWrapColumns records the width the workspace's response trees
	// wrap to (nil clears it) and states it to the topbar.
	UpdateTreeWrapColumns(ctx context.Context, ws ids.WorkspaceID, columns *uint32) error
	// UpdateQueueBypassMode takes or releases the workspace's queue bypass mode
	// and answers whether it holds the mode afterwards: the repository's merge
	// queue hard-stopped in its name when it takes the mode
	// (LetQueueThroughAfterBypassTurn lets it through), and the workspace
	// switched to the conversation that lands the way the mode says
	// (queuebypass.go).
	UpdateQueueBypassMode(ctx context.Context, ws ids.WorkspaceID, change workspaceapi.QueueBypassChange, bypassContext workspaceapi.QueueBypassContext) (bool, error)
	// RestateProductionChecks states the production-check standing of the
	// repository SCOPE names on the topbar chip of each of its open workspaces,
	// after a pause or a resume changed it (productionchecks.go).
	RestateProductionChecks(ctx context.Context, scope mergeapi.RepositoryScope) error
	// SetDefaultModel makes a model the topbar's selector served the default of
	// the LOGIN the workspace's session spends as: every new session on that
	// account root starts under it.
	SetDefaultModel(ctx context.Context, ws ids.WorkspaceID, model string) error
	// RetryVendorError asks the workspace's shim for its scheduled vendor-error
	// retry now (RET in an empty composer) and answers the shim's judgment
	// whole.
	RetryVendorError(ctx context.Context, ws ids.WorkspaceID) (*shimv1.RetryVendorErrorNowResponse, error)
	// SelectAccount makes the workspace's session spend as the named account
	// root: the choice is recorded on the session row and the session is then
	// bounced through the restart verb's own engine, which is what carries the
	// vendor transcript into the new root.
	SelectAccount(ctx context.Context, ws ids.WorkspaceID, configDir string) (bool, error)
	// SetPermissionMode switches the permission mode through the same path,
	// validating the mode against exactly what the topbar's picker served.
	SetPermissionMode(ctx context.Context, ws ids.WorkspaceID, mode string) error
	// Interrupt stops what the target names and ANSWERS with what it stopped:
	// the interrupted turn, the number of detached items stopped, or "nothing
	// was running", which is a success and not a failure.
	Interrupt(ctx context.Context, ws ids.WorkspaceID, target workspaceapi.InterruptTarget, confirm bool) (workspaceapi.InterruptOutcome, error)
	// RollBack performs a confirmed rollback (rollback.go): the vendor
	// conversation, the held prompts and the feed return to just before a
	// prompt, as one operation the prompt queue owns.
	RollBack(ctx context.Context, ws ids.WorkspaceID, req workspaceapi.RollbackRequest) (workspaceapi.RollbackResult, error)
	// AnswerPermission delivers the permission card's verdict.
	AnswerPermission(ctx context.Context, ws ids.WorkspaceID, answer *conversationv1.AgentAnswer) error
	// AnswerQuestion delivers the question card's answer, echoing the served
	// values.
	AnswerQuestion(ctx context.Context, ws ids.WorkspaceID, answer *conversationv1.AgentAnswer) error
	// UpdateQuestionDraft applies one click to a standing question card's
	// daemon-owned draft and, when the click answered the batch's last question,
	// delivers the batch (askdraft.go).
	UpdateQuestionDraft(ctx context.Context, ws ids.WorkspaceID, ask string, edit viewapi.QuestionEdit) error
	// OpenExternal opens a clicked link in the pinned external browser.
	OpenExternal(ctx context.Context, ws ids.WorkspaceID, url string) error
	// OpenInEditor RELAYS a web link click onto the workspace's host stream
	// verbatim.
	OpenInEditor(ctx context.Context, ws ids.WorkspaceID, path string, line *uint32) error
	// OpenDaemonFileInEditor relays an open of a file the DAEMON holds for the
	// workspace -- outside its worktree, a merge's test log -- onto the host
	// stream.
	OpenDaemonFileInEditor(ctx context.Context, ws ids.WorkspaceID, path string) error
	// OpenCommitLogInEditor relays a click on a landed merge's commit onto the
	// host stream verbatim: Emacs opens the branch's log in the repository with
	// point on the commit.
	OpenCommitLogInEditor(ctx context.Context, ws ids.WorkspaceID, target *zettelv1.OpenInEditorCommitLog) error
	// RunInTerminal relays a click on a shell code block's run control onto the
	// host stream verbatim: Emacs runs the command in its terminal popup.
	RunInTerminal(ctx context.Context, ws ids.WorkspaceID, target *zettelv1.OpenInEditorTerminalCommand) error
	// OpenFeedLink resolves a non-web link clicked in a prompt or response
	// bubble (OpenInEditorFeedLink's order) and relays the file it names exactly
	// as OpenInEditor relays a workspace file.
	OpenFeedLink(ctx context.Context, ws ids.WorkspaceID, href string, report bool) (*workspaceapi.UnresolvedLink, error)
	// AskAboutCard hands QUESTION, a `?` question about CARD from its asker, to
	// the workspace already addressing the card's questions, through SEND, or to
	// an intake workspace created for it in the repository Zettel's own checkout
	// is in, and answers the recipient (intake.go).
	AskAboutCard(ctx context.Context, card workspacestate.IntakeCard, key, question string, send workspaceapi.CardQuestionSend) (workspaceapi.CardQuestionAnswer, error)
	// BeginCardQuestion records that the prompt ASKER sent under KEY is a
	// question about a card, before its key is claimed for the hand-off.
	BeginCardQuestion(ctx context.Context, asker ids.WorkspaceID, key string) error
	// CardQuestionBegun reports whether BeginCardQuestion recorded the prompt
	// ASKER sent under KEY.
	CardQuestionBegun(ctx context.Context, asker ids.WorkspaceID, key string) (bool, error)
	// ListTranscripts answers every vendor conversation filed under the
	// workspace's own directory, so a person can choose which one it runs.
	ListTranscripts(ctx context.Context, ws ids.WorkspaceID) ([]*zettelv1.WorkspaceTranscript, error)
	// BindSession points the workspace at a different conversation in its own
	// directory: validated against a fresh listing, refused while a turn is in
	// flight, then the session is stopped, the binding recorded, and a new
	// session started through the ORDINARY resume path so a cold conversation
	// parks at its cold gate. progress receives the bind's stages; nil reports
	// nothing.
	BindSession(ctx context.Context, ws ids.WorkspaceID, vendorSessionID string, progress workspaceapi.BindProgress) error
}

// Ownership answers whether this daemon serves a workspace
// (workspace.Ownership).
type Ownership interface {
	// Standing reports whether this daemon serves the workspace.
	Standing(ctx context.Context, ws ids.WorkspaceID) (workspaceapi.Standing, error)
	// AwaitAdopted waits, within the rollout's adoption bound, until the
	// workspace's standing is no longer StandingNotYetAdopted, and answers the
	// standing it reached.
	AwaitAdopted(ctx context.Context, ws ids.WorkspaceID) (workspaceapi.Standing, error)
	// Created records that this daemon minted the workspace, which makes it
	// owned here from its creation, whatever rollout is in flight.
	Created(ws ids.WorkspaceID)
}

// HostRelay is the host-push relay the workspace verbs hold
// (workspace.HostRelay): what the server is asked to be, so its methods are
// that interface's.
type HostRelay interface {
	// OpenInEditor pushes the open_in_editor arm to the workspace's host stream.
	OpenInEditor(ws ids.WorkspaceID, path string, line *uint32)
	// OpenCommitLog pushes the open_commit_log arm to the workspace's host
	// stream.
	OpenCommitLog(ws ids.WorkspaceID, target *zettelv1.OpenInEditorCommitLog)
	// RunInTerminal pushes the run_in_terminal arm to the workspace's host
	// stream.
	RunInTerminal(ws ids.WorkspaceID, target *zettelv1.OpenInEditorTerminalCommand)
	// ReloadWebapp pushes the reload_webapp arm.
	ReloadWebapp(ws ids.WorkspaceID)
	// PublishHostWorkspace recomposes and republishes the workspace's host
	// STATE.
	PublishHostWorkspace(ws ids.WorkspaceID)
	// ReturnFeedToTail ends the workspace's feed reply selection with
	// `return_to_tail`, because the user just switched to the workspace: a
	// switch lands on the newest row with the follow re-armed (owner ruling,
	// 2026-10-02), and a standing selection holds the follow off.
	ReturnFeedToTail(ws ids.WorkspaceID)
}

// MergeQueue is the merge queue of every repository (merge.Orchestrator).
type MergeQueue interface {
	// ObserveTestRun reads a workspace's own test run in a worktree for races:
	// every test it passed on the inputs a merge gate failed it on is a race
	// finding of the worktree's repository (racefindings.go).
	ObserveTestRun(ctx context.Context, dir string, workspace ids.WorkspaceID, units []*testrunv1.TestRunUnitEnded)
	// RecordDirectLanding records a landing land-direct.sh made on a
	// repository's main branch, classified by the daemon's own state, and
	// answers the path recorded (landings.go).
	RecordDirectLanding(ctx context.Context, report mergeapi.DirectLanding) (mergestate.LandingPath, error)
	// Landings answers the scoped repository's landings in [since, until], the
	// queue's apart from every other (landings.go).
	Landings(ctx context.Context, scope mergeapi.RepositoryScope, since, until time.Time) (mergeapi.LandingsWindow, error)
	// Summary answers each scoped repository's queue as the merge queue summary
	// tells it (every repository's when SCOPE is nil).
	Summary(ctx context.Context, scope *mergeapi.RepositoryScope) ([]mergeapi.SummaryFacts, error)
	// Enqueue records a merge request.
	Enqueue(ctx context.Context, req mergeapi.Request) error
	// Pause stops the queue from starting new merges; an in-flight merge runs
	// on.
	Pause(ctx context.Context, scope *mergeapi.RepositoryScope, by mergeapi.Pauser) error
	// HardStop pauses as Pause does, scoped the same, and stops the work the
	// queues' merges are doing now: the turn of each merge suspended at a fixing
	// attempt or a conflict resolution, and of each waiting merge's background
	// rebase, is interrupted (UpdateMergeQueuePause.hard).
	HardStop(ctx context.Context, scope *mergeapi.RepositoryScope, by mergeapi.Pauser) error
	// Unpause resumes starting merges, with the same scoping as Pause.
	Unpause(ctx context.Context, scope *mergeapi.RepositoryScope) error
	// Status answers each registered repository's queue as it stands, its
	// started merges' steps filled in: the one repository a scope names (an
	// unknown one refused as unknown_repository), or every registered one for a
	// nil scope.
	Status(ctx context.Context, scope *mergeapi.RepositoryScope) ([]mergeapi.QueueStatus, error)
	// SetContextOptimization changes what the queue of the repository SCOPE
	// names does to the context of a workspace entering it, durably; a merge
	// already in the queue keeps the model it entered on.
	SetContextOptimization(ctx context.Context, scope mergeapi.RepositoryScope, change mergeapi.ContextOptimizationChange) error
	// SetBatching turns the batching of the queue of the repository SCOPE names
	// on or off, durably (batching.go).
	SetBatching(ctx context.Context, scope mergeapi.RepositoryScope, on bool) error
	// ChooseBatch is merge queue lead WS's choice of the next batch it was asked
	// for: the merges NAMES, in landing order, because WHY, repaired by a
	// mediator made for them as NAME, empty for one merge alone (batchround.go).
	ChooseBatch(ctx context.Context, ws ids.WorkspaceID, names []string, name, why string) error
	AddToBatch(ctx context.Context, ws ids.WorkspaceID, batch string, names []string, name, why string) error
	DropFromBatch(ctx context.Context, ws ids.WorkspaceID, merge, why string) error
	// HoldDeploys holds the deploy stage of the repository SCOPE names, durably:
	// its deploys keep running their pre- and post-deploy stages and skip their
	// deploy hook.
	HoldDeploys(ctx context.Context, scope mergeapi.RepositoryScope) error
	// ReleaseDeploys ends the hold of the repository SCOPE names, and runs its
	// deploy hook once when a deploy skipped it and the hook is a script.
	ReleaseDeploys(ctx context.Context, scope mergeapi.RepositoryScope) (mergeapi.DeployRelease, error)
	// PauseProduction pauses the production checks of the repository SCOPE
	// names: its undecided spans are dropped, a span brief still held for its
	// repository lead is retired, and the lead's running turn is interrupted
	// (zettel.v1.UpdateProductionPause.pause).
	PauseProduction(ctx context.Context, scope mergeapi.RepositoryScope) (mergeapi.ProductionPaused, error)
	// ResumeProduction resumes them; the first landing after it starts them
	// again (zettel.v1.UpdateProductionPause.resume).
	ResumeProduction(ctx context.Context, scope mergeapi.RepositoryScope) error
	// RunProduction tells the repository lead of the repository SCOPE names to
	// run an on-demand check of everything the log-site tally keeps, and answers
	// the lead told (productionrun.go; zettel.v1.RunProductionCheck).
	RunProduction(ctx context.Context, scope mergeapi.RepositoryScope) (ids.WorkspaceID, error)
	// RollOutLanding is a deploy hook's ask for the rollout of what its deploy
	// landed: registered on the running deploy LEDGER names, fired at its
	// teardown, and answered true; with no ledger, started at once and answered
	// false.
	RollOutLanding(ctx context.Context, ledger ids.LeaseID) (bool, error)
	// Evict removes a workspace's merge from the queue.
	Evict(ctx context.Context, ws ids.WorkspaceID) error
	// GiveUp ends WS's merge at its own agent's word, from a repair turn the
	// queue gave it, saying REASON (giveup.go).
	GiveUp(ctx context.Context, ws ids.WorkspaceID, reason string) error
	// AlreadyLanded records WS's own agent's declaration, from the conflict
	// resolution the queue gave it, that the target already carries all of its
	// branch's work, saying REASON (alreadylanded.go).
	AlreadyLanded(ctx context.Context, ws ids.WorkspaceID, reason string) error
	// DroppedCommit records WS's own agent's declaration, from the conflict
	// resolution the queue gave it, that its rebase drops COMMIT on purpose,
	// saying REASON (droppedcommit.go).
	DroppedCommit(ctx context.Context, ws ids.WorkspaceID, commit, reason string) error
	// OffQueueMergeNamed answers the workspace whose request off its queue NAME
	// names, one the status leaves out included (offqueue.go).
	OffQueueMergeNamed(ctx context.Context, name string) (ids.WorkspaceID, error)
	// Requeue puts a merge that left its queue without landing back in line as
	// itself: the same workspace, branch and request (offqueue.go).
	Requeue(ctx context.Context, req mergeapi.Requeue) (mergeapi.Requeued, error)
	// Discard ends a request standing off its queue without landing it
	// (offqueue.go): only the request goes.
	Discard(ctx context.Context, ws ids.WorkspaceID) error
	// Subscribe records SUBSCRIBER's subscription to the queue of the repository
	// SCOPE names (every repository's for nil), standing in for the one it holds
	// in that scope, and answers whether it replaced one.
	Subscribe(ctx context.Context, subscriber ids.WorkspaceID, scope *mergeapi.RepositoryScope) (bool, error)
	// Unsubscribe ends SUBSCRIBER's subscription in SCOPE, and only there.
	Unsubscribe(ctx context.Context, subscriber ids.WorkspaceID, scope *mergeapi.RepositoryScope) error
	// Move moves a workspace's waiting merge one place up or down its queue,
	// past the nearest waiting merge on that side.
	Move(ctx context.Context, ws ids.WorkspaceID, move mergestate.MergeMove) error
	// MoveTo moves WS's waiting merge directly to SIDE of ANCHOR's waiting merge
	// on the same queue (UpdateMergeQueueMoveTo), answering whether it moved.
	MoveTo(ctx context.Context, ws, anchor ids.WorkspaceID, side mergestate.MergeSide) (bool, error)
	// Place moves WS's waiting merge to PLACE among the merges waiting on its
	// queue -- front, back, behind a merge in line named as the queue lists it,
	// or a waiting index -- in one store transaction (UpdateMergeQueueMove),
	// answering whether it moved.
	Place(ctx context.Context, ws ids.WorkspaceID, place mergeapi.MovePlace) (bool, error)
	// AnswerQueueOffer answers the merge-queue question an interrupt raised:
	// evict the merge (a running one is abandoned, as Evict does), move it to
	// the front of the merges waiting in its queue, or leave the queue as it is.
	AnswerQueueOffer(ctx context.Context, ws ids.WorkspaceID, answer mergeapi.QueueOfferAnswer) error
	// MergeWorksIn reports whether the queue is working on WS's merge: it is
	// admitted, or it repairs out of line.
	MergeWorksIn(ctx context.Context, ws ids.WorkspaceID) (bool, error)
	// InterruptTab stops the turn an AGENTIC merge tab of REQUESTER's feed draws
	// (zettel.v1.InterruptRequest.merge_tab): the requester's own turn.
	InterruptTab(ctx context.Context, requester ids.WorkspaceID, tab feedid.Ref) (bool, error)
	// TestLogPath resolves the test log a merge bubble named by token, for that
	// workspace.
	TestLogPath(ctx context.Context, ws ids.WorkspaceID, token string) (string, error)
	// DecideDeployCheck is the chain's intake WS's decision on the deploy its
	// chain owes a check of (deploycheck.go).
	DecideDeployCheck(ctx context.Context, ws ids.WorkspaceID, d mergeapi.Decision) error
	// DecideProduction is repository lead WS's decision on the span it was told
	// (production.go): nothing to do, or the children it dispatches, made and
	// recorded whole or not at all.
	DecideProduction(ctx context.Context, ws ids.WorkspaceID, d mergeapi.ProductionDecisionRequest) ([]workspacestate.Workspace, error)
	// DispatchApprovedProduction is repository lead WS's dispatch of the
	// children the user approved from an on-demand run, apart from any span and
	// whatever the pause (production.go).
	DispatchApprovedProduction(ctx context.Context, ws ids.WorkspaceID, d mergeapi.ProductionDecisionRequest) ([]workspacestate.Workspace, error)
	// FoldProduction folds repository lead WS's open child FOLDED into its open
	// child SURVIVING (production.go).
	FoldProduction(ctx context.Context, ws, folded, surviving ids.WorkspaceID) error
	// IgnoreRecords records KIND as a kind of log record the deploy checks leave
	// out, on the word of merge queue lead WS; UnignoreRecords withdraws the
	// kind of OPERATION whose message holds MESSAGECONTAINS.
	IgnoreRecords(ctx context.Context, ws ids.WorkspaceID, kind deploystate.IgnoredRecordKind) error
	UnignoreRecords(ctx context.Context, ws ids.WorkspaceID, operation, messageContains string) error
	// ReleaseEscalation releases the hold a repository's escalation puts on its
	// queue (remediationfinish.go); a remediation finish of the lead that stands
	// holds it still.
	ReleaseEscalation(ctx context.Context, scope mergeapi.RepositoryScope) error
	// LandsDirectly answers whether WS's finish lands directly
	// (FinishRemediation): a deploy remediation a fix is dispatched to, or a
	// deploy escalation workspace the daemon made.
	LandsDirectly(ctx context.Context, ws ids.WorkspaceID) (bool, error)
	// FinishRemediation runs remediation workspace WS's finish: the full gate,
	// the direct landing and the deploy, each step recorded before it starts
	// (remediationfinish.go).
	FinishRemediation(ctx context.Context, ws ids.WorkspaceID, version *mergestate.VersionIncrement) error
	// EnterTestService puts RUN, a run on the test service that is no gate's (a
	// redundancy measurement), under the same hold: it waits out a restart
	// standing now, and answers the context the run's start and watch take,
	// which the next restart cuts with the cause ErrTestServiceRestart, and the
	// leave the caller calls once it is done.
	EnterTestService(ctx context.Context, run string) (context.Context, func(), error)
}

// ShutdownSchedule is the daemon's scheduled shutdown (drain.Controller).
type ShutdownSchedule interface {
	// Schedule puts a drain-and-exit schedule in force, replacing any current
	// one, and publishes drain_scheduled to every WatchDaemon subscriber.
	Schedule(ctx context.Context, s deploystate.DrainSchedule) error
	// Cancel clears the schedule in force and publishes drain_cancelled.
	Cancel(ctx context.Context) error
	// ShutdownNow announces an immediate shutdown and exits once the in-flight
	// writes are done.
	ShutdownNow(ctx context.Context, reason *zettelv1.DrainReason) error
	// CycleDown stands an idle session down after the keep-alive asked at BEAT
	// (owner ruling, 2026-10-26; cycle.go): never under a turn or live detached
	// work, never for the workspace the user is looking at, never for one whose
	// remote control is on (read at the attempt), and never once a real turn has
	// run since the beat.
	CycleDown(ws ids.WorkspaceID, beat time.Time)
}

// ShutdownAnnouncer publishes the shutdown schedule onto every WatchDaemon
// stream (drain.Announcer).
type ShutdownAnnouncer interface {
	// DrainScheduled publishes the standing schedule.
	DrainScheduled(push *zettelv1.DaemonDrainScheduled)
	// DrainCancelled publishes the schedule's cancellation.
	DrainCancelled(push *zettelv1.DaemonDrainCancelled)
	// ShutdownAnnounced publishes the stand-down announcement.
	ShutdownAnnounced(push *zettelv1.DaemonShutdownAnnounced)
}

// Rollout is the handover of workspaces between daemons (rollout.Controller).
type Rollout interface {
	// Settling answers when a workspace's move under way has settled, as a
	// caller asking the daemon that serves it waits for.
	promptroute.Settling
	// AdoptHost is Emacs's half of the rendezvous, called on the NEW daemon.
	AdoptHost(ctx context.Context, ws ids.WorkspaceID) error
	// AcceptHanded arms this daemon's rendezvous for WS, a workspace the older
	// daemon OUTGOING is about to move here, with the participants it expects
	// (AcceptHandedWorkspace).
	AcceptHanded(ctx context.Context, ws ids.WorkspaceID, outgoing ids.InstanceID, expected deployapi.Participants) error
	// AdoptWeb is the webview's half of the same rendezvous.
	AdoptWeb(ctx context.Context, ws ids.WorkspaceID) error
	// RendezvousArmed reports whether this daemon holds an adopt rendezvous for
	// WS that it armed as the JOINING daemon.
	RendezvousArmed(ws ids.WorkspaceID) bool
	// AwaitAdopted waits, within Deps.AdoptionWaitBound, until WS's standing is
	// no longer not_yet_adopted, and answers the standing it reached.
	AwaitAdopted(ctx context.Context, ws ids.WorkspaceID) (deployapi.Standing, error)
}

// WorkspacePusher tells a workspace's clients that it moves to another daemon
// (rollout.WorkspacePusher).
type WorkspacePusher interface {
	// PushTransferred pushes `transferred` on the workspace's HOST stream and
	// `transferred{address}` on its WEB stream.
	PushTransferred(ws ids.WorkspaceID, successorAddress string)
	// RetractTransferred withdraws the standing `transferred` notice once the
	// workspace is taken back, so it is neither replayed to a participant that
	// attaches here again nor left to swallow the next transfer's identical
	// notice.
	RetractTransferred(ws ids.WorkspaceID)
	// PushReloadWebapp pushes the EMPTY reload_webapp arm on the workspace's
	// host stream: no address rides it, because the daemon is not changing.
	PushReloadWebapp(ws ids.WorkspaceID)
	// EndPageStreams ends every web page's stream this daemon holds with its
	// planned ending, once the successor accepts on the shared address: the
	// handover's promotion, after which a page's one reattach can reach only the
	// successor.
	EndPageStreams()
	// RelayEditors stands every Emacs linked to this daemon on the other live
	// daemons it does not stand on yet, the handover's successor among them, and
	// returns once each stands it or never will, bounded by
	// daemonpeers.CallBound.
	RelayEditors()
	// MoveEditorsToSuccessor tells every Emacs linked to this daemon that the
	// successor accepts on the shared address now: each dials it keeping its
	// stream here until the successor stands it here in its place.
	MoveEditorsToSuccessor()
}

// ParticipantSource answers which of a workspace's two streams are held
// (rollout.ParticipantSource).
type ParticipantSource interface {
	// Participants reports which of the workspace's two streams have a holder
	// right now.
	Participants(ws ids.WorkspaceID) deployapi.Participants
}

// DeployClients is the connected clients as a deploy reads and reloads them
// (deploy.Clients).
type DeployClients interface {
	// EmacsBuilds answers every open Emacs stream's reported elisp build.
	EmacsBuilds() []deployapi.EmacsClient
	// PushReloadElisp pushes reload_elisp to the named Emacs streams and answers
	// how many it reached.
	PushReloadElisp(streams []string, moduleRoot, build string) int
	// WebviewBuilds answers, per workspace, the webapp build every open webview
	// of it reported.
	WebviewBuilds() map[ids.WorkspaceID][]string
	// PushReloadWebappBuild pushes reload_webapp on one workspace's host stream,
	// naming the webapp build the deploy brings, and answers how many Emacs host
	// streams of the workspace it reached.
	PushReloadWebappBuild(ws ids.WorkspaceID, build string) int
	// WebhostPages answers what every standing web view host page stream stated
	// of itself: its webapp build and its reload generation.
	WebhostPages() []*zettelv1.WebhostPage
	// PushReloadWebhost pushes reload_webhost to every Emacs, naming the webapp
	// build the deploy brings, and answers how many it reached.
	PushReloadWebhost(build string) int
}

// FeedViews is every workspace's feed (feed.Resolver).
type FeedViews interface {
	// Tail opens the live row stream for one feed, pinned to the token minted by
	// the OpenFeed that served this reader's page.
	Tail(ctx context.Context, ws ids.WorkspaceID, feed feedid.Feed, token *zettelv1.FeedWatchToken) (viewapi.Tail, error)
	// OpenPage answers OpenFeed: the NEWEST page of one feed, plus the watch
	// token the tail echoes, plus — for the root feed only, nil otherwise —
	// the held section as it stands at the token's pin.
	OpenPage(ctx context.Context, ws ids.WorkspaceID, feed feedid.Feed) (*frontendv1.FeedPage, *zettelv1.FeedWatchToken, *frontendv1.FeedHeld, error)
	// OlderPage answers GetFeedPage's older_than arm: the page of rows sorting
	// before oldestHeld, the order key of the oldest row the reader holds.
	OlderPage(ctx context.Context, ws ids.WorkspaceID, feed feedid.Feed, oldestHeld string) (*frontendv1.FeedPage, error)
	// LoadThrough answers LoadFeedThrough: the root feed walked older from
	// directly above oldestHeld (from the newest page when nil), page by page
	// — each handed to emit as it is served — until the target row is served
	// (loadthrough.go).
	LoadThrough(ctx context.Context, ws ids.WorkspaceID, oldestHeld *string, target *frontendv1.FeedId, emit func(*frontendv1.FeedPage) error) (*frontendv1.FeedId, error)
	// FindRow loads older pages of the feed ROW is on until ROW is held, so a
	// caller that drew no page can read its text.
	FindRow(ctx context.Context, ws ids.WorkspaceID, row *frontendv1.FeedId) error
	// LoadOlder loads the root feed's next older store page for a feature that
	// reads held rows past the oldest loaded one, pushing its rows to every
	// tail; false when nothing older can be loaded (loadthrough.go).
	LoadOlder(ctx context.Context, ws ids.WorkspaceID) (bool, error)
	// ReadNewest reads the root feed's newest page WHOLE for a workspace being
	// opened (OpenTabs' conversation read): the page and the turn prompts its
	// rows belong to, through the same loading a reader's open takes, and pushed
	// to every tail.
	ReadNewest(ctx context.Context, ws ids.WorkspaceID) error
	// SentPrompt draws, durably, the ONE row a workspace's feed shows for a
	// prompt its agent sent one or several workspaces (the daemon takes the
	// send itself): headed by every recipient's name then a right arrow, with
	// how it fared at each (turnsender.go).
	SentPrompt(sender ids.WorkspaceID, key string, said *conversationv1.UserSaid, to []viewapi.SentTo)
	// HostAsk answers the root feed's oldest standing ask as the host view
	// carries it (zettel.v1.HostWorkspace.ask), nil when none stands; a released
	// workspace keeps answering the ask that stood at its release.
	HostAsk(ws ids.WorkspaceID) *zettelv1.HostAsk
	// WatchHostAsks yields every workspace whose HostAsk moved, from this call
	// on, until ctx is cancelled.
	WatchHostAsks(ctx context.Context) (<-chan ids.WorkspaceID, func())
	// FinalResponses answers the workspace's ordered selectable final-response
	// rows — the ones drawn with the green final-answer border, oldest first
	// — for reply-to-a-past-response mode.
	FinalResponses(ws ids.WorkspaceID) []*frontendv1.FeedId
	// RollbackPrompts answers the prompt rows a rollback can reach, oldest
	// first: the prompts that open a turn of the workspace's own current
	// conversation, after its newest clear or compaction.
	RollbackPrompts(ws ids.WorkspaceID) []*frontendv1.FeedId
	// TurnBoundaries answers RollbackPrompts and FinalResponses as one sequence
	// in root-feed order, oldest first, each row with its kind.
	TurnBoundaries(ws ids.WorkspaceID) []viewapi.TurnBoundary
	// RollbackTarget answers what rolling back to just before a prompt row drops
	// — its turn and every later reachable turn — and the prompt as said;
	// false when the row is not a prompt a rollback can reach.
	RollbackTarget(ws ids.WorkspaceID, row *frontendv1.FeedId) (viewapi.RollbackTarget, bool)
	// RollbackChoices answers the prompts a rollback can reach, oldest first,
	// each with the context figure that stood just before it, for a reader to
	// choose among (zettel.v1 ListRollbackPrompts).
	RollbackChoices(ws ids.WorkspaceID) []viewapi.RollbackChoice
	// PromptFollowed reports whether agent output (a response bubble or a
	// purple-titled card) is drawn after the prompt row in the root feed:
	// whether rolling back to it drops anything a reader has seen.
	PromptFollowed(ws ids.WorkspaceID, row *frontendv1.FeedId) bool
	// LiveDetachedIn answers how many detached subagents and shells drawn in the
	// turns are still live: what a files-restoring rollback stops.
	LiveDetachedIn(ws ids.WorkspaceID, turns []ids.TurnID) int
	// SelectableText answers the text of one selectable root-feed row
	// (FeedRow.selectable: a prompt or a landed response bubble that is neither
	// a thinking bubble nor an interim response) as markdown, with whether it is
	// a prompt, and whether the feedid is selectable at all.
	SelectableText(ws ids.WorkspaceID, id *frontendv1.FeedId) (viewapi.RowText, bool)
	// EntryTarget answers the root-feed response row the entry answering LABEL
	// of the user prompt row ID answers, by the rule a sent prompt's entries are
	// bound by.
	EntryTarget(ws ids.WorkspaceID, id *frontendv1.FeedId, label string) (*frontendv1.FeedId, bool)
	// ComposerTargets answers, for each of LABELS in order, the response row an
	// entry answering it targets in a prompt not yet sent that replies to REPLY
	// (nil for none), or nil where it targets nothing: the rule a sent prompt's
	// entries are bound by (composer.go).
	ComposerTargets(ws ids.WorkspaceID, reply *frontendv1.FeedId, labels []string) []*frontendv1.FeedId
	// ResponseBranches answers the branches LABELS name in the root-feed
	// response row ID as the unicode tree they make with their ancestors
	// (branches.go). ok is false for a row that is no such response, empty
	// LABELS, or a label the response's trees hold no node of.
	ResponseBranches(ws ids.WorkspaceID, id *frontendv1.FeedId, labels []string) (string, bool)
	// ResponseNode answers whether the root-feed response row ID's tree holds a
	// node labelled LABEL, as last published: false for a row that is no such
	// response, or holds no such node (composer.go).
	ResponseNode(ws ids.WorkspaceID, id *frontendv1.FeedId, label string) bool
	// EntryNeighbor answers the label of the node WAY from the entry answering
	// LABEL, in the tree that entry targets: the next node, the previous one, or
	// the node's first child. ok is false when it targets no response or its
	// node has no neighbor that way (composer.go).
	EntryNeighbor(ws ids.WorkspaceID, reply *frontendv1.FeedId, label string, way viewapi.NeighborWay) (string, bool)
	// WatchLabelChanges yields every workspace whose root feed changed what a
	// composer's entry can target, from this call on, until ctx is cancelled.
	WatchLabelChanges(ctx context.Context) (<-chan ids.WorkspaceID, func())
	// BubbleText answers the text of one landed root-feed bubble (a prompt or a
	// landed response bubble, a thinking one included) as markdown, with whether
	// it is a prompt, whether or not the reader can select it.
	BubbleText(ws ids.WorkspaceID, id *frontendv1.FeedId) (viewapi.RowText, bool)
	// CardText answers the card a row of any of the workspace's feeds names,
	// quoted as a question about it quotes it, and false for a row that names no
	// card the resolver holds (cardquote.go).
	CardText(ws ids.WorkspaceID, row *frontendv1.FeedId) (viewapi.CardText, bool)
	// RevisableFinalResponse answers the settled final response a row of the
	// root feed names, with its unit and what it says now, and false for any
	// other row (revision.go).
	RevisableFinalResponse(ws ids.WorkspaceID, row *frontendv1.FeedId) (viewapi.RevisableResponse, bool)
	// SetMergeFold records the reader's fold on a merge bubble's head row and
	// restates the row with it (mergefold.go), and answers what became of the
	// fold.
	SetMergeFold(ws ids.WorkspaceID, id *frontendv1.FeedId, folded bool) mergefacts.MergeFoldOutcome
}

// FeedImages resolves the images a feed draws and a composer carries
// (feed.ImageSources).
type FeedImages interface {
	// Composer resolves an image the Emacs input window holds into what the
	// overlay draws, exactly as a prompt's image is resolved.
	Composer(block *conversationv1.ImageBlock) (*frontendv1.FeedImageBlock, error)
	// Drawn checks an image the webapp drew, echoed back: nil when its source is
	// one the feed serves or a url the feed would draw.
	Drawn(image *frontendv1.FeedImageBlock) error
}

// FooterViews is every workspace's footer (footer.Resolver).
type FooterViews interface {
	// SetParticipants states the OTHER TWO HOPS of connectivity truth: whether
	// this workspace's WatchHostWorkspace and WatchWebWorkspace streams are held
	// right now.
	SetParticipants(ws ids.WorkspaceID, host, web bool)
	// OpenFault installs one standing daemon fault.
	OpenFault(ws ids.WorkspaceID, fault viewapi.Fault)
	// Topic is the workspace's footer publication.
	Topic(ws ids.WorkspaceID) *publish.Topic[*frontendv1.FooterView]
}

// TopbarViews is every workspace's topbar (topbar.Resolver).
type TopbarViews interface {
	// SetParticipants states the OTHER TWO HOPS of connectivity truth: whether
	// this workspace's WatchHostWorkspace and WatchWebWorkspace streams are held
	// right now.
	SetParticipants(ws ids.WorkspaceID, host, web bool)
	// ContextWindow answers the window, in tokens, the context chip measures the
	// workspace's figure against: the vendor's stated window, else the assumed
	// 1,000,000.
	ContextWindow(ws ids.WorkspaceID) int64
	// Topic is the workspace's topbar publication.
	Topic(ws ids.WorkspaceID) *publish.Topic[*frontendv1.TopbarView]
	// StatusFacts answers the session facts the /status panel splices —
	// account, model and permission mode — reporting false before the session
	// has stated them.
	StatusFacts(ws ids.WorkspaceID) (viewapi.StatusFacts, bool)
	// ContextPanel resolves the /context panel from the SAME SessionContextUsage
	// fact the context chip resolves from, reporting false when the vendor has
	// answered none yet.
	ContextPanel(ws ids.WorkspaceID) (*frontendv1.ContextPanelView, bool)
	// McpPanel resolves the /mcp panel from the mcp_server healths the session
	// has stated, one row per server in first-named order.
	McpPanel(ws ids.WorkspaceID) *frontendv1.McpPanelView
}

// SidebarViews is the workspace roster (sidebar.Resolver).
type SidebarViews interface {
	// Visibility answers a workspace's visibility as the last render derived it
	// (visibility.go): the value the roster just published.
	Visibility(ws ids.WorkspaceID) onscreenstate.Visibility
	// AttachRecencyReach stands an Emacs WatchDaemon stream's recency reach,
	// empty until its first report, and answers the release the stream calls
	// when it ends.
	AttachRecencyReach(moved bool) (release func())
	// ReportRecencyReach replaces, WHOLE, the standing stream's recency reach
	// (zettel.v1.ReportRecencyReach): each open row whose workspace it names
	// carries that gutter (frontend.v1.RosterOpenRow.recency_gutter), and every
	// other row none.
	ReportRecencyReach(reach sidebarapi.RecencyReach) error
	// Revision answers the revision of the push last resolved (frontend.v1
	// RosterPush.revision), zero before any: every push at that revision or
	// later carries every change made before the call.
	Revision() uint64
	// MergedPage answers one page of merged workspaces' rows
	// (zettel.v1.ListMergedWorkspaces), resolved on demand under the lock from
	// the merged set the last push was resolved from, with that set's token.
	MergedPage(q sidebarapi.MergedPageQuery) (sidebarapi.MergedPage, error)
	// MergedRows answers every merged workspace's row as a page resolves it, in
	// registry order, with the last push, both under one lock, so no workspace
	// is in both.
	MergedRows() ([]*frontendv1.RosterRow, *frontendv1.RosterPush, bool)
	// MergedMentions answers what a workspace mention needs of every merged
	// workspace, nil before any registry: the roster's one set, shared by every
	// reader, answered under no lock and with no row resolved. A push is
	// published only after the set of its registry is in place.
	MergedMentions() *sidebarapi.MergedMentions
	// Topic is the one editor-global roster publication: each value a whole
	// RosterPush, EVERY STREAM SET, and a stream unchanged since the value
	// before carrying that value's own message, so a subscriber tells what
	// changed by pointer.
	Topic() *publish.Topic[*frontendv1.RosterPush]
}

// EditorFocus is Emacs's desktop focus, scoped to its WatchDaemon stream
// (desktopnotify.Focus).
type EditorFocus interface {
	// Attach stands an Emacs stream's focus, answering the release its stream
	// calls when it ends.
	Attach(focused bool) (release func())
	// Report moves the standing stream's focus, answering whether the report is
	// a focus gain, and hostapi.ErrNoEmacsStream when no stream stands.
	Report(focused bool) (gained bool, err error)
	// Focused reports whether a standing Emacs stream reports Emacs focused.
	Focused() bool
}
