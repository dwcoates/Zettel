package workspaceapi

import (
	"errors"
	"fmt"
	"maps"
)

const (
	// ArmWorkspaceRefMismatch is an echoed WorkspaceRef whose dir disagrees
	// with the registry.
	ArmWorkspaceRefMismatch = "workspace_ref_mismatch"
	// ArmUnknownWorkspace is a ref naming an id the registry does not hold.
	ArmUnknownWorkspace = "unknown_workspace"
	// ArmTransferringAway is a workspace this daemon has handed to a successor.
	ArmTransferringAway = "transferring_away"
	// ArmNotYetAdopted is a workspace a joining daemon has not adopted yet.
	ArmNotYetAdopted = "not_yet_adopted"
	// ArmUnknownParent is a retarget naming a parent the registry does not
	// hold (SetWorkspaceParentError.unknown_parent).
	ArmUnknownParent = "unknown_parent"
	// ArmCycle is a retarget naming the workspace itself or one of its
	// descendants as its parent.
	ArmCycle = "cycle"
	// ArmNoMergeLayout is a retarget of a workspace with no creation job, so
	// no merge geometry to change.
	ArmNoMergeLayout = "no_merge_layout"
	// ArmNotAWorktree is a registration whose directory is not a git worktree.
	ArmNotAWorktree = "not_a_worktree"
	// ArmInsideTemporaryDirectory is a registration -- RegisterWorkspace,
	// RegisterRepository, or the repository a CreateWorkspace names -- whose
	// directory lies inside a temporary root (owner ruling, 2026-10-06). The
	// arm carries `dir` and `temporary_root`.
	ArmInsideTemporaryDirectory = "inside_temporary_directory"
	// ArmUnknownSubsection is an arrangement naming a subsection no
	// subsection carries (ArrangeSidebarError.unknown_subsection). The arm
	// carries `subsection`.
	ArmUnknownSubsection = "unknown_subsection"
	// ArmBlankName is a subsection named nothing but whitespace
	// (ArrangeSidebarError.blank_name).
	ArmBlankName = "blank_name"
	// ArmOtherRepository is an arrangement relating two things of different
	// repositories (ArrangeSidebarError.other_repository).
	ArmOtherRepository = "other_repository"
	// ArmAnchorElsewhere is a workspace placed before one that does not sit
	// in the destination (ArrangeSidebarError.anchor_elsewhere).
	ArmAnchorElsewhere = "anchor_elsewhere"
	// ArmRowsBeforeSubsections is an arrangement that would stand a
	// subsection above one of its repository's workspaces in no subsection
	// (ArrangeSidebarError.rows_before_subsections).
	ArmRowsBeforeSubsections = "rows_before_subsections"
	// ArmNoOpenWorkspace is an agent-created subsection none of whose
	// workspaces is open (ArrangeSidebarError.no_open_workspace).
	ArmNoOpenWorkspace = "no_open_workspace"
	// ArmMainWorkspaceNotSortable is an agent's placement that would move a
	// repository's main workspace
	// (ArrangeSidebarError.main_workspace_not_sortable).
	ArmMainWorkspaceNotSortable = "main_workspace_not_sortable"
	// ArmNoRepositoryBlock is a block move naming a block the parent does
	// not have (ArrangeSidebarError.no_repository_block).
	ArmNoRepositoryBlock = "no_repository_block"
	// ArmNotAChild is a child move naming a top-level workspace
	// (ArrangeSidebarError.not_a_child).
	ArmNotAChild = "not_a_child"
	// ArmNotSiblings is a move between two workspaces that are not siblings
	// in the arrangement's walk (MoveWorkspaceError.not_siblings).
	ArmNotSiblings = "not_siblings"
	// ArmNotInARepository is a RegisterRepository whose path is readable but
	// lies inside no git repository with a main worktree. It is DISTINCT from
	// ArmNotAWorktree, which is about the announced directory being a worktree
	// itself; this arm is about the path being INSIDE a repository at all.
	ArmNotInARepository = "not_in_a_repository"
	// ArmUnreadablePath is a RegisterRepository whose path cannot be read at
	// all -- it is not there, or it cannot be stat'ed -- so there is nothing to
	// ask git about.
	ArmUnreadablePath = "unreadable_path"
	// ArmMultiRepoRootUnset is a CreateProject of a WORK project on a daemon
	// launched without $MULTI_REPO_ROOT.
	ArmMultiRepoRootUnset = "multi_repo_root_unset"
	// ArmUnknownSubagent refuses a subagent fork no workspace's session holds
	// (zettel.v1.CreateWorkspaceError.unknown_subagent).
	ArmUnknownSubagent = "unknown_subagent"
	// ArmTranscriptUnreadable and ArmNotATranscript refuse a transcript fork
	// whose file cannot be read, or is no vendor transcript
	// (zettel.v1.CreateWorkspaceError.transcript_unreadable,
	// not_a_transcript); one whose path names nothing on disk is refused on
	// ArmTranscriptMissing. Each carries `path`, and these two `detail`.
	ArmTranscriptUnreadable = "transcript_unreadable"
	ArmNotATranscript       = "not_a_transcript"
	// ArmUnknownCloseAfter refuses a one-shot whose close-after workspace is
	// not open, is of another repository, or is its requester
	// (zettel.v1.CreateWorkspaceError.unknown_close_after).
	ArmUnknownCloseAfter = "unknown_close_after"
	// ArmUnknownRepository is a creation naming a repository the daemon
	// cannot act in. The registry may still hold the row -- what it names is
	// gone from disk, which is the same answer to the client as a ref that
	// matched nothing, and the same arm the server already refuses a
	// registry miss with (CreateWorkspaceError.unknown_repository).
	ArmUnknownRepository = "unknown_repository"
	// ArmMergePending is a ForgetRepository whose repository has a merge
	// running or waiting on its queue
	// (zettel.v1.ForgetRepositoryError.merge_pending).
	ArmMergePending = "merge_pending"
	// ArmNamingFailed is a creation that supplied no name and whose headless
	// naming call could not mint one.
	ArmNamingFailed = "naming_failed"
	// ArmNameReserved refuses a supplied name another allocation is claiming
	// (CreateWorkspaceError.name_reserved). Its `branch` field names the branch.
	ArmNameReserved = "name_reserved"
	// ArmNameHeld refuses a supplied create name a registered workspace that
	// has not landed already holds (zettel.v1.CreateWorkspaceError
	// .name_held), naming it and whether it is open.
	ArmNameHeld = "name_held"
	// ArmInvalidName refuses a supplied name that breaks the naming rule
	// (CreateWorkspaceError.invalid_name, ValidateSuppliedName). It carries
	// `name`, `component` and the nested `rule` arm.
	ArmInvalidName = "invalid_name"
	// ArmNameTaken refuses a rename (SetWorkspaceName) to a name another
	// workspace holds as its name or branch, or a pending reservation or
	// claim holds (holdersLocked). Its `name` is the name as it resolves,
	// and its holder is `workspace` or the nested `holder` arm `pending`.
	ArmNameTaken = "name_taken"
	// ArmLockHolderUnavailable is a StartSession the shim refused because its
	// own kernel-lock holder (`shim-lock`) FAILED — spawn, exit, signal, wrong
	// line or silence — so NOBODY is known to own the conversation. It is a
	// broken lock helper, never an ownership conflict, and it is relayed on
	// OpenWorkspaceError.lock_holder_unavailable{failure}.
	ArmLockHolderUnavailable = "lock_holder_unavailable"
	// ArmTranscriptMissing is a resume whose vendor transcript file is gone —
	// refused BEFORE any process spawns — and a create forking a transcript
	// path that names nothing on disk
	// (zettel.v1.CreateWorkspaceError.transcript_missing).
	ArmTranscriptMissing = "transcript_missing"
	// ArmUnknownTask is a task ref naming no task this daemon minted.
	ArmUnknownTask = "unknown_task"
	// ArmBlankTitle is a task verb with a blank title.
	ArmBlankTitle = "blank_title"
	// ArmNoStandingOffer is allow_standing on an ask that offered no standing
	// grant.
	ArmNoStandingOffer = "no_standing_offer"
	// ArmUnservedAnswer is an answer whose question text, chosen label or
	// permission id was never served.
	ArmUnservedAnswer = "unserved_answer"
	// ArmNotDetachedWork is an Interrupt(detached) whose addressed row names no
	// detached item. InterruptError carries this arm by name
	// (endpoint_interrupt.proto: "The FeedId names no detached item") and
	// carries no `unserved_answer`, which is an ANSWER verb's arm — a value the
	// served ask never offered — and says nothing about a row.
	ArmNotDetachedWork = "not_detached_work"
	// ArmAskNotStanding is an answer addressed to a card that is not standing:
	// an ask the answer never names, or one no batch is open under. It is a
	// DISTINCT arm from ArmUnservedAnswer, which is a value the standing batch
	// never served (AnswerQuestionError spells the two apart).
	ArmAskNotStanding = "ask_not_standing"
	// ArmNoColdGate is a cold-gate answer with no gate standing.
	ArmNoColdGate = "no_cold_gate"
	// ArmUnservedRemediation is a cold-gate remediation naming a model or
	// scope outside the served menu.
	ArmUnservedRemediation = "unserved_remediation"
	// ArmNoSession is a verb needing a live session on a workspace with none.
	ArmNoSession = "no_session"
	// ArmModeNotServed is a permission mode outside what the topbar's picker
	// served.
	ArmModeNotServed = "mode_not_served"
	// ArmUnknownAccount is a SelectAccount naming a config root that is not
	// one of the roots the daemon knows.
	ArmUnknownAccount = "unknown_account"
	// ArmNotInCatalog is a model outside what the topbar's selector served.
	ArmNotInCatalog = "not_in_catalog"
	// ArmPathEscapesWorkspace is an OpenInEditor path outside the workspace.
	ArmPathEscapesWorkspace = "path_escapes_workspace"
	// ArmLinkUnresolved is an OpenInEditor feed link that resolved to no file.
	ArmLinkUnresolved = "link_unresolved"
	// ArmStandingDown is a select that reached a daemon standing down: the
	// selection is recorded, no session is started (SelectWorkspaceError).
	ArmStandingDown = "standing_down"
	// ArmSpawnFailed is a bring-up whose shim process would not come up.
	ArmSpawnFailed = "spawn_failed"
	// ArmWorktreeUnrestorable is an open of a workspace whose directory is
	// gone with nothing left to restore it from: its branch no longer exists
	// (or none was recorded), or its repository is gone too. A gone directory
	// whose branch survives is never refused; the open restores it.
	ArmWorktreeUnrestorable = "worktree_unrestorable"
	// ArmBriefMissing is a composed brief the prompts directory does not hold.
	ArmBriefMissing = "brief_missing"
	// ArmInvalidUrl is an OpenExternal link that is not an absolute url.
	ArmInvalidUrl = "invalid_url"
	// ArmInvalidLink is a ChangeWorkspaceLinks url the external browser
	// would not open: not http or https, or carrying whitespace.
	ArmInvalidLink = "invalid_link"
	// ArmInvalidLabel is a ChangeWorkspaceLinks label the name's link menu
	// does not draw: not two to eight words in one sentence.
	ArmInvalidLabel = "invalid_label"
	// ArmInvalidSummary is a SetWorkspaceSummary summary a part of which
	// breaks its form. Its `part` field names the part (a refusalarm.Nested),
	// which carries the part's text and the reason.
	ArmInvalidSummary = "invalid_summary"
	// ArmInvalidActivity is a SetWorkspaceActivity activity that is not one
	// short sentence. It carries the activity and the reason.
	ArmInvalidActivity = "invalid_activity"
	// ArmUnknownLink is a ChangeWorkspaceLinks removal or show naming a url
	// the workspace does not hold.
	ArmUnknownLink = "unknown_link"
	// ArmTooManyShown is a ChangeWorkspaceLinks show naming more links than
	// the name's link menu shows.
	ArmTooManyShown = "too_many_shown"
	// ArmUnknownAnnouncedLink is a ChangeWorkspaceLinks set whose owned link
	// announces a url the workspace does not hold. Its `url` field names it.
	ArmUnknownAnnouncedLink = "unknown_announced_link"
	// ArmPullRequestOwnedElsewhere is a ChangeWorkspaceLinks set owning a
	// pull request another open workspace owns. Its `owner` and `owner_name`
	// fields name that workspace.
	ArmPullRequestOwnedElsewhere = "pull_request_owned_elsewhere"
	// ArmSubpageOfOwnedLink is a ChangeWorkspaceLinks set owning a GNS
	// subpage of a GNS page the workspace already owns as a link. Its `url`
	// and `owned_page_url` fields name the two.
	ArmSubpageOfOwnedLink = "subpage_of_owned_link"
	// ArmOwnedLinkUnshown is a ChangeWorkspaceLinks show leaving an owned
	// link unshown while it shows a reference, when the owned links alone fit
	// the menu. Its `owned_url` and `reference_url` fields name the two.
	ArmOwnedLinkUnshown = "owned_link_unshown"
	// ArmNoBrowserConfigured is an OpenExternal on a daemon that resolved no
	// external browser launcher at all.
	ArmNoBrowserConfigured = "no_browser_configured"
	// ArmLaunchFailed is an OpenExternal whose launcher would not run. It
	// carries the launcher's own account of the failure as `detail`.
	ArmLaunchFailed = "launch_failed"
	// ArmGitFailed is a CreateProject whose `git init` or empty first commit
	// failed (its directory removed). It carries git's OWN account as
	// `detail`.
	ArmGitFailed = "git_failed"
	// ArmUncommittedChanges is a delivered FinishWorkspace whose worktree
	// holds uncommitted or untracked changes, which the finish would remove.
	// It carries the worktree as `dir` and the account as `detail`.
	ArmUncommittedChanges = "uncommitted_changes"
	// ArmPurging is an OpenWorkspace of a workspace whose purge has begun
	// (purge.go): its transcripts and record are being deleted.
	ArmPurging = "purging"
	// ArmUnreadable is a ListWorkspaceTranscripts whose shim could not read the
	// vendor project directory. It carries the path and the read's own account.
	ArmUnreadable = "unreadable"
	// ArmUnknownTranscript is a BindWorkspaceSession naming an id no transcript
	// in the workspace's directory carries.
	ArmUnknownTranscript = "unknown_transcript"
	// ArmAlreadyBound is a BindWorkspaceSession naming the conversation the
	// workspace already runs. Nothing is changed.
	ArmAlreadyBound = "already_bound"
	// ArmTranscriptActive is a BindWorkspaceSession on a transcript something
	// is writing to right now: two writers on one conversation is data loss.
	ArmTranscriptActive = "transcript_active"
	// ArmTranscriptHeld is a BindWorkspaceSession on a conversation another
	// workspace in this daemon's registry is bound to.
	ArmTranscriptHeld = "transcript_held"
	// ArmTurnInFlight is a session-level verb asked for while a turn runs. A
	// bind is not an interrupt.
	ArmTurnInFlight = "turn_in_flight"
	// ArmStopFailed is a BindWorkspaceSession whose current session would not
	// end. It carries the stop's own account as `detail`.
	ArmStopFailed = "stop_failed"
	// ArmStartFailed is a BindWorkspaceSession whose session on the newly
	// bound conversation would not come up. THE BINDING STANDS: the record
	// names the conversation the user chose, and the ordinary open path brings
	// it up next.
	ArmStartFailed = "start_failed"
)

