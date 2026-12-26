package workspace

import (
	"context"
	"fmt"
	"maps"

	"zettel/daemon/internal/state/workspacestate"
	workspacev1 "zettel/proto/workspace/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/envc"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/tempdirs"
)

// opRefusal is the operation a verb's typed refusal is logged under. A refusal
// raised here is an ORDINARY ANSWER — the contract carries an arm for it and
// the client reads that arm — so it is recorded at INFO. Only a genuinely
// unlanded arm warns, and it does so once, at the transport, through
// server.UnlandedArm under "daemon.refusal.unlanded_arm"; that operation stays
// usable for reconciling daemon/ERROR-ARMS.md precisely because this one does
// not borrow it.
const opRefusal = "daemon.refusal.typed"

// opTemporarySeam is the ERROR a test-run daemon records when it refuses a
// temporary folder with no test registration root (temporaryRefusal).
const opTemporarySeam = "daemon.refusal.temporary_seam_missing"

// The arm names this package refuses under. They exist as constants because
// each one is a row in daemon/ERROR-ARMS.md and the two must not drift.
const (
	// ArmUngatedWithoutConsent is a model/mode combination that disables the
	// permission gate with no consent recorded.
	ArmUngatedWithoutConsent = "ungated_without_consent"
	// ArmUnknownOwner is a create of a child whose parent the registry does
	// not hold, in any repository.
	ArmUnknownOwner = "unknown_owner"
	// ArmUnknownLandingTarget is a create that lands into a workspace the
	// registry does not hold in the create's repository.
	ArmUnknownLandingTarget = "unknown_landing_target"
	// ArmOriginRemoteMissing is a primary create cut from origin in a
	// repository that has no origin remote, so nothing could be fetched.
	ArmOriginRemoteMissing = "origin_remote_missing"
	// ArmOriginFetchFailed is a primary create cut from origin whose fetch of
	// origin's primary branch failed although the remote exists.
	ArmOriginFetchFailed = "origin_fetch_failed"
	// ArmUnknownForkSource is a create whose context forks a workspace the
	// registry does not hold, in any repository.
	ArmUnknownForkSource = "unknown_fork_source"
	// ArmUnknownRequester is a create whose requesting workspace the registry
	// does not hold.
	ArmUnknownRequester = "unknown_requester"
	// ArmUnknownSourceBranch refuses a create cut from a source branch that
	// does not exist (zettel.v1.CreateWorkspaceError.unknown_source_branch).
	ArmUnknownSourceBranch = "unknown_source_branch"
	// ArmNoSlug is a creation that carries neither a name nor the prompt it
	// needs. Since the naming call replaced word truncation it has exactly one
	// site left: the PROMPTLESS ONE-SHOT, which is an argument-validation
	// failure. Everything the model could not answer is ArmNamingFailed.
	ArmNoSlug = "no_slug"
	// ArmNameBranchExists refuses a supplied create name whose branch already
	// exists in the repository while no registered workspace that has not
	// landed holds it (zettel.v1.CreateWorkspaceError.name_branch_exists),
	// naming the branch and its `head`.
	ArmNameBranchExists = "name_branch_exists"
	// ArmForkSourceHasNoConversation is a fork into the primary branch whose
	// source never had a conversation.
	ArmForkSourceHasNoConversation = "fork_source_has_no_conversation"
	// ArmForkSourceHasNoFinishedTurn is a fork whose source's conversation
	// holds no finished turn: a fork carries only finished turns, so it would
	// carry nothing (ErrForkNothingFinished).
	ArmForkSourceHasNoFinishedTurn = "fork_source_has_no_finished_turn"
	// ArmConversationOwned is a StartSession the shim refused because ANOTHER
	// shim holds this workspace's conversation: it took the workspace kernel
	// lock first, and two vendor processes on one conversation is what that
	// lock exists to prevent. OpenWorkspaceError has no arm for it.
	ArmConversationOwned = "conversation_owned"
	// ArmAlreadyStarted is a StartSession the shim refused because it ALREADY
	// serves a session: one shim serves exactly one. The daemon never sends a
	// second StartSession to a shim it adopted, so reaching this arm means the
	// daemon dialed a live shim it did not recognize as one — and that is a
	// state a client must be told about by NAME rather than through an untyped
	// internal. OpenWorkspaceError has no arm for it.
	ArmAlreadyStarted = "already_started"
	// ArmStartSessionUnspecified is a StartSessionFailure whose `cause` oneof
	// is unset — illegal on the wire, surfaced rather than guessed at.
	ArmStartSessionUnspecified = "start_session_unspecified"
	// ArmVendorStartFailed is a StartSession the shim refused because the
	// VENDOR failed to start inside an already-running shim: the shim process
	// itself is up and serving, so this is neither `spawn_failed` nor
	// `shim_start_failed`, both of which name the SHIM PROCESS failing.
	// LANDING 9 landed OpenWorkspaceError.vendor_start_failed{detail}, so the
	// shim's own account is relayed on that TYPED arm.
	ArmVendorStartFailed = "vendor_start_failed"
	// ArmUnknownSession is a StartSession(resume) the shim refused because it
	// has no transcript for the named conversation. The transcript-aware
	// source classifier keeps a never-turned session off this path, so the arm
	// is a genuinely VANISHED transcript, named rather than described.
	ArmUnknownSession = "unknown_session"
	// ArmNoChange is a task update asking for what the task already holds.
	ArmNoChange = "no_change"
	// ArmAskSessionEnded is an answer to a card that WAS standing, refused by
	// the shim `no_open_ask`: the session that posed the ask no longer holds
	// it, so the card is settled abandoned and nothing was sent. Every answer
	// endpoint carries it by this name (AnswerQuestionError.ask_session_ended).
	ArmAskSessionEnded = "ask_session_ended"
	// ArmMultiPickOnSingleSelect is more than one choice on a single-select
	// question.
	ArmMultiPickOnSingleSelect = "multi_pick_on_single_select"
	// ArmWorkspaceDisabled is a cold gate's answer on a disabled workspace.
	ArmWorkspaceDisabled = "workspace_disabled"
	// ArmBlankCommand is a RequestCommandSupport with no command named.
	ArmBlankCommand = "blank_command"
	// ArmOneShotPolicyMissing is a one-shot create in a repository that states
	// no one-shot policy of its own. It is DISTINCT from ArmBriefMissing,
	// which is a brief absent from the source that WAS chosen; this arm is the
	// repository having no policy source at all.
	ArmOneShotPolicyMissing = "one_shot_policy_missing"
	// ArmDuplicateLabel is a ChangeWorkspaceLinks set or relabel giving a
	// link the label another of the workspace's links carries. Its `url`,
	// `label` and `other_url` fields name the two.
	ArmDuplicateLabel = "duplicate_label"
)

