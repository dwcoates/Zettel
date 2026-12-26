// Package workspace is the daemon's workspace verbs.
//
// Each verb delegates to wsm, gitclient, shimclient, the prompt queue and the
// resolvers; the policy lives here and nowhere else. Every verb keys its
// WorkspaceRef on `id` and REFUSES a ref whose `dir` disagrees with the
// registry. See ARCHITECTURE.md "workspace".
package workspace

import (
	"context"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"time"

	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/mergelogs"
	"zettel/daemon/internal/promptapi"
	"zettel/daemon/internal/sidebarapi"
	"zettel/daemon/internal/viewapi"
	repoconfigv1 "zettel/proto/repoconfig/v1"

	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/state/workspacestate"
	conversationv1 "zettel/proto/conversation/v1"
	shimv1 "zettel/proto/shim/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/account"
	"zettel/daemon/internal/claudesettings"
	"zettel/daemon/internal/creategate"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/drain"
	"zettel/daemon/internal/effortlevel"
	"zettel/daemon/internal/externalbrowser"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/gitclient"
	"zettel/daemon/internal/headless"
	"zettel/daemon/internal/health"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lifecycleconfig"
	"zettel/daemon/internal/netstate"
	"zettel/daemon/internal/prompts"
	"zettel/daemon/internal/pullrefs"
	"zettel/daemon/internal/readyworktrees"
	"zettel/daemon/internal/rollout"
	"zettel/daemon/internal/sessionwatcher"
	"zettel/daemon/internal/unconfigured"
	"zettel/daemon/internal/workspacesteps"
	"zettel/daemon/internal/wssummary"
	"zettel/logging/clock"
)