// Refusal is a state the daemon must refuse for which the contract has no
// typed error arm yet. Its message is EXACTLY the form ERROR-ARMS.md
// prescribes, so the transport can answer it verbatim.
//
// Rpc is filled in by whichever rpc's body raised it; a refusal raised by a
// shared helper leaves it empty and renders "<Rpc>", which the handler
// replaces with WithRpc before answering.
type Refusal struct {
	// Rpc is the rpc name the arm belongs to, empty when the raiser is shared.
	Rpc string
	// Arm is the intended arm's name.
	Arm string
	// Reason is the human-readable cause.
	Reason string
	// NotFound marks an unknown-id refusal, which answers CodeNotFound rather
	// than CodeFailedPrecondition.
	NotFound bool
	// Fields are the intended arm message's OWN field values, keyed by proto
	// field name. An arm that carries evidence — CreateWorkspaceBaseRefUnresolved's
	// `ref`, for one — gets that evidence rather than only the sentence: the
	// transport copies this map onto the arm it sets, so a field the refusal
	// states is a field the client reads.
	Fields map[string]any
}

// Error renders the exact message ERROR-ARMS.md prescribes.
func (r *Refusal) Error() string {
	return fmt.Sprintf("intended arm: %sError.%s: %s", r.RpcLabel(), r.Arm, r.Reason)
}

// RpcLabel is the rpc the refusal names, or "<Rpc>" for one not yet named
// (WithRpc).
func (r *Refusal) RpcLabel() string {
	if r.Rpc == "" {
		return "<Rpc>"
	}
	return r.Rpc
}

// WithRpc names the rpc a shared refusal surfaced under. It returns a copy, so
// two handlers naming the same shared refusal cannot overwrite each other. The
// arm's field values are copied too, so the rename never drops the evidence.
func (r *Refusal) WithRpc(rpc string) *Refusal {
	out := *r
	out.Rpc = rpc
	// No two refusals share a map.
	out.Fields = maps.Clone(r.Fields)
	return &out
}

// AsRefusal reports whether err is one of these refusals, which is how the
// transport decides between an intended-arm answer and an ordinary failure.
func AsRefusal(err error) (*Refusal, bool) {
	var r *Refusal
	if errors.As(err, &r) {
		return r, true
	}
	return nil, false
}