// namedRefusal names the rpc a SHARED raiser's refusal surfaced under, leaving
// every other error untouched. A helper both RegisterWorkspace and
// RegisterRepository run cannot know which of them is answering, so it raises
// its refusals with no rpc and each caller states its own -- which is what
// WithRpc's copy-on-rename exists for.
func namedRefusal(err error, rpc string) error {
	if r, ok := AsRefusal(err); ok {
		return r.WithRpc(rpc)
	}
	return err
}

// temporaryRefusal answers the typed refusal for the registry's
// temporary-directory refusal (tempdirs.InsideError), recorded at INFO like
// every refusal, and nil for any other error. It is how every verb that
// reaches the registry's guard answers it, so the arm and its two fields are
// spelled once.
func temporaryRefusal(log dlog.Logger, rpc string, err error) *Refusal {
	inside, ok := tempdirs.AsInside(err)
	if !ok {
		return nil
	}
	if inside.SeamMissing {
		// A TEST HARNESS THAT NEVER STATED ITS SEAM. The refusal stands and
		// is answered as ever, but a test-run daemon refusing a temporary
		// folder with no exempt root is a launcher defect, and at INFO it
		// passed silently: the e2e-emacs layer's workspaces simply never
		// appeared (2026-10-06). At ERROR every harness's warning sweep fails
		// the run that hit it, naming the variable to set.
		log.Error(opTemporarySeam, "a test-run daemon ("+envc.EnvForbidVendorCalls+" set) refused {dir} with no "+tempdirs.EnvTestRoot+": the harness that launched it must name its run's root there", dlog.Context{
			"rpc": rpc, "dir": inside.Dir, "temporary_root": inside.Root,
		})
	}
	return refuseWith(log, rpc, ArmInsideTemporaryDirectory, inside.Error(), false, map[string]any{
		"dir": inside.Dir, "temporary_root": inside.Root,
	})
}