// Verbs is the whole verb surface. Each method is one rpc's body.
type Verbs interface {
	// Register records a workspace Emacs announced. Idempotent by normalized
	// dir.
	Register(ctx context.Context, dir string, facts workspacestate.RegisterFacts) (workspacestate.Workspace, error)
	// RegisterAll records every dir as Register would, one after another, and
	// republishes the roster once after the last. It answers one Registered per
	// dir, in order; each carries its own record or its own error.
	RegisterAll(ctx context.Context, dirs []string) []Registered
	// RegisterRepository records a repository resolved from ANY path inside it
	// (a file or a directory) through git's main worktree, AND registers that
	// main worktree as an open workspace through the same registration
	// RegisterWorkspace runs (owner ruling, 2026-09-14): a repository with no
	// workspace is not selectable, because `SPC p p' completes over live
	// workspaces. Idempotent on both halves; the answer's two bools report
	// which of them the registry already held, each an ANSWER rather than a
	// refusal.
	RegisterRepository(ctx context.Context, path string) (RegisteredRepository, error)
	// ForgetRepository makes Zettel stop knowing the repository PATH lies
	// in, resolved as RegisterRepository resolves it: every live session of
	// its workspaces is stood down, then the repository and every workspace
	// record under it are deleted in one transaction. No file is touched. A
	// repository the registry does not hold is unknown_repository; a merge
	// running or waiting is merge_pending, refused before anything changes.
	ForgetRepository(ctx context.Context, path string) (ForgottenRepository, error)
	// ForgetRepositoriesUnder forgets, as ForgetRepository does, every
	// registered repository whose main worktree is DIR or lies beneath it,
	// judging every refusal before any session is stood down. A directory
	// holding no registered repository answers an empty list.
	ForgetRepositoriesUnder(ctx context.Context, dir string) ([]ForgottenRepository, error)
	// CreateProject makes a NEW project from nothing: the directory NAME under
	// the tree KIND names, `git init` with an empty first commit, and then the
	// repository registered exactly as RegisterRepository registers one, its
	// main worktree opened as a workspace. A refusal or failure after the
	// directory was made removes it, so nothing is left half made.
	CreateProject(ctx context.Context, name string, kind ProjectKind) (RegisteredRepository, error)
	// HoldDirectory waits until the caller holds WS's directory gate, the one
	// right to restore, open or remove its directory, and answers what gives it
	// back. The merge queue holds it for each workspace a landing finishes, from
	// before the finish until the worktree is gone. A wait whose CTX ended, or a
	// gate that cannot be taken, is recorded for OP and answered, with nothing
	// held.
	HoldDirectory(ctx context.Context, op string, ws ids.WorkspaceID) (release func(), err error)
	// ReadyNaming says the user opened the create prompt PROMPT for a create
	// in REPODIR that will supply no name, so the naming call's process is
	// started while they type (namingready.go). It waits for nothing.
	ReadyNaming(repoDir, prompt string) error
	// UnreadyNaming says no create will ask the process started for the create
	// prompt PROMPT, because the prompt closed or its create was refused
	// before it was entered, and ends the process.
	UnreadyNaming(prompt string)
	// PublishRegistry publishes the roster's durable half once, from what the
	// registry holds right now. The start publishes it before anything is
	// served (PublishOpeningViews): the roster is otherwise published only as a
	// side effect of a verb, and a daemon nobody has asked anything of yet would
	// leave the one editor-global stream with nothing to deliver — including the
	// EMPTY roster, which is a roster.
	//
	// It is for a daemon that serves. The start calls PublishOpeningViews.
	PublishRegistry(ctx context.Context) error
	// PublishOpeningViews is PublishRegistry for the start, called once, before
	// anything is served: the same views, installed in the same order, from one
	// read of each kind of row and one of each fact the workspaces share, and
	// without binding again what BindViews bound.
	PublishOpeningViews(ctx context.Context) error
	// BringUpMadeLead brings up the views of the space's lead ID, whose owed
	// worktree was just made (internal/owedworktrees): its directory is bound and
	// its topbar's naming and account are installed. The roster's walks pass over
	// a lead that owes its worktree, so without it the lead's topbar would stay
	// blank until the next walk. A lead forgotten meanwhile has no views, and is
	// no failure. Every failure is recorded here.
	BringUpMadeLead(ctx context.Context, id ids.WorkspaceID) error
	// RepublishRoster re-reads the registry and installs the roster from it,
	// and does nothing else: no workspace's resolvers are bound again, no
	// naming or account is published again, and no missing directory is
	// settled. It is the republish for a component that changed one durable
	// fact (a branch's commit count, a park, a cache lapse), whose cost must
	// not grow with every workspace the registry holds, as PublishRegistry's
	// walk does. CAUSE names what changed, as `changed` on the install's records.
	RepublishRoster(ctx context.Context, cause string) error
	// BindViews binds every registered workspace whose directory exists on
	// every resolver that logs per workspace, and writes NOTHING. The boot
	// calls it FIRST, before any reconciliation step can raise or close a
	// fault: those reach the footer, and a footer record for an unbound
	// workspace is an invariant violation. PublishOpeningViews binds only what
	// changed since, once it has closed the rows whose directory is gone.
	BindViews(ctx context.Context) error
	// EnsureMainWorktrees registers, as its open lead, the main worktree of every
	// repository the registry holds without one, whose directory is on disk.
	// The boot calls it once its gone repositories are retired: a repository
	// is known exactly as long as its main worktree is a registered workspace.
	EnsureMainWorktrees(ctx context.Context) error
	// EnsureHomeRepository registers Zettel's own repository, the one the
	// checkout DIR lives in, with its main worktree open, when the registry
	// does not hold it: Zettel is always a known project. An empty DIR
	// registers nothing. The boot calls it before EnsureMainWorktrees.
	EnsureHomeRepository(ctx context.Context, dir string) error
	// FinishOwedPurges finishes every purge that stopped part way, leaving
	// one that fails again owed. The boot calls it before it reads the registry.
	FinishOwedPurges(ctx context.Context) error
	// TakeOwedPlacementNote answers the subsection placement note a
	// prompt-less root's first prompt owes, and the restore that owes it
	// again when the queue refuses the prompt (prompthandler.OwedPlacements).
	TakeOwedPlacementNote(ctx context.Context, ws ids.WorkspaceID) (string, bool, func(), error)
	// OpenThreads has the chat service open every chat thread, naming each
	// after its first question and abbreviating its questions; the threads
	// open on their own goroutine.
	OpenThreads(ctx context.Context) error
	// NameThread names a chat thread after its first question (the chat
	// service's Deps.Name).
	NameThread(ctx context.Context, ws ids.WorkspaceID, name string) error
	// SettleMissingDirectory settles an OPEN workspace whose directory a stat
	// found gone (statErr): recreated from its recorded branch, as an open of
	// it does, or closed by the daemon when there is nothing to restore from.
	// It answers whether the tree was recreated, and an error only when the
	// close could not be written. Every outcome is recorded under op, the
	// step that asked. One another daemon still serves, or a rename is moving,
	// is left alone.
	SettleMissingDirectory(ctx context.Context, op string, ws workspacestate.Workspace, statErr error) (bool, error)
	// SettleLeftDirectories settles what SettleMissingDirectory left alone,
	// once no other daemon runs and every interrupted move is finished. Every
	// failure is recorded there.
	SettleLeftDirectories(ctx context.Context)
	// Create materializes a new workspace: slug from the initial prompt by the
	// naming rule, branch, worktree, layout facts recorded, and REGISTRATION
	// ONLY AFTER MATERIALIZATION. It is EnterCreate, then the ticket's Run. A create
	// whose naming call the network blocked answers *NetworkWaitError: it is
	// held and completes once the network is restored.
	Create(ctx context.Context, spec CreateSpec) (workspacestate.Workspace, error)
	// EnterCreate puts a create's request in the pending-create set, making
	// the create or joining the identical one already pending
	// (pendingcreates.go). The ticket says which, and runs the create to its
	// answer (CreateTicket.Run).
	EnterCreate(spec CreateSpec) *CreateTicket
	// CreationCatalog answers the login a create in a repository spends as and
	// the model catalog that login last served (creationmodels.go): the models
	// a create may name.
	CreationCatalog(ctx context.Context, repoDir string) (CreationCatalog, error)
	// RecoverQueuedCreates takes up every create a previous daemon held for
	// the network. The daemon that writes the state calls it before it
	// admits a create: an incumbent at boot, a successor at its takeover.
	RecoverQueuedCreates(ctx context.Context) error
	// CreateThread makes a new learn chat thread named after its first
	// question and brings its session up (thread.go); the caller submits the
	// question.
	CreateThread(ctx context.Context, question string) (workspacestate.Workspace, error)
	// CreateLead makes the standing lead of ROLE of the repository at
	// REPODIR's merge queue lead, named workspacestate.MergeQueueLeadName, on AGENT's model, unprompted and in remote control
	// (deploychecks.go).
	CreateLead(ctx context.Context, repoDir string, agent *repoconfigv1.LeadAgent) (workspacestate.Workspace, error)
	// SetAutoCompaction records whether WS's session compacts itself and
	// switches a live session to it (autocompaction.go).
	SetAutoCompaction(ctx context.Context, ws ids.WorkspaceID, off bool) error
	// SetLeadAgent puts a standing lead on AGENT's model and effort
	// before a brief (deploychecks.go).
	SetLeadAgent(ctx context.Context, ws ids.WorkspaceID, agent *repoconfigv1.LeadAgent) error
	// CreateProductionChild makes a child of repository lead MEDIATOR:
	// a one-shot landing on the main branch at the front of the queue, on
	// opus, named NAME and commissioned with PROMPT (productionchildren.go).
	CreateProductionChild(ctx context.Context, repoDir string, lead ids.WorkspaceID, name, prompt string) (workspacestate.Workspace, error)
	// CreateBatchMediator makes the mediator NAME of a batch of merge queue lead
	// LEAD's: its child, unprompted, on CFG's model and effort. CloseBatchMediator
	// closes one whose batch is done, interrupting nothing (batchmediators.go).
	CreateBatchMediator(ctx context.Context, repoDir string, lead ids.WorkspaceID, name string, cfg *repoconfigv1.LeadAgent) (workspacestate.Workspace, error)
	CloseBatchMediator(ctx context.Context, ws ids.WorkspaceID) error
	// RequestCommandSupport composes the add-support brief from
	// prompts/add-support-slash-command.md — LOUD when the brief is absent —
	// and creates a support workspace through the ordinary standard form with
	// that brief as its initial prompt.
	RequestCommandSupport(ctx context.Context, ws ids.WorkspaceID, command string) (workspacestate.Workspace, error)
	// Open spawns a registered-but-closed workspace's session (spawn on mount
	// semantics). progress receives the open's stages as it reaches them, for
	// a caller relaying them to a client; nil reports nothing.
	Open(ctx context.Context, ws ids.WorkspaceID, progress OpenProgress) error
	// OpenToRevertMerge reopens a MERGED workspace as Open does and queues the
	// merge-revert brief into its session (OpenWorkspaceRequest.revert_merge).
	// A workspace whose merge has not landed is refused ArmNotMerged, and a
	// brief that cannot be composed ArmBriefMissing, both before anything is
	// opened.
	OpenToRevertMerge(ctx context.Context, ws ids.WorkspaceID, progress OpenProgress) error
	// Finish ends a workspace whose work was delivered or abandoned
	// (finish.go): its session ends, the finish is recorded with BY and
	// OUTCOME, and its worktree is removed in the background after the
	// answer. It REQUIRES QUIET: no turn in flight,
	// no live work, no queued merge. The refusal manifests in
	// the footer, not only in the answer. CHILDREN is the family rule it
	// applies: workspacestate.ChildrenHold refuses it over open children, and
	// workspacestate.ChildrenDeparent de-parents them in the finish's own write.
	Finish(ctx context.Context, ws ids.WorkspaceID, by workspacestate.FinishCause, outcome workspacestate.FinishOutcome, children workspacestate.ChildrenPolicy) error
	// FinishForced is Finish by the user over unfinished work
	// (finish.go): the running turn is interrupted, live work ends with the
	// session, the merges in the way leave their queues and the worktree goes
	// with whatever it holds. A held lease, and under workspacestate.ChildrenHold the
	// family rule, still refuse it.
	FinishForced(ctx context.Context, ws ids.WorkspaceID, outcome workspacestate.FinishOutcome, children workspacestate.ChildrenPolicy) error
	// UndoCreation takes back a workspace the daemon created and must not
	// keep: it is finished as abandoned, its worktree and branch destroyed,
	// and it is purged at once (purge.go).
	UndoCreation(ctx context.Context, ws ids.WorkspaceID) error
	// PurgeDue purges every finished workspace due at NOW (purge.go), oldest
	// first, leaving out the ones SKIP names, and answers what it purged,
	// when the next one is due, and the purges that failed.
	PurgeDue(ctx context.Context, now time.Time, skip func(ids.WorkspaceID) bool) (PurgePass, []PurgeFailure, error)
	// SetOneShot marks a workspace a one-shot, or unmarks it, as the asker
	// (nil for the user) asks, answering the completion directive a marked
	// workspace follows (standings.go).
	SetOneShot(ctx context.Context, ws ids.WorkspaceID, asker *ids.WorkspaceID, oneShot bool) (string, error)
	// TakeBackOneShot clears a marked workspace's one-shot mark because the
	// user took it back, as BY says (standings.go). SEND is the idempotency key
	// of the prompt that took it back, empty for a reopen: every try of one
	// send is one step in, so a prompt tried again does no more than it did
	// the first time. It answers whether it cleared a mark: the caller then
	// owes the roster a publish (RepublishRoster), once nobody waits on it.
	TakeBackOneShot(ctx context.Context, ws ids.WorkspaceID, by OneShotTakeBack, send string) (bool, error)
	// SetCorrespondence marks a workspace awaiting another, or clears the mark
	// with nil, as the asker (nil for the user) asks (standings.go).
	SetCorrespondence(ctx context.Context, ws ids.WorkspaceID, asker *ids.WorkspaceID, awaited *ids.WorkspaceID) error
	// AnswerDeployCheckColdGate answers a cold gate standing on a standing
	// deploy check by a compaction at once.
	AnswerDeployCheckColdGate(ctx context.Context, ws ids.WorkspaceID) error
	// CompactRequeuedMergeColdGate answers the cold gate standing on a
	// workspace whose merge was requeued, by a compaction
	// (deploychecks.go, answerColdGateByCompaction),
	// answering only once the answer's re-open has settled: whether the
	// session came up, or the failure.
	CompactRequeuedMergeColdGate(ctx context.Context, ws ids.WorkspaceID) (bool, error)
	// CompactDeployCheck compacts a standing deploy check's conversation by
	// Haiku now, answering whether it had one to compact.
	CompactDeployCheck(ctx context.Context, ws ids.WorkspaceID) (bool, error)
	// OweDeployCheckCompaction owes a standing deploy check's compaction to
	// its session's next start and ends the live session, starting none,
	// answering whether it had a conversation to compact and ran no turn.
	OweDeployCheckCompaction(ctx context.Context, ws ids.WorkspaceID) (bool, error)
	// DeployCheckContextTokens answers the tokens of context a deploy check's
	// conversation holds now (topbar.Resolver.ContextTokens).
	DeployCheckContextTokens(ws ids.WorkspaceID) int64
	// RefreshDeployCheck brings a standing fixer's worktree to its parent's
	// tip before a new brief.
	RefreshDeployCheck(ctx context.Context, ws ids.WorkspaceID) error
	// ResumeDeployCheck shows a backlogged deploy check workspace again.
	ResumeDeployCheck(ctx context.Context, ws ids.WorkspaceID) error
	// FinishDue reports whether WS has a standing finish request nothing
	// blocks (standingfinish.go).
	FinishDue(ctx context.Context, ws ids.WorkspaceID) (bool, error)
	// FinishSelf is the workspace's own agent finishing it as OUTCOME, which
	// always stands (finish.go): it finishes now when nothing blocks it and no
	// turn runs, and otherwise registers the standing finish request,
	// answering true when the asking turn is all it waits on, and what else it
	// waits on otherwise.
	FinishSelf(ctx context.Context, ws ids.WorkspaceID, outcome workspacestate.FinishOutcome, children workspacestate.ChildrenPolicy) (bool, *FinishWaits, error)
	// FinishStanding is a finish by BY as OUTCOME that stands when something
	// that clears on its own blocks it (standingfinish.go), answering nil when
	// it finished now and what the standing request waits on otherwise.
	FinishStanding(ctx context.Context, ws ids.WorkspaceID, by workspacestate.FinishCause, outcome workspacestate.FinishOutcome, children workspacestate.ChildrenPolicy) (*FinishWaits, error)
	// ReconsiderFinishRequest judges WS's standing finish request again and
	// finishes the workspace once nothing blocks it (StandingFinishes calls
	// it).
	ReconsiderFinishRequest(ctx context.Context, ws ids.WorkspaceID) error
	// ReconsiderFinishRequests judges every standing finish request again.
	ReconsiderFinishRequests(ctx context.Context) error
	// WithdrawFinishRequest withdraws WS's standing finish request, as BY
	// says, answering whether one stood.
	WithdrawFinishRequest(ctx context.Context, ws ids.WorkspaceID, by FinishWithdrawal) (bool, error)
	// RetireIntakeAtTurnEnd retires an intake workspace at each of its turns'
	// ends (IntakeRetirements calls it); any other workspace is left alone.
	RetireIntakeAtTurnEnd(ctx context.Context, ws ids.WorkspaceID) error
	// TellOwnedPullRequestsMerged tells WS, once, that every pull request it
	// owns has merged (linkstate.OwnedPullRequestsMerged), and that finishing it is
	// its own to do; nothing finishes it for its merged pull requests.
	// PullRequestEnded calls it on each followed pull request's merge.
	TellOwnedPullRequestsMerged(ctx context.Context, ws ids.WorkspaceID) error
	// RepublishLinks reads WS's links again and hands the topbar and the
	// sidebar what each draws of them, for a change to their pull requests'
	// subscriptions no links verb made (workspacelinks.go).
	RepublishLinks(ctx context.Context, ws ids.WorkspaceID) error
	// LinkFollowsOf asks the Watcher for the subscriptions WS's owned links
	// draw their follow with (LinksView).
	LinkFollowsOf(ctx context.Context, ws ids.WorkspaceID, links []linkstate.WorkspaceLink) LinkFollows
	// AddResponseLinks stores each of URLS, web links WS's settled RESPONSE
	// named, as a reference link of WS unless WS already holds it, titled by
	// the link titling call, which may retitle WS's other links in the same
	// write, and republishes the links when any changed (linktitles.go).
	AddResponseLinks(ctx context.Context, ws ids.WorkspaceID, urls []string, response string) error
	// PullRequestEnded takes the end of a pull request WS follows, merged or
	// closed: its links are republished, and a merge may tell it its owned
	// pull requests all merged (TellOwnedPullRequestsMerged). The pull request
	// watcher calls it on
	// every end.
	PullRequestEnded(ctx context.Context, ws ids.WorkspaceID, merged bool) error
	// LetQueueThroughAfterBypassTurn resumes the merge queue of the
	// repository whose queue bypass mode WS holds, when the pause standing on
	// it is WS's own, at the end of each of WS's turns (BypassTurnEnds calls
	// it).
	LetQueueThroughAfterBypassTurn(ctx context.Context, ws ids.WorkspaceID) error
	// Kill is the big red button for a session: forced session death, never
	// blocks; the workspace stays open and its data survives. It is BeginKill
	// and its Teardown, run in one call.
	Kill(ctx context.Context, ws ids.WorkspaceID) error
	// BeginKill is a kill's fast half: every refusal. Its Teardown kills the
	// session, and a caller that answered its client in between runs it
	// detached.
	BeginKill(ctx context.Context, ws ids.WorkspaceID) (Teardown, error)
	// Restart bounces the workspace's shim IMMEDIATELY, always: it ends any
	// vendor-start retry run, force-ends the running turn with a bounded call,
	// asks the rollout for a FORCED bounce, and pushes the reload_webapp once
	// the bounce is done. A workspace with no session is restarted by the
	// bounce bringing one up.
	Restart(ctx context.Context, ws ids.WorkspaceID) error
	// OnSignedIn takes a completed sign-in for the workspace's account root
	// (internal/signin): a start the vendor rejected for the credential is
	// retried through Restart, off the caller's goroutine.
	OnSignedIn(ws ids.WorkspaceID)
	// RestartWhenIdle restarts the workspace once it is idle, interrupting
	// nothing: at once (answering the outcome) when nothing is in flight,
	// otherwise SCHEDULED with the bounce registry, which runs it when the
	// running turn and the detached work end.
	RestartWhenIdle(ctx context.Context, ws ids.WorkspaceID) (IdleRestart, error)
	// Status answers the workspace's status as an agent reads it, open or
	// closed (zettel.v1.WorkspaceStatus). An unregistered workspace is
	// refused as unknown_workspace.
	Status(ctx context.Context, ws ids.WorkspaceID) (*zettelv1.WorkspaceStatus, error)
	// Select records the user's switch to this workspace and clears its
	// attention marker. Idempotent. SW says whether the switch stamps the
	// selection instant or, as a step of a recency walk, leaves it, and when
	// the user's switch began.
	Select(ctx context.Context, ws ids.WorkspaceID, sw Switch) error
	// FollowStoredRegistry publishes the registry WSM stores at revision
	// STORED, when ANOTHER daemon sharing the state file wrote it (a
	// handover's predecessor and successor each serve a roster, and a verb
	// lands on whichever owns the workspace), and answers the revision the
	// roster then holds. A roster that already holds STORED is left alone,
	// with nothing read. Its install is every whole registry's, so it never
	// puts back a selection a select left, nor a registry older than the
	// roster's.
	FollowStoredRegistry(ctx context.Context, stored int64) (int64, error)
	// RecordInteraction records that the user interacted with this workspace
	// (KIND names how): its interaction instant is stamped durably and the
	// roster draws its row viewed until its next turn starts, on any status
	// (sidebar.Resolver.SetInteracted). A left_with_draft kind lowers it instead
	// (sidebar.Resolver.SetUnviewed). Idempotent, and it revives nothing:
	// interacting with a workspace's page is not prompting it. A workspace this
	// daemon does not serve is refused as transferring_away or not_yet_adopted.
	RecordInteraction(ctx context.Context, ws ids.WorkspaceID, kind Interaction) error
	// RecordLinkFollowed is RecordInteraction for a link the reader followed in
	// the workspace's page AT, which is told after the click is answered. A turn
	// started since is not viewed by it.
	RecordLinkFollowed(ctx context.Context, ws ids.WorkspaceID, at time.Time) error
	// SetPriority sets or clears the roster priority badge.
	SetPriority(ctx context.Context, ws ids.WorkspaceID, p *workspacestate.Priority) error
	// SetLink stores a link under its label and ownership, or relabels a
	// stored one (zettel.v1.ChangeWorkspaceLinksSet), subscribing the
	// workspace to an owned pull request, answering every link the workspace
	// then holds and republishing the name's link menu.
	SetLink(ctx context.Context, ws ids.WorkspaceID, url, label string, owned bool, announces string) ([]linkstate.WorkspaceLink, error)
	// RemoveLink removes one stored link, answering the rest.
	RemoveLink(ctx context.Context, ws ids.WorkspaceID, url string) ([]linkstate.WorkspaceLink, error)
	// ShowLinks names exactly the links the name's link menu shows, answering
	// every link.
	ShowLinks(ctx context.Context, ws ids.WorkspaceID, urls []string) ([]linkstate.WorkspaceLink, error)
	// RelabelLinks gives several stored links new labels in one write,
	// keeping their ownership, placement and recency.
	RelabelLinks(ctx context.Context, ws ids.WorkspaceID, labels []linkstate.LinkLabel) ([]linkstate.WorkspaceLink, error)
	// ClearLinks removes every stored link.
	ClearLinks(ctx context.Context, ws ids.WorkspaceID) ([]linkstate.WorkspaceLink, error)
	// SetName renames the workspace (zettel.v1.SetWorkspaceName), totally:
	// its branch and its worktree directory move with its name, at once when
	// nothing serves its session and at its next freeness otherwise. It
	// answers the name the workspace now has, with the workspace-name prefix
	// applied, and where the move stands, and republishes every surface that
	// draws the name.
	SetName(ctx context.Context, ws ids.WorkspaceID, name string) (Renamed, error)
	// HoldMove holds WS's directory for the move a rename owes it, and answers
	// what runs that move once nothing serves its session: the worktree, the
	// branch and the vendor's project folder, then the records. Each step
	// checks the disk first, so a move a crash interrupted is finished by
	// running it again. No owed move is nothing to do.
	//
	// A CALLER THAT ALSO HOLDS THE WORKSPACE'S STARTS TAKES THIS FIRST
	// (holdDirGate).
	HoldMove(ctx context.Context, ws ids.WorkspaceID) (deployapi.HeldMove, error)
	// TryHoldMove is HoldMove with no wait: false says something else holds
	// the directory.
	TryHoldMove(ws ids.WorkspaceID) (deployapi.HeldMove, bool, error)
	// MoveOwed reports whether a rename owes WS a move not yet under way.
	MoveOwed(ctx context.Context, ws ids.WorkspaceID) (bool, error)
	// FinishMovingMoves finishes, at boot and before the registry is read,
	// every owed move that had stood its workspace's shim down.
	FinishMovingMoves(ctx context.Context) error
	// SetSummary records the workspace's long and short summary of its task
	// and draws it in the topbar (zettel.v1.SetWorkspaceSummary),
	// answering the summary the workspace now has.
	SetSummary(ctx context.Context, ws ids.WorkspaceID, summary workspacestate.WorkspaceSummary) (workspacestate.WorkspaceSummary, error)
	// SetActivity records the one sentence saying what the workspace's last
	// turn did, which its status reads answer
	// (zettel.v1.SetWorkspaceActivity), answering the activity the
	// workspace now has.
	SetActivity(ctx context.Context, ws ids.WorkspaceID, activity string) (string, error)
	// SetBacklogged moves the workspace into the roster's backlog, or back
	// out of it, and republishes the roster.
	SetBacklogged(ctx context.Context, ws ids.WorkspaceID, backlogged bool) error
	// SetDisabled disables the workspace -- it accepts no prompt and runs no
	// session, and the one it runs is ended -- or enables it (disabled.go).
	SetDisabled(ctx context.Context, ws ids.WorkspaceID, disabled bool) error
	// StandDownDisabled ends every session a boot adopted for a disabled
	// workspace.
	StandDownDisabled(ctx context.Context) error
	// SetParent retargets the workspace's merge to parent's checkout (nil:
	// the repository's main checkout), records parent as its roster parent,
	// and republishes the roster. It tells the workspace's session NOTHING:
	// internal/retarget, its only caller, pairs it with the notice.
	SetParent(ctx context.Context, ws ids.WorkspaceID, retarget workspacestate.Retarget) (workspacestate.ParentChange, error)
	// FileIntoSpace files a workspace into a space, or into a new subsection
	// made with it, telling nobody (filing.go).
	FileIntoSpace(ctx context.Context, ws ids.WorkspaceID, filing workspacestate.Filing) error
	// RestoreParent undoes change unless a later retarget superseded it.
	RestoreParent(ctx context.Context, change workspacestate.ParentChange) error
	// Swap exchanges the places of workspaces ws and target in the registry
	// order, every other workspace keeping its own.
	Swap(ctx context.Context, ws, target ids.WorkspaceID) error
	// Move puts workspace ws onto target's tab in the arrangement's walk,
	// the tabs between shifting over; the two must be siblings there.
	Move(ctx context.Context, ws, target ids.WorkspaceID) error
	// FoldSpace records whether the space workspace lead leads (a
	// repository's, a subsection's, the one-shots', the merge queue's, or a
	// parent's children) is collapsed, republishes the roster, and on a
	// collapse hides the space's open workspaces, standing down those it does
	// not spare. A collapse over the current workspace selects the lead; an
	// unknown workspace is refused unknown_workspace.
	FoldSpace(ctx context.Context, lead ids.WorkspaceID, folded bool, requester FoldRequester) error
	// FoldMergedSection records whether the Recently Merged section is
	// collapsed and republishes the roster.
	FoldMergedSection(ctx context.Context, folded bool) error
	// FoldBacklog records whether the backlog is
	// collapsed and republishes the roster.
	FoldBacklog(ctx context.Context, folded bool) error
	// FoldOpenSection records whether the open-workspaces section is
	// collapsed and republishes the roster.
	FoldOpenSection(ctx context.Context, folded bool) error
	// ShowSection records which of Open, Recently Merged and Backlog the
	// section heading shows, and republishes the roster.
	ShowSection(ctx context.Context, section viewstate.ShownSection) error
	// SizeSections records the heights of the band sections a drag of the
	// rules between them changed, in one write, and republishes the roster.
	SizeSections(ctx context.Context, changes []viewstate.SectionHeightChange) error
	// CreateSubsection adds a named subsection at the bottom of a
	// repository's section and republishes the roster (arrange.go).
	CreateSubsection(ctx context.Context, repo ids.RepoID, name string) (workspacestate.Subsection, error)
	// CreateAgentSubsection adds a subsection a workspace's agent creates,
	// with the workspaces it gathers, and republishes the roster; it is
	// deleted once it holds no open workspace.
	CreateAgentSubsection(ctx context.Context, creator ids.WorkspaceID, name string, members []ids.WorkspaceID) (workspacestate.Subsection, error)
	// RenameSubsection relabels one subsection and republishes the roster.
	RenameSubsection(ctx context.Context, id ids.SubsectionID, name string) error
	// DeleteSubsection removes one subsection, its workspaces returning to
	// none, and republishes the roster.
	DeleteSubsection(ctx context.Context, id ids.SubsectionID) error
	// MoveSubsection moves one subsection among its repository's entries
	// (before a subsection, before a root in no subsection, or last) and
	// republishes the roster.
	MoveSubsection(ctx context.Context, id ids.SubsectionID, to viewstate.Anchor) error
	// MoveRepository moves one repository before another (nil: last) and
	// republishes the roster.
	MoveRepository(ctx context.Context, id ids.RepoID, before *ids.RepoID) error
	// MoveRepositoryBlock moves a parent's block of one other repository
	// before another of its blocks (nil: last) and republishes the roster.
	MoveRepositoryBlock(ctx context.Context, parent ids.WorkspaceID, repo ids.RepoID, before *ids.RepoID) error
	// MoveChild reorders a child among its parent's children, before a
	// sibling (nil: last), and republishes the roster.
	MoveChild(ctx context.Context, ws ids.WorkspaceID, before *ids.WorkspaceID) error
	// PlaceWorkspaces puts root workspaces, with their families, into a
	// subsection of their repository (nil: none) as one block at an anchor
	// (before a root there, before a subsection when into none, or last), and
	// republishes the roster.
	PlaceWorkspaces(ctx context.Context, ws []ids.WorkspaceID, into *ids.SubsectionID, at viewstate.Anchor) error
	// PlaceWorkspacesByAgent is PlaceWorkspaces for an agent's request, which
	// never moves a main workspace's family (workspacestate.ErrMainWorkspaceNotSortable).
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
	// The choice also decides the prompts held at the gate (gatefate.go in the
	// prompt queue), settled before the session is brought back.
	AnswerColdGate(ctx context.Context, ws ids.WorkspaceID, answer *zettelv1.AnswerColdGateRequest) error
	// PassColdGate is another workspace's agent passing WS's standing cold
	// gate: answered compact by the default summarizer (Haiku, all the
	// context), the one answer an agent may give (answers.go).
	PassColdGate(ctx context.Context, ws ids.WorkspaceID) error
	// AwaitServedGate and TellColdGatePassFailed pass a cold gate for the
	// agents' prompts waiting at it: PassColdGate made by the prompt queue,
	// once this daemon has adopted the workspace (gatepass.go).
	//
	// AwaitServedGate waits until this daemon has adopted WS and answers WS's
	// gate, to pass; false when another daemon serves WS. An error is a wait
	// that did not end in the adoption: CTX ended, or the adoption did not
	// come within its bound.
	AwaitServedGate(ctx context.Context, ws ids.WorkspaceID) (ServedGate, bool, error)
	// TellColdGatePassFailed tells SENDER how PASS, the pass of WS's cold gate
	// its prompt started, failed (promptapi.GatePassNotBegun or
	// GatePassFailed), and that the prompt waits at the gate for the user's
	// answer.
	TellColdGatePassFailed(ctx context.Context, sender, ws ids.WorkspaceID, pass promptapi.GatePass)
	// SetModel switches the session's model through the QUEUE's session-act
	// path, so it cannot overtake a queued prompt.
	SetModel(ctx context.Context, ws ids.WorkspaceID, model string) error
	// ApplyModel is SetModel answering only once the session runs on MODEL:
	// a switch held behind work ahead of it is waited out.
	ApplyModel(ctx context.Context, ws ids.WorkspaceID, model string) error
	// RestoreModel is SetModel switching back to the model the session's
	// record named before something else switched it, unchecked against the
	// selector's catalog: nobody picks it now (session_acts.go).
	RestoreModel(ctx context.Context, ws ids.WorkspaceID, model string) error
	// RequireCatalogModel refuses MODEL as not_in_catalog unless the catalog
	// the session's login last served offers it: the check a model a session
	// will START under passes, which needs no live selector (a backlogged
	// workspace serves none).
	RequireCatalogModel(ctx context.Context, ws ids.WorkspaceID, model string) error
	// SetEffort switches the session's reasoning effort to a level the
	// topbar's selector served. It does NOT ride the queue's session-act path:
	// an effort change never puts a row in front of the reader. It is answered
	// without waiting out a running turn, whose end the shim applies it at.
	SetEffort(ctx context.Context, ws ids.WorkspaceID, level conversationv1.AgentEffortLevel) error
	// UpdateRemoteControlMode records the remote-control mode a change leaves
	// on the workspace (a toggle resolved from the mode read at that moment)
	// and answers it, putting it in force on the live shim, or starting a shim
	// for an on with none. A vendor refusal still leaves the mode recorded.
	UpdateRemoteControlMode(ctx context.Context, ws ids.WorkspaceID, change sessionstate.RemoteControlChange) (bool, error)
	// UpdateTreeWrapColumns records the width the workspace's response trees
	// wrap to (nil clears it) and states it to the topbar. A width outside
	// the accepted range is a *viewstate.TreeWrapRangeError and changes nothing.
	UpdateTreeWrapColumns(ctx context.Context, ws ids.WorkspaceID, columns *uint32) error
	// UpdateQueueBypassMode takes or releases the workspace's queue bypass
	// mode and answers whether it holds the mode afterwards: the repository's
	// merge queue hard-stopped in its name when it takes the mode
	// (LetQueueThroughAfterBypassTurn lets it through), and the workspace switched to
	// the conversation that lands the way the mode says (queuebypass.go).
	UpdateQueueBypassMode(ctx context.Context, ws ids.WorkspaceID, change QueueBypassChange, bypassContext QueueBypassContext) (bool, error)
	// RestateProductionChecks states the production-check standing of the
	// repository SCOPE names on the topbar chip of each of its open
	// workspaces, after a pause or a resume changed it (productionchecks.go).
	RestateProductionChecks(ctx context.Context, scope mergeapi.RepositoryScope) error
	// SetDefaultModel makes a model the topbar's selector served the default
	// of the LOGIN the workspace's session spends as: every new session on
	// that account root starts under it. No running session changes.
	SetDefaultModel(ctx context.Context, ws ids.WorkspaceID, model string) error
	// RetryVendorError asks the workspace's shim for its scheduled
	// vendor-error retry now (RET in an empty composer) and answers the
	// shim's judgment whole.
	RetryVendorError(ctx context.Context, ws ids.WorkspaceID) (*shimv1.RetryVendorErrorNowResponse, error)
	// SelectAccount makes the workspace's session spend as the named account
	// root: the choice is recorded on the session row and the session is then
	// bounced through the restart verb's own engine, which is what carries the
	// vendor transcript into the new root. It answers whether that root holds
	// a login, so the caller can open its login flow; a logged-out root is
	// honored, never refused.
	SelectAccount(ctx context.Context, ws ids.WorkspaceID, configDir string) (bool, error)
	// SetPermissionMode switches the permission mode through the same path,
	// validating the mode against exactly what the topbar's picker served. An
	// ungated mode needs the consent recorded at creation.
	SetPermissionMode(ctx context.Context, ws ids.WorkspaceID, mode string) error
	// Interrupt stops what the target names and ANSWERS with what it stopped:
	// the interrupted turn, the number of detached items stopped, or "nothing
	// was running", which is a success and not a failure.
	Interrupt(ctx context.Context, ws ids.WorkspaceID, target InterruptTarget, confirm bool) (InterruptOutcome, error)
	// RollBack performs a confirmed rollback (rollback.go): the vendor
	// conversation, the held prompts and the feed return to just before a
	// prompt, as one operation the prompt queue owns.
	RollBack(ctx context.Context, ws ids.WorkspaceID, req RollbackRequest) (RollbackResult, error)
	// AnswerPermission delivers the permission card's verdict.
	AnswerPermission(ctx context.Context, ws ids.WorkspaceID, answer *conversationv1.AgentAnswer) error
	// AnswerQuestion delivers the question card's answer, echoing the served
	// values.
	AnswerQuestion(ctx context.Context, ws ids.WorkspaceID, answer *conversationv1.AgentAnswer) error
	// UpdateQuestionDraft applies one click to a standing question card's
	// daemon-owned draft and, when the click answered the batch's last
	// question, delivers the batch (askdraft.go).
	UpdateQuestionDraft(ctx context.Context, ws ids.WorkspaceID, ask string, edit viewapi.QuestionEdit) error
	// AnswerStandingAsk takes a user's typed send as the answer to the oldest
	// ask standing on the addressed feed (target nil = the root): the active
	// question of a batch takes it as its typed answer, a permission ask is
	// denied with it as the reason. It answers false, having done nothing,
	// when no ask stands there.
	AnswerStandingAsk(ctx context.Context, ws ids.WorkspaceID, target *feedid.Ref, text string) (bool, error)
	// OpenExternal opens a clicked link in the pinned external browser.
	OpenExternal(ctx context.Context, ws ids.WorkspaceID, url string) error
	// OpenInEditor RELAYS a web link click onto the workspace's host stream
	// verbatim. The daemon validates the workspace and opens nothing itself;
	// there is no ack and no command loop.
	OpenInEditor(ctx context.Context, ws ids.WorkspaceID, path string, line *uint32) error
	// OpenDaemonFileInEditor relays an open of a file the DAEMON holds for the
	// workspace -- outside its worktree, a merge's test log -- onto the host
	// stream. The caller has already resolved the path from a token the
	// daemon served, which is what stands in for the worktree containment
	// check.
	OpenDaemonFileInEditor(ctx context.Context, ws ids.WorkspaceID, path string) error
	// OpenCommitLogInEditor relays a click on a landed merge's commit onto the
	// host stream verbatim: Emacs opens the branch's log in the repository
	// with point on the commit. The workspace is checked as every verb checks
	// it, and the repository dir must be absolute.
	OpenCommitLogInEditor(ctx context.Context, ws ids.WorkspaceID, target *zettelv1.OpenInEditorCommitLog) error
	// RunInTerminal relays a click on a shell code block's run control onto
	// the host stream verbatim: Emacs runs the command in its terminal popup.
	// The workspace is checked as every verb checks it.
	RunInTerminal(ctx context.Context, ws ids.WorkspaceID, target *zettelv1.OpenInEditorTerminalCommand) error
	// OpenFeedLink resolves a non-web link clicked in a prompt or response
	// bubble (OpenInEditorFeedLink's order) and relays the file it names
	// exactly as OpenInEditor relays a workspace file. A link that names no
	// existing file is answered with the `link_unresolved` refusal; when
	// REPORT is set (OpenInEditorFeedLink.on_unresolved's `report` arm) it
	// also raises the transient `unknown_file` footer line and answers the
	// composed follow-up question, for the caller to submit. Unset is the
	// `web_fallback` arm: the refusal alone, silently.
	OpenFeedLink(ctx context.Context, ws ids.WorkspaceID, href string, report bool) (*UnresolvedLink, error)
	// CreateIntake creates an ephemeral intake workspace: backlogged, with a
	// fresh context, handed one brief, and retired by the daemon when a turn
	// of it ends (intake.go). A spec whose Request already has an intake
	// answers that one, finishing its hand-over first if an earlier try did
	// not.
	CreateIntake(ctx context.Context, spec IntakeSpec) (workspacestate.Workspace, error)
	// AskAboutCard hands QUESTION, a `?` question about CARD from its asker,
	// to the workspace already addressing the card's questions, through SEND,
	// or to an intake workspace created for it in the repository Zettel's
	// own checkout is in, and answers the recipient (intake.go). KEY is the
	// send's idempotency key: every try of one send reaches one workspace.
	AskAboutCard(ctx context.Context, card workspacestate.IntakeCard, key, question string, send CardQuestionSend) (CardQuestionAnswer, error)
	// BeginCardQuestion records that the prompt ASKER sent under KEY is a
	// question about a card, before its key is claimed for the hand-off.
	BeginCardQuestion(ctx context.Context, asker ids.WorkspaceID, key string) error
	// CardQuestionBegun reports whether BeginCardQuestion recorded the prompt
	// ASKER sent under KEY.
	CardQuestionBegun(ctx context.Context, asker ids.WorkspaceID, key string) (bool, error)
	// Notify raises one host notification: it raises the workspace's desktop
	// banner (the daemon's own, decided on Emacs's focus) and sets the roster's
	// attention marker, which SelectWorkspace and AsksSettled clear. It is the
	// session watcher's LifecycleSink notification hook, wired by the server.
	Notify(ctx context.Context, ws ids.WorkspaceID, note sessionwatcher.HostNotification) error
	// AsksSettled clears the roster's attention marker when the last ask that
	// raised it settles. It is the session watcher's LifecycleSink
	// asks-settled hook, and Notify's counterpart: an answered ask is a SEEN
	// notification, whether or not the workspace was ever selected.
	AsksSettled(ctx context.Context, ws ids.WorkspaceID) error
	// ListTranscripts answers every vendor conversation filed under the
	// workspace's own directory, so a person can choose which one it runs.
	// The shim reads them; the daemon adds the one fact it alone holds —
	// which OTHER workspace already holds a conversation.
	ListTranscripts(ctx context.Context, ws ids.WorkspaceID) ([]*zettelv1.WorkspaceTranscript, error)
	// BindSession points the workspace at a different conversation in its own
	// directory: validated against a fresh listing, refused while a turn is in
	// flight, then the session is stopped, the binding recorded, and a new
	// session started through the ORDINARY resume path so a cold conversation
	// parks at its cold gate. progress receives the bind's stages; nil reports
	// nothing.
	BindSession(ctx context.Context, ws ids.WorkspaceID, vendorSessionID string, progress BindProgress) error
	// Resolve turns a client's echoed WorkspaceRef into a workspace, keying on
	// `id` and REFUSING a ref whose `dir` disagrees with the registry.
	Resolve(ctx context.Context, ref *workspacev1.WorkspaceRef) (workspacestate.Workspace, error)
}

