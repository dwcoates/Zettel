package workspacestate

import (
	"time"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/onscreenstate"
	"zettel/daemon/internal/state/rowvalues"
	"zettel/daemon/internal/watchkeys"
	repoconfigv1 "zettel/proto/repoconfig/v1"
)

// Workspace is one registered workspace's durable record.
type Workspace struct {
	ID ids.WorkspaceID
	// Life counts the workspace's reopens: raised in the transaction that
	// reopens it, it names which life a Watcher subscription belongs to
	// (watcherservice.go).
	Life uint64
	// Kind is what the workspace is: a repository's worktree, or a learn
	// chat thread (threads.go).
	Kind WorkspaceKind
	// Repo is the repository the worktree belongs to.
	Repo ids.RepoID
	// Dir is the normalized worktree directory.
	Dir string
	// Name is the workspace's display name (the creation slug, or the
	// directory's base name for a registered one).
	Name string
	// Branch is the worktree's branch.
	Branch string
	// ParentBranch is the base the branch was cut from.
	ParentBranch string
	// Parent is the workspace this one was SPAWNED FROM, recorded at creation
	// when the creation request named one, and nil otherwise. It is the
	// roster's nesting fact stated directly rather than derived: a workspace
	// registered by Emacs (never created through the daemon) carries none, and
	// the roster falls back to the branch lineage for it.
	Parent *ids.WorkspaceID
	// ParentFollows is whether Parent follows this workspace: is given its one
	// update and its derived-workspace notices (parentfollows.go). Never set
	// without a Parent.
	ParentFollows bool
	// QueueJoined is whether the workspace's merge stands on its queue and
	// the workspace is drawn in the merge queue's space, its lead's quiet
	// child (queuemembers.go). Parent and ParentFollows still read the edge
	// it had before it joined, which its family (the parent's footer, its
	// notices, the close rule) goes on reading; only where it is drawn moves.
	QueueJoined bool
	// DisabledAt is when the workspace was disabled, nil while it is enabled
	// (disabled.go).
	DisabledAt *time.Time
	// ContextFrom is the workspace whose conversation was forked into this
	// one at its creation, nil for a fresh context or a registered workspace.
	ContextFrom *ids.WorkspaceID
	// LandsInto is the workspace whose branch this one's merge lands into, nil
	// when it lands on its repository's primary branch or has no merge
	// geometry. READ BACK, NEVER STORED: it is the workspace whose worktree is
	// the creation job's target directory (landsIntoColumn), so it can never
	// disagree with where the merge actually lands. Independent of Parent: a
	// child usually lands into its parent, but may land on the primary branch
	// or into another workspace, and a peer may land into a workspace too.
	LandsInto *ids.WorkspaceID
	// RequestedBy is the workspace whose agent asked for this one's creation,
	// nil when the user asked or the workspace was registered.
	RequestedBy *ids.WorkspaceID
	// FinishRequest is the workspace's standing close request
	// (closerequest.go), nil while none stands.
	FinishRequest *FinishRequest
	// LastKeepaliveAt is when the daemon last sent the workspace's keep-alive
	// (lastkeepalive.go); nil when it never has. CacheClock combines it with
	// LastTurnEndedAt.
	LastKeepaliveAt *time.Time
	// ConversationBoundAt is when a queue-bypass switch or a bring-up that
	// started another conversation last bound the workspace to the
	// conversation it runs (queuebypass.go, SwapParkedConversation;
	// lastkeepalive.go, BindNewConversation); nil when neither ever did. A turn that
	// closed before it was the other conversation's, so CacheClock leaves it
	// out.
	ConversationBoundAt *time.Time
	// PurgeOwedAt is when a purge of the workspace began, set while one that
	// stopped part way is owed (owednuke.go); nil otherwise. The boot finishes
	// it, and nothing restores the worktree of a workspace that owes one.
	PurgeOwedAt *time.Time
	// KeepaliveOwedNoneAt is when the keeper decided the workspace owes no
	// keep-alive, set while that decision stands (keepaliveowing.go); nil
	// while it owes them.
	KeepaliveOwedNoneAt *time.Time
	// KeepaliveOwedFrom is when the workspace last began owing keep-alives
	// again after owing none (keepaliveowing.go); nil when it never stopped.
	// A beat due before it was never owed.
	KeepaliveOwedFrom *time.Time
	// SettingsVisitAt is when a settings pick started the workspace's shim,
	// set while that visit stands (settingsvisit.go); nil otherwise.
	SettingsVisitAt *time.Time
	// LastWorkAt is THE IDLE CLOCK: when the workspace last did real work (a
	// prompt delivered, a real turn or live detached work ending), written by
	// RecordWork alone (lastwork.go); nil when it never has. Every park reads
	// it through IdleSince.
	LastWorkAt *time.Time
	// ViewedStatus is the roster status arm the user last interacted with the
	// workspace on, while no status change has come since (SetViewedStatus);
	// empty when the workspace is not viewed. The roster draws the row viewed
	// exactly while this is its arm (frontend.v1.RosterRowViewed).
	ViewedStatus string
	// QueueLabel is the word the sidebar draws the workspace's merge at work
	// with and when it was given it (SetQueueLabel); nil when it holds none.
	QueueLabel *QueueLabel
	// InteractedAt is when the user last interacted with the workspace
	// (SetInteractedAt): the recency the roster states as
	// frontend.v1.RosterRowLastInteracted. Nil when the user never has. It
	// is not LastInteractedAt, a thread's latest selection, activity or
	// creation, which orders the Chat app's threads.
	InteractedAt *time.Time
	// KeepaliveRunBeats is how many keep-alives the daemon has sent the
	// workspace, for either of its conversations, since its last turn closed
	// (keepaliverun.go): 0 once a turn closes. Derived on read.
	KeepaliveRunBeats int
	// CacheColdTurnAt is the turn clock (LastTurnEndedAt) at which the
	// workspace's prompt cache was last known cold (cachecold.go): its cold
	// gate was raised or answered, or its shim judged the cache lapsed. Nil
	// when it never was. CacheKnownCold combines it with LastTurnEndedAt.
	CacheColdTurnAt *time.Time
	// Awaiting is the workspace this one awaits correspondence from
	// (standings.go), nil while it awaits none.
	Awaiting *ids.WorkspaceID
	// Finished reports whether the workspace's editor state has been torn down.
	Finished bool
	// Finish is when the workspace was closed and by whom (MarkFinished); nil
	// while it is open, and on a closed row whose close predates the record.
	Finish *Finish
	// Attention marks the roster's attention badge; set on a host
	// notification, cleared on SelectWorkspace.
	Attention bool
	// Priority is the roster's priority badge, nil when unset. It also picks
	// where the workspace lands when it is created or its priority is set
	// (see place.go).
	Priority *Priority
	// Backlogged reports whether the user moved the workspace into the roster's
	// backlog (zettel.v1.SetWorkspaceBacklogged): off every grouping and
	// off the editor's tab bar, its session and tab untouched.
	Backlogged bool
	// ChildrenFolded reports whether the workspace's children are folded: their
	// rows hidden in the sidebar and their tabs folded off the tab bar
	// (SetChildrenFolded).
	ChildrenFolded bool
	// Visibility is the workspace's persisted visibility (visibilitystate.go),
	// as the roster last derived it: what every per-workspace allocation is
	// gated on.
	Visibility onscreenstate.Visibility
	// FinishPlacement is where its finish joins the merge queue, fixed at its
	// create (CreationJob.FinishPlacement); the zero value when its finish
	// names its own.
	FinishPlacement FinishPlacement
	// QueueBypassHeld reports that the workspace holds its repository's queue
	// bypass mode (queue_bypass_holders), derived on read.
	QueueBypassHeld bool
	// Leads is the kind of space the workspace leads, if any (SpaceKind),
	// stored (workspaces.leads): its repository's own space for the
	// workspace on the main checkout (registeredLeads), a subsection's or the
	// one-shots' for the lead the daemon made with that space, and the
	// merge queue's for the lead its deploy checks made (leads.go). It is the
	// ONE record of whether a workspace leads a space (ruling B6): nothing
	// else says a workspace is a lead.
	Leads SpaceKind
	// WorktreeOwedAt is when the workspace began to owe its worktree, nil
	// once it has one (worktreeowed.go). Read through WorktreeOwed.
	WorktreeOwedAt *time.Time
	// WorktreeOwedFailure is why the daemon could not make the worktree the
	// workspace owes, empty while it owes none or has not failed to make it.
	// A failed one is never made again unasked (worktreeowed.go).
	WorktreeOwedFailure string
	// AutoCompactionOff reports that the workspace's session never compacts
	// itself (workspaces.auto_compaction_off): a repository's lead the user
	// prompted, until its production checks resume (ruling B33,
	// leadcompaction.go). Every other workspace compacts itself as the vendor
	// does by default.
	AutoCompactionOff bool
	// EmojiAck reports that the Slack emoji-ack reaction system created the
	// workspace (its recorded originator, workspace_originators). READ-ONLY,
	// derived in the shared select list, so the record and the originator can
	// never disagree. A workspace with no recorded originator is not one.
	EmojiAck bool
	// Intake reports that the workspace is an ephemeral intake workspace
	// (intake_workspaces). READ-ONLY, derived in the shared select list. A
	// CLOSED intake workspace is RETIRED: its worktree and branch are
	// destroyed on purpose (retireIntake), so it is never reopened.
	Intake bool
	// Current reports whether the workspace is the user's selection
	// (SetCurrent): the one they are looking at. At most one workspace is.
	Current bool
	// Place is the workspace's position in the registry order, which the
	// sidebar and the tab bar both follow. Unique, and at least 1.
	Place int64
	// Task is the task this workspace is assigned to, nil when unassigned.
	Task *ids.TaskID
	// Subsection is the subsection of its repository's section the
	// workspace sits in (arrange.go), nil when it sits in none.
	Subsection *ids.SubsectionID
	// LastSelectedAt is when the user last selected the workspace.
	LastSelectedAt *time.Time
	// BackloggedAt is when the user moved the workspace into the backlog,
	// set exactly while Backlogged is (SetBacklogged).
	BackloggedAt *time.Time
	// CacheLapse is a BACKLOGGED workspace's projected cache lapse, as its shim
	// last stated it (SetCacheLapse); nil when none is known. Never set on a
	// workspace that is not backlogged.
	CacheLapse *rowvalues.CacheLapse
	// LastActivityAt is when the workspace LAST DID REAL WORK: the most recent
	// turn start or turn close, stamped at the genuine activity edge inside the
	// turn writes (PutTurn/CloseTurn), never at compose or select time. Nil
	// when the workspace has never taken a turn.
	LastActivityAt *time.Time
	// LastTurnEndedAt is when the workspace's most recent turn CLOSED, of any
	// close kind: derived on read from the turns' closed_at, never stored on
	// the row. Nil when no turn of the workspace has closed yet, including
	// while its first turn is still running. It is the roster when-column's
	// source — distinct from LastSelectedAt, which times VIEWING recency, and
	// from LastActivityAt, which a turn START also moves — so the column
	// counts the idle time since work last finished and stays stable across
	// mere selection, navigation, and the start of the next turn.
	LastTurnEndedAt *time.Time
	// LastTurnStartedAt is when the workspace's most recent turn STARTED, of
	// any kind and running or closed: derived on read from the turns'
	// started_at, never stored on the row. Nil when no turn of the workspace
	// has started. The roster's last-turn-started instant reads it
	// (frontend.v1.RosterRowLastTurnStarted).
	LastTurnStartedAt *time.Time
	// LastAskedAt is when a chat thread was last asked a question: its newest
	// question turn's start, derived on read from the turns, never stored on
	// the row. Nil for a thread never asked one, and for every agent
	// workspace. The Chats list's order (owner ruling, 2026-10-25): viewing a
	// thread never moves it, asking one does.
	LastAskedAt *time.Time
	// MergeTurnStartedAt is when the turn that asked for the workspace's own
	// queued merge STARTED: the newest of its turns' starts at or before its
	// merge-queue entry was enqueued, derived on read, never stored on the row.
	// Nil while the workspace has no queue entry of its own, and when none of
	// its turns started before the entry. The roster's turn boundary reads it
	// while a sync merge stands, because a sync merge continues the turn that
	// finished into it (frontend.v1.RosterRowLastTurnBoundary).
	MergeTurnStartedAt *time.Time
	// StatusChangedAt is when the roster's status arm for the workspace last
	// moved (SetStatusChangedAt); nil when no change has been recorded.
	StatusChangedAt *time.Time
	// MergedAt is when the workspace's merge landed, nil when it has not.
	MergedAt *time.Time
	// CommitCount is how many commits the workspace's branch holds beyond its
	// merge-base with ParentBranch: recounted when a turn closes, and fixed
	// at the count the merge brought in once MergedAt is set. Nil when it has
	// never been counted.
	CommitCount *uint32
	// CreatedAt is when the record was minted.
	CreatedAt time.Time
	// SpawnedShim is the identity (pid and kernel start stamp) of a shim a
	// daemon SPAWNED for this workspace, recorded at the instant the fork
	// returned and retired once that shim announced itself, or when the
	// spawn is stood down. Nil means no daemon has a spawn outstanding here.
	//
	// IT IS NOT Session.ShimPID. That one names the shim SERVING A SESSION and
	// is written once a session exists; this one exists precisely so the
	// window BEFORE a session -- between the fork and the shim's first bound
	// socket -- has a durable trace. A successor daemon that finds the
	// workspace lock free and the socket absent reads this identity before
	// concluding no shim survives, and a process its pid names with any other
	// start stamp is not the shim recorded.
	SpawnedShim *ids.ProcessIdentity
	// Result is the roster's last turn result: how the last turn ended and
	// whether the user has seen it. Nil when none stands (no turn has ended
	// since the last prompt). It is what a daemon that did not see the turn
	// end -- a successor after a handover, a restart -- draws the row from
	// until a turn of its own supersedes it.
	Result *rowvalues.TurnResult
	// Effects are what a one-shot does once its own branch lands, beyond
	// landing it (LandingEffects). Nil for every workspace created with none.
	Effects *rowvalues.LandingEffects
	// OneShot reports that the workspace was CREATED as a one-shot. It is
	// READ-ONLY here: the fact is the creation job's (CreationJob.OneShot),
	// read through the shared select list, so the record and the job can never
	// disagree. A workspace with no creation job (one Emacs registered) is not
	// a one-shot.
	OneShot bool
	// MergePending reports that a merge queue entry stands for the workspace
	// in ANY state: recorded while its requesting turn runs, waiting in line,
	// or admitted. READ-ONLY, from the merge queue in the same read, so a
	// reader that has not seen the merge orchestrator's live facts yet (the
	// roster at boot, which publishes before merges are recovered) still
	// knows a merge stands.
	MergePending bool
}