// refuse records the refusal at INFO and returns it. Every refusal site in this
// package goes through here, so every verb's refusal is recorded the same way.
func refuse(log dlog.Logger, rpc, arm, reason string, notFound bool) *Refusal {
	return refuseWith(log, rpc, arm, reason, notFound, nil)
}

// refusedByFamily reports whether ERR is a family rule refusing the write
// (wsm/family.go), recording it at INFO under OP when it is. Such a refusal is
// an ANSWER, never a failure: the server maps it onto the rpc's shared arm
// (has_open_children, parent_not_open), and nothing was written.
func refusedByFamily(log dlog.Logger, op string, err error) bool {
	if !workspacestate.IsFamilyRefusal(err) {
		return false
	}
	log.Info(op, "a family rule refused the request; nothing was written", dlog.Context{"cause": err.Error()})
	return true
}

// refuseRepositoryLead answers workspacestate.ErrRepositoryLeadStaysOpen, recorded at
// INFO under OP as every family rule's refusal is, when RECORD is its
// repository's lead, nil otherwise. A verb that would take a workspace out of
// the Open section asks it BEFORE its first step, so a refused backlog or
// close never interrupts the lead's running turn. The store refuses the write
// too, which is the guarantee (wsm/family.go).
func refuseRepositoryLead(log dlog.Logger, op string, record workspacestate.Workspace) error {
	if record.Leads != workspacestate.SpaceRepository {
		return nil
	}
	err := fmt.Errorf("workspace %s leads its repository: %w", record.ID, workspacestate.ErrRepositoryLeadStaysOpen)
	refusedByFamily(log, op, err)
	return err
}

// requireOpenParent asks the family rules whether PARENT is open, ahead of
// work a refused request must not have done (wsm.DB.RequireOpenParent). It
// answers the rule's refusal (recorded at INFO under OP), a read that failed
// (recorded at ERROR under OP), or nil for an open parent.
func (v *verbs) requireOpenParent(ctx context.Context, log dlog.Logger, op string, parent ids.WorkspaceID) error {
	err := v.deps.DB.RequireOpenParent(ctx, parent)
	if err == nil || refusedByFamily(log, op, err) {
		return err
	}
	log.Error(op, "could not read whether the parent is open", dlog.Context{"parent": string(parent), "cause": err.Error()})
	return fmt.Errorf("read whether parent %q is open: %w", parent, err)
}

// refuseUnrestorable refuses RPC with ArmWorktreeUnrestorable for RECORD:
// nothing is left to check its worktree out from. The arm carries the
// recorded directory and branch as its evidence beside DETAIL, the sentence
// naming which of them is gone.
func refuseUnrestorable(log dlog.Logger, rpc string, record workspacestate.Workspace, detail string) *Refusal {
	return refuseWith(log, rpc, ArmWorktreeUnrestorable, detail, false,
		map[string]any{"dir": record.Dir, "branch": record.Branch})
}

// refuseNamingWorkspace is refuseWith for an arm whose one field is the
// workspace WS it names (`workspace`, a workspace.v1.WorkspaceRef): the create
// arms naming a fork source, a landing target or a requester.
func refuseNamingWorkspace(log dlog.Logger, rpc, arm, reason string, notFound bool, ws ids.WorkspaceID) *Refusal {
	return refuseWith(log, rpc, arm, reason, notFound, map[string]any{"workspace": &workspacev1.WorkspaceRef{Id: string(ws)}})
}

// refuseWith is refuse for an arm that carries its OWN fields as evidence. A
// sentence is not a field: an arm spelling `ref` wants the ref, and a client
// reading the arm rather than the prose would otherwise get an empty string.
func refuseWith(log dlog.Logger, rpc, arm, reason string, notFound bool, fields map[string]any) *Refusal {
	r := &Refusal{Rpc: rpc, Arm: arm, Reason: reason, NotFound: notFound, Fields: maps.Clone(fields)}
	ctx := dlog.Context{
		"rpc":       rpc,
		"arm":       arm,
		"reason":    reason,
		"not_found": notFound,
	}
	for name, value := range r.Fields {
		ctx["arm_"+name] = value
	}
	log.With(ctx).Info(opRefusal, "intended arm: {rpc_label}Error.{arm}: {reason}", dlog.Context{"rpc_label": r.RpcLabel(), "arm": arm, "reason": reason})
	return r
}