// HostRelay is the slice of the server the verbs use to push onto a
// workspace's host stream. It is an interface so workspace does not import
// server (which sits above it).
type HostRelay interface {
	// OpenInEditor pushes the open_in_editor arm to the workspace's host
	// stream.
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
	// STATE. Every edge that can move it calls this: the edges the server
	// cannot see for itself -- a shim attaching or dying, a lease taken,
	// parked or released, a restart -- happen in the fleet and the merge
	// orchestrator. The topic dedupes, so a caller never has to decide
	// whether its edge actually changed the view.
	PublishHostWorkspace(ws ids.WorkspaceID)
	// ReturnFeedToTail ends the workspace's feed reply selection with
	// `return_to_tail`, because the user just switched to the workspace: a
	// switch lands on the newest row with the follow re-armed (owner ruling,
	// 2026-10-02), and a standing selection holds the follow off. Nothing
	// selected is nothing to end.
	ReturnFeedToTail(ws ids.WorkspaceID)
}

// Banners raises a workspace's desktop banner (desktopnotify.Notifier.Raise):
// titled by the workspace's name, TEXT below it, posted only while Emacs is
// not focused.
type Banners interface {
	Raise(ws ids.WorkspaceID, kind, text string)
}

// DerivedReporter tells the workspaces a new workspace was derived from -- its
// owner and its context source -- that it was created
// (internal/workspacenotice); its landing and its close reach them as
// lifecycle edges (internal/wsedges). It never blocks.
type DerivedReporter interface {
	ReportCreated(ws workspacestate.Workspace)
}