// Repository is one repository's durable record.
type Repository struct {
	ID ids.RepoID
	// Dir is the repository's canonicalized MAIN WORKTREE (symlinks resolved),
	// which is what workspace.v1's RepositoryRef.dir means and what a
	// top-level workspace's merge targets. It is not the common dir: two
	// worktrees of one repository still map to one repository, because they
	// share one main worktree.
	Dir string
	// Name is the repository's display name.
	Name string
	// DefaultBranch is the repository's default branch.
	DefaultBranch string
	// Folded reports that the repository's roster section is collapsed: its
	// rows backlogged in the sidebar and its workspaces' tabs off the Emacs bar.
	Folded bool
	// Place is the repository's position among the repositories, which the
	// repository grouping and the tab bar both follow (arrange.go). Unique,
	// and at least 1.
	Place int64
	// Kind is what the row is: a git repository, or the zettel home that holds
	// every chat thread (threads.go).
	Kind RepositoryKind
}

// Subsection is one user-named subsection of a repository's sidebar section
// (arrange.go).
type Subsection struct {
	ID ids.SubsectionID
	// Repo is the repository whose section the subsection sits in.
	Repo ids.RepoID
	// Name is the subsection's drawn label: never blank.
	Name string
	// Place is the subsection's position among its repository's
	// subsections, which all stand after its roots in no subsection
	// (walk.go). Unique within the repository, and at least 1.
	Place int64
	// Folded is whether the subsection is collapsed: its rows hidden in the
	// sidebar and its workspaces' tabs folded off the tab bar
	// (SetSubsectionFolded).
	Folded bool
	// CreatedBy is the workspace whose agent created the subsection, nil for
	// one the user created. An agent-created subsection lasts only while it
	// has a constituent (agentsubsections.go): the write that leaves it with
	// no open workspace deletes it.
	CreatedBy *ids.WorkspaceID
	// OneShots is whether the subsection is its repository's one-shots
	// subsection (oneshotssubsection.go), which the daemon created and which,
	// like an agent's, lasts only while it has a constituent.
	OneShots bool
	// stands is whether the subsection is drawn: every subsection is, and the
	// one-shots space only while it holds a member (spaces.go).
	Stands bool
}

