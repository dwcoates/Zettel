package workspaceapi

import (
	"strings"

	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/viewapi"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"
)

// FinishWaits is everything that blocks a delivered or abandoned finish: the
// quietness blockers (blockedClose) and, for a user's or an agent's finish,
// the family rule (workspacestate.HasOpenChildrenError). Each clears on its own, which is
// what lets a finish stand (zettel.v1.FinishWorkspaceDelivered.stand).
type FinishWaits struct {
	// Blocked is the quietness evidence, nil while the workspace is quiet.
	Blocked *viewapi.FinishBlocked
	// Family is the open children and workspaces landing into it, nil while
	// it has none.
	Family *workspacestate.HasOpenChildrenError
}

// None reports whether nothing blocks the finish.
func (w FinishWaits) None() bool { return w.Blocked == nil && w.Family == nil }

// Standing is the footer's standing finish state over W: the quietness
// evidence, marked standing, with one composed sentence over every blocker.
// Nil when nothing blocks.
func (w FinishWaits) Standing() *viewapi.FinishBlocked {
	if w.None() {
		return nil
	}
	out := viewapi.FinishBlocked{Reason: "open_children", Standing: true}
	var parts []string
	if w.Blocked != nil {
		out = *w.Blocked
		out.Standing = true
		parts = append(parts, w.Blocked.Detail)
	}
	if w.Family != nil {
		if len(w.Family.Children) > 0 {
			parts = append(parts, "its open children have not finished: "+familyNames(w.Family.Children))
		}
		if len(w.Family.LandingInto) > 0 {
			parts = append(parts, "the workspaces landing into it have not finished: "+familyNames(w.Family.LandingInto))
		}
	}
	out.Detail = "waiting to finish: " + strings.Join(parts, "; ")
	return &out
}

// Proto is W on the wire (zettel.v1.WorkspaceFinishWaits): the quietness
// evidence with its composed sentence, and the family refusal's members.
func (w FinishWaits) Proto() *zettelv1.WorkspaceFinishWaits {
	out := &zettelv1.WorkspaceFinishWaits{}
	if w.Blocked != nil {
		out.Blocked = FinishBlockedProto(w.Blocked)
	}
	if f := w.Family; f != nil {
		out.OpenChildren = &zettelv1.WorkspaceHasOpenChildren{
			Parent: f.Parent.Ref(), Children: familyRefs(f.Children), LandingInto: familyRefs(f.LandingInto),
		}
	}
	return out
}

// FinishBlockedProto is BLOCKED on the wire
// (zettel.v1.WorkspaceFinishBlocked): THE ONE MAPPING of the quietness
// evidence, which the `blocked` refusal (refuseBlockedFinish) and a standing
// finish's waits (FinishWaits.Proto) both carry, so the two can never say it
// differently.
func FinishBlockedProto(b *viewapi.FinishBlocked) *zettelv1.WorkspaceFinishBlocked {
	return &zettelv1.WorkspaceFinishBlocked{
		TurnInFlight: b.TurnInFlight, LiveWork: b.LiveWork,
		MergeQueued: b.MergeQueued, Summary: b.Detail,
	}
}

// familyRefs is MEMBERS as workspace refs, in their order.
func familyRefs(members []workspacestate.FamilyRef) []*workspacev1.WorkspaceRef {
	refs := make([]*workspacev1.WorkspaceRef, len(members))
	for i, member := range members {
		refs[i] = member.Ref()
	}
	return refs
}

// familyNames is MEMBERS' names, comma-separated, in their order.
func familyNames(members []workspacestate.FamilyRef) string {
	names := make([]string, len(members))
	for i, member := range members {
		names[i] = member.Name
	}
	return strings.Join(names, ", ")
}

// FinishWithdrawal names what withdrew a standing finish request.
type FinishWithdrawal string

const (
	// WithdrawnByRequest is WithdrawWorkspaceFinish: the workspace's agent, the
	// user, or another workspace's agent asked.
	WithdrawnByRequest FinishWithdrawal = "request"
	// WithdrawnByUserPrompt is a prompt the user sent the workspace: the user
	// works with it again, so it is never finished under them.
	WithdrawnByUserPrompt FinishWithdrawal = "user_prompt"
	// WithdrawnByHeldPromptRelease is the user releasing a held prompt to the
	// workspace's session, which delivers the user's own intent.
	WithdrawnByHeldPromptRelease FinishWithdrawal = "held_prompt_released"
)