// Deps are the verbs' collaborators.
type Deps struct {
	// Instance is THIS DAEMON's identity. Registration and every re-open
	// claim serving ownership of the workspace under it, which is what a
	// handover hands over: without a claim the outgoing daemon serves nothing
	// as far as the durable record is concerned, and transfers nothing.
	Instance ids.InstanceID
	DB       State
	// FlushRoster returns once every fact the roster derived of a workspace
	// before it is written, or with why one could not be, as the rollout's does
	// (rollout.Deps.FlushRoster).
	FlushRoster func(ctx context.Context, ws ids.WorkspaceID) error
	Git         gitclient.Git
	Accounts    account.Resolver
	// PullOwners is the GitHub owner of each account root: a workspace's
	// `#<number>` references link into its repository under the owner of the
	// account its directory is routed to (bindPullTarget).
	PullOwners pullrefs.Owners
	Queue      Queue
	// TurnStops is the queue's part in a turn stop (the interrupt verb): it
	// withdraws the accepted turn a stop lands on while the session is still
	// coming up, and orders a kill behind its turn's start.
	TurnStops TurnStops
	Merge     MergeQueue
	Rollout   rollout.Controller
	Drain     drain.Controller
	Health    health.Reporter
	// Derived tells a created, landed or closed workspace's sources about it.
	Derived DerivedReporter
	Feed    Feed
	Footer  Footer
	// StandingFinishes is told each workspace whose standing finish request was
	// just registered, so it judges the request again on its own loop
	// (StandingFinishes.Reconsider).
	StandingFinishes FinishRequestReporter
	Topbar           Topbar
	Sidebar          Sidebar
	Host             HostRelay
	// Watcher is the Watcher service's passthrough: the follows an owned
	// link derives, a create's Slack subscription, and a link's
	// subscriptions for the links view (watcherpass.Client).
	Watcher WatcherFollows
	// Banners raises the desktop banner an agent notification earns.
	Banners Banners
	// Sessions brings sessions up and down; injected so the verbs do not own
	// the shim fleet.
	Sessions Sessions
	// Threads holds the learn chat threads' graphs, which a nuke deletes as
	// it deletes a git workspace's worktree and branch.
	Threads ThreadGraphs
	// ColdGateAnswers counts every cold gate answered, by the choice and how
	// the answer ended (runtimemetrics.Surface). Required.
	ColdGateAnswers ColdGateAnswerTelemetry
	// Steps records where each create's and each open's time went
	// (runtimemetrics.Surface). Required.
	Steps workspacesteps.Recorder
	// Browser opens a clicked link in the pinned external browser.
	Browser externalbrowser.Opener
	// Configuration is the Configuration Monitor: a verb serving a workspace
	// reports every unconfigured feature it meets through the workspace's
	// Gaps (configmonitor.Monitor.For). Required.
	Configuration unconfigured.Monitor
	// Lifecycle reads a repository's `.zettel/lifecycle.yaml` at every
	// create, for its creation stage. nil means the real filesystem
	// (lifecycleconfig.OnDisk).
	Lifecycle lifecycleconfig.Files
	// HookRunner runs a creation stage's script hooks. Required.
	HookRunner mergelogs.HookScriptRunner
	// StateDir is the state root, among whose merge queue logs a creation
	// script hook keeps its output (mergelogs.LifecycleLogPath). Required.
	StateDir string
	// Headless is the daemon's own one-shot vendor run. A create that supplies
	// no name asks it for one, and the links a response names are titled by
	// it (linktitles.go). nil is a build with no such calls at all, which
	// REFUSES an unnamed create rather than inventing a name, and stores no
	// response link rather than labeling it with its host.
	Headless headless.Preparer
	// PromptsDir is where RequestCommandSupport reads its brief at use time.
	// It is also the daemon's own prompt CORPUS, which is the one-shot policy
	// of exactly one repository: the one the daemon's checkout lives in.
	PromptsDir string
	// CheckoutRoot is the Zettel module checkout the daemon was deployed
	// from. It is what decides whether a repository's one-shot policy is the
	// corpus or the repository's own `.zettel/prompts`.
	CheckoutRoot string
	// HomeDir is the user's home directory, absolute: a feed link's leading
	// `~` expands to it (resolveFeedLink).
	HomeDir string
	// LibraryDir is the directory of the user's own documents, absolute, which
	// holds the chat threads (ThreadsDir).
	LibraryDir string
	// MultiRepoRoot is the tree a WORK project is made under: the daemon's
	// $MULTI_REPO_ROOT, the same value the account resolver routes a
	// workspace to the work account by, so a project made under it runs under
	// the work account. Empty when the daemon was launched without one, which
	// CreateProject refuses for a work project (multi_repo_root_unset).
	MultiRepoRoot string
	// Policy probes a repository's policy directory. nil means the real
	// filesystem (prompts.OnDisk).
	Policy prompts.Files
	Log    dlog.Surfaces

	// Shim resolves the narrow slice of a workspace's shim client the verbs
	// drive directly: the interrupt verbs, the permission and question
	// answers, and the forced session kill. Injected so the verbs do not own
	// the shim fleet.
	Shim ShimFunc
	// Freeness answers what is running in a workspace, which is what the close
	// verb's quiet requirement and the interrupt verb's confirm challenge are
	// judged from.
	Freeness FreenessFunc
	// Ownership answers whether this daemon still serves a workspace, so a
	// verb refuses an unowned workspace mid-handover rather than acting on it.
	Ownership Ownership
	// StandDowns stands down the session of a workspace whose repository
	// section or subsection the user collapsed (drain.Controller.StandDownFolded).
	StandDowns StandDowns
	// CacheLapses holds a backlogged workspace's keep-alives and stands its
	// session down once its cache lapses (cachelapse.Keeper).
	CacheLapses CacheLapses
	// Summaries keeps every workspace's summary (wssummary.Keeper): it draws
	// a workspace's stored summary at its registration, records the one its
	// agent sets, and asks a workspace that has none for one.
	Summaries Summaries
	// Cards answers what the daemon SERVED for a permission ask, a question
	// batch or a cold gate. Every answer verb echoes against it: an answer
	// that does not match what was served is refused, never forwarded.
	Cards Cards
	// ReadEffortSettings reads a config root's persisted effort level. It is a
	// function so the read is faked in tests; nil means
	// claudesettings.ReadEffort.
	ReadEffortSettings func(configDir string) (claudesettings.Effort, error)
	// LoadPrompt reads one brief from the prompts directory at use time. It is
	// a function so the read is faked in tests; nil means prompts.Load.
	LoadPrompt PromptLoader
	// SplicePrompt substitutes a brief's placeholders. It is a function for the
	// same reason LoadPrompt is; nil means the brief's own Splice.
	SplicePrompt PromptSplicer
	// Timers times how long a naming process waits for its question
	// (ReadyNaming). nil means the wall clock.
	Timers clock.Scheduler
	// Now supplies the instants the verbs stamp. nil means time.Now.
	Now func() time.Time
	// RestartStopBound bounds the restart's forced end of the running turn.
	// Zero means DefaultRestartStopBound, where the sizing is stated; it is a
	// field so the overrun is exercised without waiting the real bound out.
	RestartStopBound time.Duration
	// Creates is the create gate every create holds a ticket from for its
	// whole run (creategate). Required.
	Creates *creategate.Gate
	// OwedWorktrees is woken after every roster publish, which follows any
	// write: one that made a space made its lead, which owes its worktree
	// (internal/owedworktrees). REQUIRED.
	OwedWorktrees OwedWorktreeWaker
	// Worktrees makes every workspace's worktree, from a ready one when there
	// is one (internal/readyworktrees). REQUIRED.
	Worktrees WorktreeMaker
	// WorktreeBound bounds a create's worktree step. Zero means
	// DefaultWorktreeBound, where the sizing is stated; it is a field so the
	// overrun is exercised without waiting the real bound out.
	WorktreeBound time.Duration
	// CardQuestionBound bounds one try at handing a card's question over. Zero
	// means DefaultCardQuestionBound, where the sizing is stated; it is a field
	// so the overrun is exercised without waiting the real bound out.
	CardQuestionBound time.Duration
	// Network decides whether a naming call failed because the network is
	// down, and answers the latch a held create resumes on (netstate).
	// Required.
	Network Network
	// TurnEnds answers the latch a create held for its requester's turn
	// resumes on (turnlatch). Required.
	TurnEnds TurnEnds
	// CreateProgressFor answers the reporter of a held create's op, for a
	// create a previous daemon held. Required.
	CreateProgressFor func(opID string) CreateProgress
	// Lifetime is the daemon's: a held create's wait for the network, and its
	// resumed attempt, end with it. Required.
	Lifetime context.Context
}