// ForgetReport is what a Forget removed BESIDES the workspace's own rows.
//
// It exists because the repository record's removal is CONDITIONAL — the last
// workspace registered under a repository takes the repository with it, and any
// other workspace keeps it — and a caller that wants to say what it forgot
// cannot re-read a row that is already gone.
type ForgetReport struct {
	// Repository is the repository whose record went with the workspace,
	// empty when another workspace still references it.
	Repository ids.RepoID
	// RepositoryDir is that repository's directory, empty for the same
	// reason. It is carried so the caller can NAME the path that stopped
	// being registered without a second lookup.
	RepositoryDir string
}

// RetireReport is what a RetireRepository or a ForgetRepository removed.
type RetireReport struct {
	// RepositoryDir is the retired repository's directory, carried so the
	// caller can name the path that stopped being registered.
	RepositoryDir string
	// Workspaces are the workspace records that went with it, in id order.
	Workspaces []ids.WorkspaceID
}

// RegisterFacts are the facts Emacs supplies when it announces a workspace.
// Registration is idempotent by normalized dir; the daemon mints the ids.
type RegisterFacts struct {
	// Held says the host re-announces a workspace it already holds
	// (RegisterWorkspaceRequest.held), which opens nothing: a finished one is
	// refused. Unset, the directory was added, which opens its workspace.
	Held bool
	// Name is the display name, empty to let the daemon derive one.
	Name string
	// Branch is the worktree's current branch.
	Branch string
	// ParentBranch is the base the branch was cut from, empty when unknown.
	ParentBranch string
	// Parent is the workspace this one was spawned from, nil when the
	// announcement names none. Only the creation path supplies it; a bare
	// registration has no parent workspace to state.
	Parent *ids.WorkspaceID
	// RepoDir is the repository's normalized main-worktree directory.
	RepoDir string
	// DefaultBranch is the repository's default branch, as the announcing
	// caller read it off git. It is recorded on FIRST SIGHT of the repository
	// and refreshed on every later announcement, so a repository whose default
	// branch is renamed does not keep answering with the old one. Empty leaves
	// whatever is recorded alone, because "not looked up" is not "no default
	// branch".
	DefaultBranch string
	// Effects are a one-shot's landing effects, nil for none. Only the
	// creation path supplies them.
	Effects *rowvalues.LandingEffects
	// ContextFrom and RequestedBy are Workspace's derivation facts, supplied
	// only by the creation path.
	ContextFrom *ids.WorkspaceID
	RequestedBy *ids.WorkspaceID
	// OneShot is the one-shot standing the creation job records for the
	// workspace, echoed onto the record Register answers (Workspace.OneShot);
	// the row stores no such column.
	OneShot bool
	// LandsInto is the workspace the creation job's target directory names,
	// echoed onto the record Register answers; the row stores no such column
	// (Workspace.LandsInto).
	LandsInto *ids.WorkspaceID
	// Priority is the priority a minted workspace is created with, nil for
	// none. It is recorded in the insert itself because it decides the place
	// the workspace lands on. An announcement of an already-registered
	// workspace ignores it.
	Priority *Priority
	// Finish, when set, makes a MINTED workspace born closed with this close
	// record: it exists without being open. Only the daemon's own
	// main-worktree guarantee supplies it (a repository's main worktree is
	// registered whenever the repository is known, and is not opened by
	// that). An announcement of an already-registered workspace ignores it.
	Finish *Finish
	// CreationJob is the id the creation path minted and recorded the
	// workspace's creation job under before materializing it, empty for every
	// other registration. A row registered with it TAKES that id, and its job
	// is marked materialized in the SAME transaction as the insert, so a
	// created workspace never exists without its job and full merge geometry
	// (RegisterWorkspace). There is no re-keying step for a failure to cut.
	CreationJob ids.WorkspaceID
	// Backlogged makes a MINTED workspace born backlogged: the insert's own
	// transaction writes the backlogged columns, so no roster ever draws the row
	// visible for an instant. An announcement of an already-registered
	// workspace ignores it.
	Backlogged bool
	// Intake makes a MINTED workspace an ephemeral intake workspace
	// (intake.go) born so: its intake_workspaces row is written in the
	// insert's transaction. It implies Backlogged.
	Intake bool
	// IntakeCard is the feed card an intake workspace was made for (a `?`
	// question's), written beside its intake_workspaces row in the insert's
	// transaction (intake_cards). Set only with Intake.
	IntakeCard *IntakeCard
	// Request is the service request the workspace is created for (a
	// Watcher's fired reaction), stored in the insert's transaction
	// (service_requests), so a repeated request answers this workspace; nil
	// for none. Set only with Intake.
	Request *linkstate.ServiceRequest
	// Originator records who created a MINTED workspace (its config spelling,
	// mergefacts.Originator.String) in the insert's own transaction
	// (workspace_originators), so no read of the roster ever finds a created
	// row without it: the name's emoji-ack glyph is drawn from the first
	// publication on. Empty for a workspace nothing created (one Emacs
	// announced); an announcement of an already-registered workspace ignores
	// it.
	Originator string
	// Placement files a MINTED workspace into a subsection (or a new one) in
	// the insert's own transaction. Refused for a child or a merge workspace
	// (ErrPlacementOnChild), for an unknown subsection
	// and for a workspace that cannot be gathered; nothing is written then.
	Placement *RegisterPlacement
}

