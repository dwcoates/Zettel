package workspace

import (
	"context"
	"errors"
	"fmt"

	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/workspacestate"
	workspacev1 "zettel/proto/workspace/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// A workspace's STANDINGS are what its agent says about where its work
// stands, beside what the daemon observes: whether it is a one-shot, and
// whether it waits on another workspace.

const (
	opSetOneShot        = "daemon.workspace.set_one_shot"
	opTakeBackOneShot   = "daemon.workspace.take_back_one_shot"
	opSetCorrespondence = "daemon.workspace.set_correspondence"
)

// OneShotTakeBack names what took a one-shot back from its agent for the user
// (TakeBackOneShot).
type OneShotTakeBack string

const (
	// TakenBackByUserPrompt is a prompt the user submitted, from the editor
	// or the webapp (promptorigin.UserSent).
	TakenBackByUserPrompt OneShotTakeBack = "user_prompt"
	// TakenBackByReopen is a closed one-shot reopened (OpenWorkspace).
	TakenBackByReopen OneShotTakeBack = "reopen"
)

// The standings' refusal arms.
const (
	// ArmClosed is a standing set on a finished workspace (the `finished`
	// arm of each standing's error).
	ArmClosed = "finished"
	// ArmNoCreationJob is a one-shot mark on a registered workspace, which
	// records no creation to mark.
	ArmNoCreationJob = "no_creation_job"
	// ArmRequesterMayNotSet is a standing asked by a workspace the rule does
	// not let set it.
	ArmRequesterMayNotSet = "requester_may_not_set"
	// ArmMainWorkspace is a one-shot mark on a repository's main workspace,
	// which is never a one-shot.
	ArmMainWorkspace = "main_workspace"
	// ArmUnknownAwaited is a correspondence mark naming no registered
	// workspace, or the marked workspace itself.
	ArmUnknownAwaited = "unknown_awaited"
)

// SetOneShot marks WS a one-shot, or unmarks it, as ASKER asks (nil for the
// user), and answers the completion directive a marked workspace now follows
// (empty when unmarked). The workspace itself, its owner, or the user may
// ask (workspacestate.Workspace.MayAct). Any created workspace may be marked, a child
// included; the mark decides only whether it finishes unattended, since every
// workspace may land itself.
//
// THE MARK NEVER MOVES THE WORKSPACE IN THE SIDEBAR (owner request,
// 2026-11-03): a one-shot files itself into a subsection like any other
// workspace, so an unmark leaves it where it is arranged and asks it to file
// nothing.
func (v *verbs) SetOneShot(ctx context.Context, ws ids.WorkspaceID, asker *ids.WorkspaceID, oneShot bool) (string, error) {
	const rpc = "SetWorkspaceOneShot"
	record, log, err := v.owned(ctx, rpc, ws)
	if err != nil {
		return "", err
	}
	directive, err := v.recordOneShot(ctx, log, rpc, record, asker, oneShot)
	if err != nil {
		return "", err
	}
	v.republishRegistry(ctx, log, opSetOneShot)
	return directive, nil
}

// recordOneShot is SetOneShot up to the roster's publish, for the workspace
// RECORD, which the caller read.
func (v *verbs) recordOneShot(ctx context.Context, log dlog.Logger, rpc string, record workspacestate.Workspace, asker *ids.WorkspaceID, oneShot bool) (string, error) {
	ws := record.ID
	fields := dlog.Context{"one_shot": oneShot, "asker": optionalAsker(asker)}
	if err := v.standingOpen(log, rpc, record); err != nil {
		return "", err
	}
	// A SPACE'S LEAD IS NEVER A ONE-SHOT: it stands for as long as its space
	// does, and splits its work off into created workspaces. Decided before
	// anything else about the mark; an unmark passes.
	if oneShot && record.Leads != workspacestate.LeadsNothing {
		return "", refuse(log, rpc, ArmMainWorkspace,
			fmt.Sprintf("workspace %q (%s) leads its repository's %s space, and a lead is never a one-shot; asked by %s", ws, record.Dir, record.Leads, optionalAsker(asker)), false)
	}
	if !record.MayAct(optionalAsker(asker)) {
		return "", refuse(log, rpc, ArmRequesterMayNotSet, fmt.Sprintf("workspace %s is neither the workspace nor its owner", optionalAsker(asker)), false)
	}
	var directive string
	if oneShot {
		// THE DIRECTIVE IS THE DAEMON'S OWN (completionDirective): a corpus
		// that cannot give it is the daemon's fault, not the repository's.
		var err error
		directive, err = v.completionDirective()
		if err != nil {
			log.Error(opSetOneShot, "could not read the daemon's one-shot completion directive", dlog.WithCause(fields, err))
			return "", fmt.Errorf("set one-shot on %q: %w", ws, err)
		}
	}
	err := v.deps.DB.SetOneShot(ctx, ws, oneShot)
	if errors.Is(err, state.ErrNotFound) {
		return "", refuse(log, rpc, ArmNoCreationJob, "the workspace was registered rather than created, so it records no creation to mark", false)
	}
	if err != nil {
		log.Error(opSetOneShot, "could not record the workspace's one-shot standing", dlog.WithCause(fields, err))
		return "", fmt.Errorf("set one-shot on %q: %w", ws, err)
	}
	log.Info(opSetOneShot, "recorded the workspace's one-shot standing", fields)
	return directive, nil
}

// TakeBackOneShot clears WS's one-shot mark because the user took the
// workspace back, as BY says: the agent no longer finishes it unattended, so
// no agent has to remember to unmark itself. A workspace that is not marked is
// left as it is, and so is a closed one, whose mark records the one-shot it
// finished: a reopen clears it once the row is open. The clear is what
// SetOneShot(not one-shot) asked by the user records.
//
// IT DOES NOT PUBLISH THE ROSTER, and answers whether it cleared a mark, which
// the row draws until its caller publishes. A publish reads the whole registry,
// 52 and 98 ms of the two prompts measured on 2026-12-25 and 26, and the
// prompt that takes a workspace back is drawn after this answers. So the
// prompt goes first and the publish follows it, and a reopen's is the one
// it ends with anyway.
//
// THE PROMPT THAT FOLLOWS THE USER'S OWN STOP OF A TURN TAKES NOTHING BACK: the
// user interrupting and prompting again is steering the unattended work, not
// stepping in to finish it. The next user prompt takes the one-shot back as
// usual. A reopen is not a prompt and neither consumes nor honors a stop.
//
// THE PROMPT IS ITS SEND KEY, so another try of the prompt that followed the
// stop is still that prompt, and takes nothing back either. The stop is held in
// memory: a daemon that did not see it takes the one-shot back.
func (v *verbs) TakeBackOneShot(ctx context.Context, ws ids.WorkspaceID, by OneShotTakeBack, send string) (bool, error) {
	const verb = "TakeBackOneShot"
	record, log, err := v.owned(ctx, verb, ws)
	if err != nil {
		return false, err
	}
	if !record.OneShot || record.Finished {
		return false, nil
	}
	if by == TakenBackByUserPrompt && v.followsStop(ws, send) {
		log.Info(opTakeBackOneShot, "the prompt followed the user's own stop of a turn; the one-shot is kept", dlog.Context{"idempotency_key": send})
		return false, nil
	}
	_, err = v.recordOneShot(ctx, log, verb, record, nil, false)
	if err != nil {
		log.Error(opTakeBackOneShot, "could not clear the one-shot mark of a workspace the user took back", dlog.Context{
			"cleared_by": string(by), "cause": err.Error()})
		return false, fmt.Errorf("take back one-shot %q: %w", ws, err)
	}
	log.Info(opTakeBackOneShot, "the user took the one-shot back; its mark is cleared", dlog.Context{"cleared_by": string(by)})
	return true, nil
}

// userStop is the user's own stop of a workspace's turn.
type userStop struct {
	// followedBy is the send key of the first user prompt after it, empty
	// while none has followed.
	followedBy string
}

// followsStop reports whether SEND is the first user prompt after the user's
// own stop of WS's turn, or another try of it. Any other prompt ends the stop.
func (v *verbs) followsStop(ws ids.WorkspaceID, send string) bool {
	for {
		held, ok := v.stopped.Load(ws)
		if !ok {
			return false
		}
		stop := held.(userStop)
		switch stop.followedBy {
		case send:
			return true
		case "":
			if v.stopped.CompareAndSwap(ws, held, userStop{followedBy: send}) {
				return true
			}
		default:
			if v.stopped.CompareAndDelete(ws, held) {
				return false
			}
		}
	}
}

// SetCorrespondence marks WS awaiting correspondence from AWAITED, or clears
// the mark with nil, as ASKER asks (nil for the user). Only the workspace
// itself or the user may ask. The footer is told the awaited workspace's
// name, which stands the background arm while no turn runs.
func (v *verbs) SetCorrespondence(ctx context.Context, ws ids.WorkspaceID, asker *ids.WorkspaceID, awaited *ids.WorkspaceID) error {
	const rpc = "SetWorkspaceCorrespondence"
	record, log, err := v.owned(ctx, rpc, ws)
	if err != nil {
		return err
	}
	fields := dlog.Context{"asker": optionalAsker(asker), "awaited": optionalAsker(awaited)}
	if err := v.standingOpen(log, rpc, record); err != nil {
		return err
	}
	if asker != nil && *asker != ws {
		return refuse(log, rpc, ArmRequesterMayNotSet, fmt.Sprintf("workspace %s is not the workspace", *asker), false)
	}
	name := ""
	if awaited != nil {
		target, err := v.deps.DB.Workspace(ctx, *awaited)
		switch {
		case *awaited == ws, errors.Is(err, state.ErrNotFound):
			return refuseWith(log, rpc, ArmUnknownAwaited, fmt.Sprintf("workspace %s is no other registered workspace to await", *awaited), true,
				map[string]any{"awaited": &workspacev1.WorkspaceRef{Id: string(*awaited)}})
		case err != nil:
			log.Error(opSetCorrespondence, "could not read the awaited workspace", dlog.WithCause(fields, err))
			return fmt.Errorf("set correspondence on %q: %w", ws, err)
		}
		name = target.Name
	}
	if err := v.deps.DB.SetAwaiting(ctx, ws, awaited); err != nil {
		log.Error(opSetCorrespondence, "could not record what the workspace awaits", dlog.WithCause(fields, err))
		return fmt.Errorf("set correspondence on %q: %w", ws, err)
	}
	v.deps.Footer.SetAwaiting(ws, name)
	log.Info(opSetCorrespondence, "recorded what the workspace awaits", fields)
	return nil
}

// restoreAwaiting tells the footer what a registering workspace awaits, so a
// restarted daemon draws a workspace still waiting in the background.
func (v *verbs) restoreAwaiting(ctx context.Context, log dlog.Logger, record workspacestate.Workspace) error {
	if record.Awaiting == nil {
		return nil
	}
	awaited, err := v.deps.DB.Workspace(ctx, *record.Awaiting)
	if err != nil {
		log.Error(opSetCorrespondence, "could not read the workspace a registering workspace awaits", dlog.WithCause(dlog.Context{"awaited": string(*record.Awaiting)}, err))
		return fmt.Errorf("restore what %q awaits: %w", record.ID, err)
	}
	v.deps.Footer.SetAwaiting(record.ID, awaited.Name)
	return nil
}

// standingOpen refuses a standing on a closed workspace.
func (v *verbs) standingOpen(log dlog.Logger, rpc string, record workspacestate.Workspace) error {
	if record.Finished {
		return refuse(log, rpc, ArmClosed, "a closed workspace runs no agent whose work could stand anywhere", false)
	}
	return nil
}

// optionalAsker is ASKER's id, empty for the user.
func optionalAsker(asker *ids.WorkspaceID) ids.WorkspaceID {
	if asker == nil {
		return ""
	}
	return *asker
}