// Network is the daemon's network state (netstate.Monitor), as a create asks
// it.
type Network interface {
	// Classify decides whether a failure whose own account is WORDS was the
	// network's.
	Classify(ctx context.Context, words string) netstate.Verdict
	// Standing answers whether an outage is already standing, without asking
	// the network anything (netstate.Monitor.Standing).
	Standing() (netstate.Verdict, bool)
	// Restored answers the latch closed when the network is next restored.
	Restored() <-chan struct{}
}

// CacheLapses is the backlogged workspaces' cache keeper (cachelapse.Keeper),
// told of every hide and show once it is recorded, and of every cold gate
// answered before its re-open starts, so the session the answer brings up
// owes no keep-alive until its next turn ends.
type CacheLapses interface {
	VisibilityChanged(ws ids.WorkspaceID)
	// DisabledChanged is WS disabled or enabled, already recorded: a disabled
	// workspace owes no keep-alive.
	DisabledChanged(ws ids.WorkspaceID)
	ColdGateAnswered(ctx context.Context, ws ids.WorkspaceID) error
	// ConversationSwitched is a queue-bypass switch of WS's conversations,
	// its clocks already swapped on the record (wsm.SwapParkedConversation):
	// both conversations' beats are timed afresh from their own clocks.
	ConversationSwitched(ws ids.WorkspaceID)
	// RemoteControlChanged is WS's remote-control mode changed, already
	// recorded: a session the mode kept up is given its stand-down owner
	// again, and one it now keeps up is left up.
	RemoteControlChanged(ws ids.WorkspaceID)
}