// Priority is the roster's ordering priority, mirroring
// zettel.v1.WorkspacePriority's arms (watchkeys).
type Priority = watchkeys.Priority

// The priority values, highest first.
const (
	PriorityP05 = watchkeys.PriorityP05
	PriorityP1  = watchkeys.PriorityP1
	PriorityP2  = watchkeys.PriorityP2
	PriorityP3  = watchkeys.PriorityP3
)

// CreationJob is a workspace's lifecycle record from before any session
// exists: where it is being materialized, and what the merge orchestrator must
// read back later. Merge geometry is REFUSED rather than guessed when absent.
type CreationJob struct {
	Workspace ids.WorkspaceID
	// Layout is the merge geometry recorded at creation.
	Layout MergeLayout
	// Hooks are the deploy hooks the workspace's creation recorded, run by
	// every deploy of it in place of its repository's hooks for the same
	// stage.
	Hooks DeployHooks
	// BaseRef is the resolved base the branch was cut from.
	BaseRef string
	// Materialized reports whether the worktree exists on disk. Registration
	// happens only after materialization.
	Materialized bool
	// OneShot marks a one-shot workspace (created, prompted, merged, closed).
	OneShot bool
	// FinishPlacement is where the one-shot's finish joins the merge queue,
	// fixed at its create (zettel.v1.CreateWorkspaceOneShot
	// .finish_placement); the zero value lets every finish name its own.
	FinishPlacement FinishPlacement
	// InitialPrompt is the prompt the workspace was created with, empty when
	// created without one.
	InitialPrompt string
	// ConsentedUngatedMode records the permission mode the user consented to at
	// creation, empty when none was.
	ConsentedUngatedMode string
	// CreatedAt is when the job was recorded.
	CreatedAt time.Time
}