// Summaries keeps every workspace's summary (wssummary.Keeper).
type Summaries interface {
	// Restore draws the workspace's stored summary. Registration is the one
	// edge every workspace passes, so a restarted daemon draws it at once.
	Restore(ctx context.Context, ws ids.WorkspaceID) error
	// StoredOf reads what is stored of several workspaces at once, drawing
	// nothing, and Draw draws it: what a walk over many workspaces calls in
	// place of Restore (wssummary.Keeper).
	StoredOf(ctx context.Context, workspaces []ids.WorkspaceID) (map[ids.WorkspaceID]wssummary.Stored, error)
	Draw(ws ids.WorkspaceID, drawn, stored wssummary.Stored)
	// Set records the summary the workspace's agent set and draws it.
	Set(ctx context.Context, ws ids.WorkspaceID, summary workspacestate.WorkspaceSummary) error
	// SetActivity records the activity the workspace's agent set.
	SetActivity(ctx context.Context, ws ids.WorkspaceID, activity string) error
	// OwedNote answers the note a prompt closes with while the workspace has
	// no summary, and false while one stands.
	OwedNote(ctx context.Context, ws ids.WorkspaceID) (string, bool, error)
}

// StandDowns stands a withheld workspace's session down as the idle sweep
// does, never under a turn. drain.Controller is the production one.
type StandDowns interface {
	// StandDownFolded stands down a workspace a collapse folded, once the
	// fold's delay after the latest such collapse is over.
	StandDownFolded(ws ids.WorkspaceID)
}

// PromptLoader reads one brief by name from a prompts directory at use time.
type PromptLoader func(dir, name string) (prompts.Prompt, error)

// PromptSplicer substitutes values into a loaded brief's placeholders. A value
// for an unknown placeholder, or a placeholder with no value, is an error: a
// brief is never sent with a hole in it.
type PromptSplicer func(prompt prompts.Prompt, values map[string]string) (string, error)

// ShimFunc resolves a workspace's live shim surface, reporting false when the
// workspace has no live session.
type ShimFunc func(ws ids.WorkspaceID) (Shim, bool)

// Shim is the slice of the shim client the verbs drive directly. Keeping it
// narrow is what lets every verb be tested against a fake instead of a whole
// shim process.
type Shim interface {
	// KillTurn interrupts the open turn, forced when the confirm challenge was
	// answered. commandedBy is HOW the person commanded the stop, relayed as
	// KillTurnRequest.commanded_by; nil states none.
	KillTurn(ctx context.Context, turn ids.TurnID, force bool, commandedBy *conversationv1.AgentInterruptedByUser) error
	// RollBackSession rewinds the vendor conversation to just before the first
	// of TURNS, answering the paths a files restore changed back; a refusal is
	// a *ShimRefusal naming its arm, the vendor's words as its detail.
	// MAYEND is the handles of the background work it may end; live work
	// outside it answers a *RollbackEndsWork and nothing is rewound.
	RollBackSession(ctx context.Context, turns []ids.TurnID, restoreFiles bool, mayEnd []string) ([]string, error)
	// StopAgent sends UpdateAgent.stop to one detached subagent.
	StopAgent(ctx context.Context, agent *conversationv1.AgentId) error
	// StopBash stops one detached shell.
	StopBash(ctx context.Context, work *conversationv1.DetachedWorkId) error
	// Answer delivers a permission verdict or a question answer to one agent
	// through UpdateAgent.answer.
	Answer(ctx context.Context, agent *conversationv1.AgentId, answer *conversationv1.AgentAnswer) error
	// KillSession ends the session, forced when the caller says so.
	KillSession(ctx context.Context, force bool) error
	// ReadTranscripts answers every vendor conversation filed under the
	// workspace's own directory, as the shim read them. The WHOLE response
	// travels, because its failure arms carry evidence no arm name holds.
	ReadTranscripts(ctx context.Context) (*shimv1.ReadTranscriptsResponse, error)
	// StandDown arms the shim client's stand-down latch for a teardown THIS
	// DAEMON is ordering, answering whether it was armed.
	//
	// Every verb here that ends a session asks the shim first and stops the
	// process afterwards whatever the answer, so the escalation — the stop
	// after a kill that did not answer — is itself part of the ordered
	// teardown. The one exception is an unforced KillSession the shim refused
	// over live work, which stops nothing (Fleet.KillSession) and so arms
	// nothing before its ask. The
	// latch has to be armed BEFORE it, or the exit and the redial that follow
	// read a departure this daemon ordered as one that happened to it.
	StandDown() bool
}

// ColdResume is the resume a cold-gate answer re-opens with: the conversation
// to resume and the remediation the user chose. It is what Sessions.ResumeCold
// takes, because the re-open is a SESSION BRING-UP and not a bare shim call:
// the same watcher, facts and host view a cold start installs are owed here.
type ColdResume struct {
	// VendorSessionID is the conversation being resumed.
	VendorSessionID string
	// Remediation is the answered gate's choice.
	Remediation *conversationv1.SessionColdRemediation
	// OnPhase is called for every compaction phase the SHIM relays while the
	// remediated re-open runs, in order, on the caller's behalf.
	//
	// WHY A CALLBACK AND NOT A SINK. The compaction the gate's `compact`
	// remediation spends happens in the SummarizeConversation that precedes
	// StartSession, before any session watcher exists to carry its frames, so the fleet opens a watch of its
	// own for the duration and hands the phases back to the verb that is
	// drawing them. The verb owns the surface; the fleet owns the stream.
	// Nil is legal and means nobody is watching.
	OnPhase func(*conversationv1.SessionCompactionProgress)
	// CompactionBegan is set on the shim's word that the compaction the
	// `compact` remediation is ran: a phase it relayed, or the ask's answer
	// (compactionRan). A re-open that fails with it unset compacted nothing (no
	// shim came up, the shim refused the ask). Nil is legal and means nobody
	// asks.
	CompactionBegan *atomic.Bool
}

// FreenessFunc answers what is running in one workspace. The bool is false
// when the workspace has no live session, in which case nothing is running.
type FreenessFunc func(ws ids.WorkspaceID) (Running, bool)

// Running is what a workspace currently has in flight, as the session watcher
// answers it.
type Running struct {
	// Turn is the open turn, nil when none is.
	Turn *ids.TurnID
	// LiveWork is the detached work still live.
	LiveWork sessionwatcher.LiveWorkSet
}

// Ownership answers a workspace's serving standing. It is an interface so the
// rollout controller owns the truth and the verbs only consult it.
type Ownership interface {
	// Standing reports whether this daemon serves the workspace.
	Standing(ctx context.Context, ws ids.WorkspaceID) (Standing, error)
	// AwaitAdopted waits, within the rollout's adoption bound, until the
	// workspace's standing is no longer StandingNotYetAdopted, and answers
	// the standing it reached. A bound that fires is the rollout's ERROR,
	// and the error is returned with the standing.
	AwaitAdopted(ctx context.Context, ws ids.WorkspaceID) (Standing, error)
	// Created records that this daemon minted the workspace, which makes it
	// owned here from its creation, whatever rollout is in flight.
	Created(ws ids.WorkspaceID)
	// ServingClaimed tells the rollout that a registration claimed the
	// workspace's serving row for this daemon, so a restart hold left on it by
	// a daemon that served it before is released.
	ServingClaimed(ctx context.Context, ws ids.WorkspaceID)
}

// Cards is what the daemon SERVED for the asks the answer verbs echo against.
// The feed resolver is its owner; the verbs only read it.
type Cards interface {
	// Permission answers the served permission ask, false when nothing with
	// that id is standing.
	Permission(ws ids.WorkspaceID, id *conversationv1.AgentPermissionId) (ServedPermission, bool)
	// Question answers the served question batch, false when nothing with that
	// id is standing.
	Question(ws ids.WorkspaceID, id *conversationv1.AgentQuestionId) (ServedQuestion, bool)
	// EditQuestionDraft applies one edit to a standing question batch's
	// draft, where the feed resolver holds it (feed.Resolver.EditQuestionDraft).
	EditQuestionDraft(ws ids.WorkspaceID, ask string, edit viewapi.QuestionEdit) (viewapi.QuestionDraftOutcome, error)
	// ReleaseQuestionDelivery frees a claimed batch whose delivery failed.
	ReleaseQuestionDelivery(ws ids.WorkspaceID, ask string)
	// StandingAsk answers the oldest ask standing on the addressed feed.
	StandingAsk(ws ids.WorkspaceID, target *feedid.Ref) (viewapi.StandingAsk, bool)
	// AbandonRefusedAsk settles, as abandoned, a card the shim refused an
	// answer to `no_open_ask`, when the views still stand it: the session
	// that posed it is gone. It reports whether a standing card was settled.
	AbandonRefusedAsk(ws ids.WorkspaceID, kind sessionwatcher.AskKind, id string) bool
	// ColdGate answers the standing cold gate's served menu, false when no
	// gate stands.
	ColdGate(ws ids.WorkspaceID) (ServedColdGate, bool)
	// TakeColdGate spends the gate standing for the conversation
	// VENDORSESSIONID, answering whether this caller took it. The check and
	// the removal are one step, so of two answers racing for one gate exactly
	// one spends it; a gate left behind would re-open the session again on
	// every replayed click.
	TakeColdGate(ws ids.WorkspaceID, vendorSessionID string) bool
	// EndColdGate retires a TAKEN gate once its remediation brought the
	// session back, so a prompt is no longer refused by the gate's name.
	EndColdGate(ws ids.WorkspaceID, vendorSessionID string)
	// SettleTakenColdGate settles a TAKEN gate whose answer ended with its shim
	// taken from it: kept for a take-back while the workspace is handed over,
	// dropped when a shim that replaced the answer's judges the conversation
	// next, stood again when nothing would, untouched when it is already gone.
	SettleTakenColdGate(ws ids.WorkspaceID, vendorSessionID string) TakenGateSettlement
	// ReraiseColdGate stands the gate for VENDORSESSIONID again from the cold
	// facts it was first raised with, answering false when those are gone.
	ReraiseColdGate(ws ids.WorkspaceID, vendorSessionID string) bool
	// PermissionModes answers EXACTLY the switchable set the topbar's picker
	// served, false when the workspace has served no picker. SetPermissionMode
	// validates against it, because the daemon accepts only what it offered.
	PermissionModes(ws ids.WorkspaceID) ([]string, bool)
	// EffortSupport answers which levels the topbar's selected model accepts,
	// not known when nothing has stated it. SetEffort validates against it.
	EffortSupport(ws ids.WorkspaceID) effortlevel.Support
	// Models answers exactly the model catalog the topbar's selector served,
	// reporting false when none has been served. SetModel validates against
	// it: the daemon accepts only the tokens it offered.
	Models(ws ids.WorkspaceID) ([]string, bool)
}

// ServedPermission is one served permission ask: who asked, and whether a
// standing grant was OFFERED. allow_standing without an offer is refused.
type ServedPermission struct {
	// Agent is the agent that asked, which is where the answer is delivered.
	Agent *conversationv1.AgentId
	// StandingFor is the standing grant the ask offered, nil when none was.
	StandingFor *conversationv1.AgentPermissionStanding
}

// ServedQuestion is one served question batch: who asked, and exactly what was
// offered, which is what an answer is validated against.
type ServedQuestion struct {
	// Agent is the agent that asked.
	Agent *conversationv1.AgentId
	// Batch is the batch exactly as served.
	Batch *conversationv1.AgentQuestionBatch
}

// ServedColdGate is the standing gate's served menu. A remediation naming a
// model or scope outside it is refused.
type ServedColdGate struct {
	// VendorSessionID is the conversation the gate parked.
	VendorSessionID string
	// Detail is the gate's own account of what was refused cold — the SAME
	// sentence the footer's cold-gate line carries, composed once at the raise
	// so the strip, the gate card and a prompt's `cold_gate` refusal cannot
	// give three accounts of one gate.
	Detail string
	// Compact is the compact menu the gate served, nil when the session's
	// account is not offered compaction; a compact answer to such a gate is
	// refused.
	Compact *ServedColdGateCompact
}

// ServedColdGateCompact is the compact menu a standing gate served.
type ServedColdGateCompact struct {
	// Models are the models the compact menu served.
	Models []*conversationv1.AgentModel
	// Scopes are the compaction scopes the menu served.
	Scopes []conversationv1.SessionCompactScope
}