// MergeLayout is a workspace's merge geometry: recorded at creation, never
// inferred later.
type MergeLayout struct {
	// SourceBranch is the branch that merges.
	SourceBranch string
	// SourceDir is the worktree that branch lives in.
	SourceDir string
	// TargetDir is the checkout the merge lands in.
	TargetDir string
	// Origin names where the geometry came from (the creating verb).
	Origin string
}

// DeployHooks are the hooks a request or a creation supplies
// (zettel.v1.CreateWorkspaceDeployHooks): each stage given here REPLACES the
// repository's own hooks for that stage (repoconfig.v1.LifecycleConfig), and a
// stage left empty runs the repository's. Each hook is a script or a prompt,
// checked by lifecycleconfig.CheckHook at the boundary that built it.
type DeployHooks struct {
	// PreDeploy runs before the local merge, in order.
	PreDeploy []*repoconfigv1.Hook
	// PostDeploy runs after the deploy stage, in order.
	PostDeploy []*repoconfigv1.Hook
}

// Empty reports whether no stage is given.
func (h DeployHooks) Empty() bool { return len(h.PreDeploy) == 0 && len(h.PostDeploy) == 0 }

// Equal reports whether o holds equal hooks, stage by stage and in order.
func (h DeployHooks) Equal(o DeployHooks) bool {
	return equalHooks(h.PreDeploy, o.PreDeploy) && equalHooks(h.PostDeploy, o.PostDeploy)
}