// Sessions is the slice of the session fleet the verbs drive.
type Sessions interface {
	// Start brings a workspace's session up, spawning and starting it.
	Start(ctx context.Context, ws ids.WorkspaceID) error
	// SpawnAhead spawns the shim of a workspace being created, and holds it
	// with no session on it, before the workspace is drawn anywhere: the Start
	// that follows starts the session on it (Fleet.SpawnAhead).
	SpawnAhead(ctx context.Context, ws ids.WorkspaceID) error
	// StartRebound brings a workspace's session up after a
	// BindWorkspaceSession has pointed it at a DIFFERENT conversation, and
	// says so on the resume. It is the ONE start that does: the shim's book
	// for the workspace is the conversation's identity, and only a bind may
	// move it. BindSession is its only caller; everything else calls Start and
	// stays a plain resume.
	StartRebound(ctx context.Context, ws ids.WorkspaceID) error
	// Stop ends a workspace's session, forced or graceful.
	Stop(ctx context.Context, ws ids.WorkspaceID, force bool) error
	// ProbeForkPoint answers whether a fork of PARENT taken now could be
	// made (Fleet.ProbeForkPoint): nil, or why not, ErrForkNothingFinished
	// for a parent whose conversation holds no finished turn.
	ProbeForkPoint(ctx context.Context, log dlog.Logger, parent ids.WorkspaceID) error
	// ForkableLatch answers a channel closed once a fork of PARENT, met in
	// its first turn, is worth asking for again (Fleet.ForkableLatch).
	ForkableLatch(lifetime context.Context, log dlog.Logger, parent ids.WorkspaceID, ends TurnEnds) <-chan struct{}
	// ServedByElder answers the older daemon still serving WS, empty when
	// none does (Fleet.ServedByElder).
	ServedByElder(ctx context.Context, ws ids.WorkspaceID) (ids.InstanceID, error)
	// StandingDown reports whether this daemon has begun standing down, when
	// it starts no session (shimapi.ErrStandingDown). A caller that answers
	// before its start runs reads it to refuse up front.
	StandingDown() bool
	// Live reports whether the workspace has nothing for a start to do: a
	// session runs on its shim, or a cold gate parks it.
	Live(ws ids.WorkspaceID) bool
	// ReconcileLiveTerminal retires the workspace's terminal session record
	// when a session is live for it, the check and the write one step, and
	// answers whether it was live.
	ReconcileLiveTerminal(ctx context.Context, log dlog.Logger, operation string, ws ids.WorkspaceID) (bool, error)
	// Held reports whether a shim is held for the workspace, a session on it
	// or not: what a teardown has to stand down.
	Held(ws ids.WorkspaceID) bool
	// FenceStarts fences the workspace's starts for a forget: none begins,
	// the one under way is ended, and it returns once that one has returned,
	// answering the fence's release (Fleet.FenceStarts).
	FenceStarts(ctx context.Context, ws ids.WorkspaceID) (release func(), err error)
	// PickEffort asks the workspace's shim for a picked effort level and
	// answers its outcome, never waiting out a turn: with one running it
	// answers false, and the switch lands when the turn ends. takeBack undoes
	// the recorded pick whenever the session refuses it (Fleet.PickEffort).
	PickEffort(ctx context.Context, log dlog.Logger, ws ids.WorkspaceID, level conversationv1.AgentEffortLevel, takeBack func() error) (landed bool, err error)
	// SwitchEffort switches the workspace's live session to an effort level
	// off the caller's goroutine and answers at once: the shim holds a switch
	// asked mid-turn until the turn ends (Fleet.SwitchEffort).
	SwitchEffort(log dlog.Logger, ws ids.WorkspaceID, level conversationv1.AgentEffortLevel)
	// SwitchAutoCompaction switches the workspace's live session's own
	// compaction off or on, off the caller's goroutine
	// (Fleet.SwitchAutoCompaction).
	SwitchAutoCompaction(log dlog.Logger, ws ids.WorkspaceID, off bool)
	// SetRemoteControl records the remote-control mode a change leaves on the
	// workspace, states it to the topbar, and puts it in force on the live
	// shim; no shim holding a session is the no_session refusal.
	SetRemoteControl(ctx context.Context, log dlog.Logger, ws ids.WorkspaceID, change sessionstate.RemoteControlChange) (bool, error)
	// RestateRemoteControl states the remote-control mode the store reads
	// after a queue bypass TRANSITION to the topbar and puts it in force on
	// the live shim, logging and answering a failure.
	RestateRemoteControl(ctx context.Context, log dlog.Logger, ws ids.WorkspaceID, transition string) error
	// RetryVendorError asks the workspace's shim for its scheduled
	// vendor-error retry now.
	RetryVendorError(ctx context.Context, log dlog.Logger, ws ids.WorkspaceID) (*shimv1.RetryVendorErrorNowResponse, error)
	// ResumeCold re-opens a session parked behind a standing cold gate,
	// carrying the chosen remediation, and completes the SAME bring-up a cold
	// start does: the session facts recorded, the session watcher installed,
	// and the host view republished as live. An answered gate that stopped at
	// the shim call left the workspace with no watcher at all, so the very
	// next prompt was refused `no_session`.
	ResumeCold(ctx context.Context, ws ids.WorkspaceID, resume ColdResume) error
	// ResumeColdDetached is ResumeCold OFF the caller's goroutine, reporting
	// the outcome to `done` with the context it ran under. It is what an
	// answered cold gate uses: the answer is acknowledged at once and the
	// remediation it starts runs after (see Fleet.ResumeColdDetached).
	ResumeColdDetached(ws ids.WorkspaceID, resume ColdResume, done func(context.Context, error))
	// CancelVendorStart ends the vendor-start retry run in flight for the
	// workspace, if one is, and returns once the start it ran in has left. It
	// reports whether a run was ended. A restart calls it first so its own
	// bring-up begins a fresh run with the whole window.
	CancelVendorStart(ctx context.Context, ws ids.WorkspaceID) bool
	// SignedIn takes a completed sign-in for the workspace's account root and
	// answers whether a start the vendor rejected for the credential must now
	// be retried (Fleet.SignedIn). A standing cold gate is never re-spent: its
	// notice leaves and it answers false.
	SignedIn(ctx context.Context, log dlog.Logger, ws ids.WorkspaceID) bool
}

// New builds the verbs. Every collaborator a verb reaches is required: a verb
// that silently skipped a missing collaborator would answer success for work
// it never did.
func New(deps Deps) (Verbs, error) {
	missing := func(what string) error { return fmt.Errorf("workspace: %s is required", what) }
	switch {
	case deps.Instance == "":
		return nil, missing("this daemon's instance id")
	case deps.DB == nil:
		return nil, missing("a state client")
	case deps.FlushRoster == nil:
		return nil, missing("the roster's flush")
	case deps.ColdGateAnswers == nil:
		return nil, missing("the cold gate answers' telemetry")
	case deps.Steps == nil:
		return nil, missing("the create and open steps' recorder")
	case deps.Configuration == nil:
		return nil, missing("the Configuration Monitor")
	case deps.Derived == nil:
		return nil, missing("a derived-workspace reporter")
	case deps.Git == nil:
		return nil, missing("a git client")
	case deps.Watcher == nil:
		return nil, missing("the Watcher's passthrough")
	case deps.Creates == nil:
		return nil, missing("the create gate")
	case deps.Network == nil:
		return nil, missing("the network state")
	case deps.TurnEnds == nil:
		return nil, missing("the turn-end latches")
	case deps.CreateProgressFor == nil:
		return nil, missing("a held create's progress reporters")
	case deps.Lifetime == nil:
		return nil, missing("the daemon's lifetime")
	case deps.Accounts == nil:
		return nil, missing("an account resolver")
	case deps.PullOwners == nil:
		return nil, missing("the GitHub owner of each account root")
	case deps.Queue == nil:
		return nil, missing("a prompt queue")
	case deps.TurnStops == nil:
		return nil, missing("a turn-stop queue")
	case deps.Merge == nil:
		return nil, missing("a merge orchestrator")
	case deps.Rollout == nil:
		return nil, missing("a rollout controller")
	case deps.Health == nil:
		return nil, missing("a health reporter")
	case deps.Feed == nil:
		return nil, missing("a feed resolver")
	case deps.Footer == nil:
		return nil, missing("a footer resolver")
	case deps.StandingFinishes == nil:
		return nil, missing("the standing finishes")
	case deps.Topbar == nil:
		return nil, missing("a topbar resolver")
	case deps.Sidebar == nil:
		return nil, missing("a sidebar resolver")
	case deps.Host == nil:
		return nil, missing("a host relay")
	case deps.Banners == nil:
		return nil, missing("a desktop notifier")
	case deps.Sessions == nil:
		return nil, missing("a session fleet")
	case deps.Threads == nil:
		return nil, missing("the threads' graphs")
	case deps.Shim == nil:
		return nil, missing("a shim resolver")
	case deps.Freeness == nil:
		return nil, missing("a freeness probe")
	case deps.Ownership == nil:
		return nil, missing("an ownership probe")
	case deps.StandDowns == nil:
		return nil, missing("a withheld workspace's stand-down")
	case deps.CacheLapses == nil:
		return nil, missing("the backlogged workspaces' cache keeper")
	case deps.Summaries == nil:
		return nil, missing("a summary restorer")
	case deps.HookRunner == nil:
		return nil, missing("a hook script runner")
	case deps.StateDir == "":
		return nil, missing("a state directory")
	case deps.Cards == nil:
		return nil, missing("a served-card store")
	case deps.PromptsDir == "":
		return nil, missing("a prompts directory")
	case deps.CheckoutRoot == "":
		return nil, missing("a checkout root")
	case !filepath.IsAbs(deps.HomeDir):
		return nil, missing("an absolute home directory")
	case !filepath.IsAbs(deps.LibraryDir):
		return nil, missing("an absolute library directory")
	case deps.Log == nil:
		return nil, missing("log surfaces")
	case deps.OwedWorktrees == nil:
		return nil, missing("the owed worktrees' maker")
	case deps.Worktrees == nil:
		return nil, missing("the workspaces' worktree maker")
	}
	load := deps.LoadPrompt
	if load == nil {
		load = prompts.Load
	}
	splice := deps.SplicePrompt
	if splice == nil {
		splice = func(prompt prompts.Prompt, values map[string]string) (string, error) {
			return prompt.Splice(values)
		}
	}
	now := deps.Now
	if now == nil {
		now = time.Now
	}
	if deps.Policy == nil {
		deps.Policy = prompts.OnDisk{}
	}
	if deps.Lifecycle == nil {
		deps.Lifecycle = lifecycleconfig.OnDisk{}
	}
	if deps.ReadEffortSettings == nil {
		deps.ReadEffortSettings = claudesettings.ReadEffort
	}
	stopBound := deps.RestartStopBound
	if stopBound <= 0 {
		stopBound = DefaultRestartStopBound
	}
	worktreeBound := deps.WorktreeBound
	if worktreeBound <= 0 {
		worktreeBound = DefaultWorktreeBound
	}
	cardQuestionBound := deps.CardQuestionBound
	if cardQuestionBound <= 0 {
		cardQuestionBound = DefaultCardQuestionBound
	}
	if deps.Timers == nil {
		deps.Timers = clock.System{}
	}
	return &verbs{deps: deps, load: load, splice: splice, now: now, mintSelection: ids.NewSelectionID, restartStopBound: stopBound, worktreeBound: worktreeBound,
		cardQuestionBound: cardQuestionBound,
		publishes:         newRosterPublishes(),
		naming:            newNamingStandby(deps.Headless, deps.Timers, deps.Log.Global())}, nil
}

// WorktreeMaker makes a workspace's worktree and says how
// (readyworktrees.Pool).
type WorktreeMaker interface {
	// Create makes a worktree of a new branch cut at baseRef.
	Create(ctx context.Context, repoDir, branch, baseRef, worktreeDir string) (readyworktrees.Origin, error)
	// Restore checks an existing branch out at worktreeDir again.
	Restore(ctx context.Context, repoDir, worktreeDir, branch string) (readyworktrees.Origin, error)
	// Vacate removes the ready worktrees of a repository about to be
	// forgotten, and keeps any from being made until release.
	Vacate(ctx context.Context, repoDir string) (release func(), err error)
}

// ThreadGraphs is where the learn chat threads' graphs live (the chat
// service, over learn).
type ThreadGraphs interface {
	// Delete destroys one thread's graph and forgets what is held of it,
	// recording its own failure.
	Delete(ctx context.Context, thread ids.WorkspaceID) error
	// Open loads one thread and keeps it current, so it is named and its
	// questions abbreviated whether or not anything watches it, recording
	// its own failure.
	Open(ctx context.Context, thread ids.WorkspaceID) error
}

// FinishRequestReporter is told a workspace whose standing finish request
// must be judged again (StandingFinishes implements it). It only appends.
type FinishRequestReporter interface {
	Reconsider(ws ids.WorkspaceID)
}