// equalHooks reports whether two hook lists are equal hook for hook.
func equalHooks(a, b []*repoconfigv1.Hook) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !proto.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}

// Task is one user task.
type Task struct {
	ID ids.TaskID
	// Title is the task's text.
	Title string
	// Done reports whether it is complete.
	Done bool
	// CreatedAt is when it was created.
	CreatedAt time.Time
}

// TaskChange is one mutation of a task; a nil field is left alone.
type TaskChange struct {
	// Title retitles the task when set.
	Title *string
	// Done marks it done or reopens it when set.
	Done *bool
}

// AlwaysShown reports whether the workspace is shown and run whatever folds
// it (owner ruling, 2026-11-24): its repository's merge queue lead, or the
// holder of its repository's queue bypass mode. Both work for the whole
// repository, so a fold that hid them would hide work the user relies on.
func (w Workspace) AlwaysShown() bool { return w.LeadsMergeQueue() || w.QueueBypassHeld }

// LeadsMergeQueue reports whether the workspace leads its repository's merge
// queue: the lead that checks each deploy and holds the queue until it
// decides. It stands in its repository's section for good, so it is never
// backlogged (owner ruling, 2026-11-19). A repository's lead is shown and
// backlogged as any workspace is: whether a lead may be backlogged at all is
// the owner's to rule.
func (w Workspace) LeadsMergeQueue() bool { return w.Leads == SpaceMergeQueue }

// EndedAt is when the workspace ended: its landing, else its close, and nil
// while it is open. ENDED reports whether it ended at all, so a closed
// workspace whose close instant was never recorded answers (nil, true).
func (w Workspace) EndedAt() (at *time.Time, ended bool) {
	switch {
	case w.MergedAt != nil:
		return w.MergedAt, true
	case w.Finished && w.Finish != nil:
		return &w.Finish.At, true
	}
	return nil, w.Finished
}

// LeadsRepository reports whether the workspace leads its repository's own
// space: the workspace on the repository's main checkout, called its main
// workspace.
func (w Workspace) LeadsRepository() bool { return w.Leads == SpaceRepository }

// FinishPlacement is where a workspace's finish joins its merge queue when
// its creator fixed it. The zero value is a workspace whose every finish
// names its own placement.
type FinishPlacement string

// The placements a create may fix.
const (
	// FinishPlacementAsked is a workspace whose finish names its placement.
	FinishPlacementAsked FinishPlacement = ""
	// FinishPlacementFront joins ahead of every ordinary merge waiting.
	FinishPlacementFront FinishPlacement = "front"
	// FinishPlacementBack joins behind every merge waiting.
	FinishPlacementBack FinishPlacement = "back"
)

func (p FinishPlacement) Valid() bool {
	return p == FinishPlacementAsked || p == FinishPlacementFront || p == FinishPlacementBack
}
