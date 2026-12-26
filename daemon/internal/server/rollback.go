package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/promptapi"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/workspaceapi"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/prompts"
	"zettel/daemon/internal/replyquote"
)

const opRollback = "daemon.server.rollback"

// rollbackExcerptRunes is how much of the prompt the confirmation names.
const rollbackExcerptRunes = 60

// rollbackPlan is what a planned rollback would do, as the confirmation
// stated it. The token names one; RollBack performs it only while planning
// again would state the same thing.
type rollbackPlan struct {
	ws       ids.WorkspaceID
	row      *frontendv1.FeedId
	selected bool
	// named marks a plan for the prompt the request named
	// (PlanRollbackRequest.prompt).
	named   bool
	restore bool
	// followed reports agent output drawn after the prompt
	// (feed.Resolver.PromptFollowed).
	followed bool
	// requireBare marks a plan minted without a confirmation because nothing
	// followed its prompt (the stop key's second press): it stays valid only
	// while nothing does.
	requireBare bool
	turns       []ids.TurnID
	// prompts is how many of turns the reader sees a prompt of: what the
	// confirmation counts (viewapi.RollbackTarget.Prompts).
	prompts  int
	since    time.Time
	dropHeld []ids.TurnID
	running  bool
	detached int
	excerpt  string
	said     *conversationv1.UserSaid
	// asked is the question this plan's rollback was last refused with, nil
	// when none was: the person's answer to it is what lets the rollback end
	// background work.
	asked *endsWorkQuestion
}

// endsWorkQuestion is one RollBackError.confirm_required: its confirmation,
// and the handles of the live background work it was asked about.
type endsWorkQuestion struct {
	confirmation string
	work         []string
}

// standsAs reports whether rolling back NOW would do no more than the plan P
// said. What ended since is not a change: a turn that finished leaves nothing
// to interrupt, and background work is the confirmation's to hold
// (endsWorkQuestion), so a plan outlives the time a person takes to answer.
func (p rollbackPlan) standsAs(now rollbackPlan) bool {
	return p.ws == now.ws && p.row.GetValue() == now.row.GetValue() && p.restore == now.restore &&
		slices.Equal(p.turns, now.turns) && slices.Equal(p.dropHeld, now.dropHeld) &&
		(p.running || !now.running)
}

// PlanRollback says what rolling back would do, for the user to confirm, and
// mints the token that names it. See endpoint_plan_rollback.proto.
func (s *server) PlanRollback(
	ctx context.Context,
	req *connect.Request[zettelv1.PlanRollbackRequest],
) (*connect.Response[zettelv1.PlanRollbackResponse], error) {
	const rpc = "PlanRollback"
	if req.Msg.GetFiles() == nil {
		return nil, invalid("files", "a rollback states whether files are restored")
	}
	if err := validateWorkspaceRef("workspace", req.Msg.GetWorkspace()); err != nil {
		return nil, err
	}
	resp := &zettelv1.PlanRollbackResponse{}
	subject, cerr, done := s.subjectFor(ctx, rpc, req.Msg.GetWorkspace(), resp)
	if done {
		return answer(resp, cerr)
	}
	restore := req.Msg.GetRestoreFiles() != nil
	named := req.Msg.GetPrompt()
	plan, ok, err := s.planRollback(ctx, subject.Record.ID, subject.Log, restore, named)
	if cerr, late := s.overtaken(subject, rpc, resp); late {
		return answer(resp, cerr)
	}
	if err != nil {
		return nil, fail(subject.Log, rpc, err)
	}
	if !ok && named != nil {
		// A NAMED PROMPT IS NEVER QUIETLY REPLACED by another: the reader chose
		// that one, so a prompt rolled back or cut off since is refused.
		return answer(resp, s.refuse(subject.Log, rpc, resp, s.fill(refusal{
			Arm:    "prompt_not_reachable",
			Reason: "the named prompt is not one a rollback can reach",
			Fields: map[string]any{"prompt": named},
			Info:   true,
		})))
	}
	plan.named = named != nil
	if !ok {
		subject.Log.Info(opRollback, "a rollback was asked for with no prompt to roll back to", dlog.Context{"restore_files": restore})
		resp.Result = &zettelv1.PlanRollbackResponse_Success{Success: &zettelv1.PlanRollbackSuccess{
			Outcome: &zettelv1.PlanRollbackSuccess_NothingToRollBack{NothingToRollBack: &zettelv1.PlanRollbackNothingToRollBack{}}}}
		return connect.NewResponse(resp), nil
	}
	token := s.mintRollbackToken(plan)
	subject.Log.Info(opRollback, "planned a rollback for the user to confirm", plan.context())
	resp.Result = &zettelv1.PlanRollbackResponse_Success{Success: &zettelv1.PlanRollbackSuccess{
		Outcome: &zettelv1.PlanRollbackSuccess_Plan{Plan: plan.view(token)}}}
	return connect.NewResponse(resp), nil
}

// RollBack performs a confirmed plan. See endpoint_roll_back.proto.
func (s *server) RollBack(
	ctx context.Context,
	req *connect.Request[zettelv1.RollBackRequest],
) (*connect.Response[zettelv1.RollBackResponse], error) {
	const rpc = "RollBack"
	if req.Msg.GetToken().GetValue() == "" {
		return nil, invalid("token", "a rollback names the plan the user confirmed")
	}
	if err := validateWorkspaceRef("workspace", req.Msg.GetWorkspace()); err != nil {
		return nil, err
	}
	if err := validateRollBackResend(req.Msg.Resend); err != nil {
		return nil, err
	}
	if c := req.Msg.GetConfirmation(); c != nil && c.GetValue() == "" {
		return nil, invalid("confirmation", "a confirmation names the question the user answered")
	}
	resp := &zettelv1.RollBackResponse{}
	subject, cerr, done := s.subjectFor(ctx, rpc, req.Msg.GetWorkspace(), resp)
	if done {
		return answer(resp, cerr)
	}
	ws := subject.Record.ID
	// A TOKEN IS SPENT BY ITS FIRST USE, performed or refused: a confirmed plan
	// is one rollback. Only a rollback refused with a question puts its plan
	// back, for the answer (askBeforeEndingWork).
	s.mu.Lock()
	planned, known := s.rollbackPlans[req.Msg.GetToken().GetValue()]
	delete(s.rollbackPlans, req.Msg.GetToken().GetValue())
	s.mu.Unlock()
	if cerr, late := s.overtaken(subject, rpc, resp); late {
		return answer(resp, cerr)
	}
	stale := func(why string) (*connect.Response[zettelv1.RollBackResponse], error) {
		return answer(resp, s.refuse(subject.Log, rpc, resp, s.fill(refusal{Arm: "plan_stale", Reason: why, Info: true})))
	}
	if !known || planned.ws != ws {
		return stale("the plan is not one this daemon made for this workspace")
	}
	now, ok, err := s.planRollback(ctx, ws, subject.Log, planned.restore, planned.row)
	if cerr, late := s.overtaken(subject, rpc, resp); late {
		return answer(resp, cerr)
	}
	if err != nil {
		return nil, fail(subject.Log, rpc, err)
	}
	if !ok || !planned.standsAs(now) {
		return stale("the conversation changed since the rollback was planned")
	}
	if planned.requireBare && now.followed {
		return stale("agent output landed after the prompt since the rollback was offered without a confirmation")
	}
	// AN ANSWER COVERS ONLY THE WORK ITS QUESTION WAS ASKED ABOUT: anything
	// live beside it is asked about again.
	var mayEnd []string
	if c := req.Msg.GetConfirmation(); c != nil {
		if planned.asked == nil || planned.asked.confirmation != c.GetValue() {
			return stale("the confirmation does not answer the plan's own question")
		}
		mayEnd = planned.asked.work
	}
	// THE RESEND IS COMPOSED, AND VALIDATED AS SUBMITPROMPT VALIDATES IT,
	// BEFORE ANYTHING IS ROLLED BACK: a resend that cannot be sent refuses
	// the whole call while the conversation is still whole.
	var resend *zettelv1.SubmitPromptRequest
	if r := req.Msg.Resend; r != nil {
		resend = &zettelv1.SubmitPromptRequest{
			Workspace: req.Msg.GetWorkspace(), Said: r.GetWhole().GetSaid(), IdempotencyKey: r.GetIdempotencyKey(), Origin: r.GetOrigin(),
		}
		if err := validateSubmitPromptRequest(resend); err != nil {
			return nil, err
		}
	}
	result, err := s.deps.Verbs.RollBack(ctx, ws, workspaceapi.RollbackRequest{
		Turns: planned.turns, Since: planned.since, DropHeld: planned.dropHeld, RestoreFiles: planned.restore,
		MayEnd: mayEnd,
	})
	if err != nil {
		var ends *workspaceapi.RollbackEndsWork
		if errors.As(err, &ends) {
			return answer(resp, s.refuse(subject.Log, rpc, resp, s.askBeforeEndingWork(req.Msg.GetToken().GetValue(), planned, ends.Work)))
		}
		if r, ok := s.rollBackRefusalOf(err); ok {
			return answer(resp, s.refuse(subject.Log, rpc, resp, r))
		}
		if r, ok := s.asRefusal(err); ok {
			return answer(resp, s.refuse(subject.Log, rpc, resp, r))
		}
		return nil, fail(subject.Log, rpc, err)
	}
	// THE ROLLED-BACK PROMPT'S SELECTION ENDS WITH IT: its row is gone.
	if planned.selected {
		s.endSelection(subject.Log, ws, planned.row, returnToTail(), "rolled_back")
	}
	// THE COMPOSER HOLDS THE PERSON'S WORDS AGAIN (composerWords).
	success := &zettelv1.RollBackSuccess{Prompt: composerWords(subject.Log, planned.said)}
	if planned.restore {
		success.FilesRestored = &zettelv1.RollBackFilesRestored{Files: uint32(result.FilesRestored)}
	}
	subject.Log.Info(opRollback, "the conversation was rolled back", planned.context())
	if resend != nil {
		sent, err := s.SubmitPrompt(ctx, connect.NewRequest(resend))
		if err != nil {
			subject.Log.Error(opRollback, "the conversation was rolled back, but its resend could not be submitted",
				dlog.Context{"cause": err.Error(), "idempotency_key": resend.GetIdempotencyKey()})
			return nil, err
		}
		success.Resend = sent.Msg
		subject.Log.Info(opRollback, "the rollback's resend was submitted",
			dlog.Context{"idempotency_key": resend.GetIdempotencyKey(), "accepted": sent.Msg.GetSuccess() != nil})
	}
	resp.Result = &zettelv1.RollBackResponse_Success{Success: success}
	return connect.NewResponse(resp), nil
}

// validateRollBackResend requires a resend, when one is carried, to name its
// key, its origin and its whole prompt.
func validateRollBackResend(r *zettelv1.RollBackResend) *connect.Error {
	if r == nil {
		return nil
	}
	if r.GetIdempotencyKey() == "" {
		return invalid("resend.idempotency_key", "a resend's idempotency key is required")
	}
	if r.GetOrigin() == conversationv1.PromptOrigin_PROMPT_ORIGIN_UNSPECIFIED {
		return invalid("resend.origin", "a resend's origin is required")
	}
	switch edit := r.GetEdit().(type) {
	case *zettelv1.RollBackResend_Whole:
		return validateUserSaid("resend.whole.said", edit.Whole.GetSaid())
	}
	return invalid("resend.edit", "a resend's edit is required")
}

// mintRollbackToken files PLAN under a fresh token and answers the token: the
// one way a plan becomes one RollBack can perform. A plan of a workspace
// another daemon serves for good is kept nowhere: its RollBack is that
// daemon's.
func (s *server) mintRollbackToken(plan rollbackPlan) string {
	token := uuid.New().String()
	s.fileRollbackPlan(token, plan)
	return token
}

// fileRollbackPlan keeps PLAN under TOKEN for one RollBack.
func (s *server) fileRollbackPlan(token string, plan rollbackPlan) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.released.Marked(plan.ws) {
		s.rollbackPlans[token] = plan
	}
}

// askBeforeEndingWork is the refusal of a rollback that would end WORK, live
// background items nobody agreed to end: how many there are, for the person to
// be asked, and the confirmation their yes is sent back with. PLAN goes back
// under its TOKEN with the question, so the answer performs the same plan.
func (s *server) askBeforeEndingWork(token string, plan rollbackPlan, work []string) refusal {
	plan.asked = &endsWorkQuestion{confirmation: uuid.New().String(), work: work}
	s.fileRollbackPlan(token, plan)
	return s.fill(refusal{
		Arm:    "confirm_required",
		Reason: "the rollback would end live background work, so the user is asked first",
		Fields: map[string]any{
			"live_work_count": uint32(len(work)),
			"confirmation":    &zettelv1.RollbackConfirmation{Value: plan.asked.confirmation},
		},
		Info: true,
	})
}

// planLatestPrompt plans a files-keeping rollback to just before WS's latest
// reachable prompt: what the stop key rolls back. ok is false, logged under
// SITUATION, when no prompt is reachable or the latest cannot be planned.
func (s *server) planLatestPrompt(ctx context.Context, ws ids.WorkspaceID, log dlog.Logger, situation string) (rollbackPlan, bool, error) {
	prompts := s.deps.Feed.RollbackPrompts(ws)
	if len(prompts) == 0 {
		log.Info(opRollback, "{situation} and no prompt to roll back", dlog.Context{"situation": situation})
		return rollbackPlan{}, false, nil
	}
	latest := prompts[len(prompts)-1]
	plan, ok, err := s.planRollback(ctx, ws, log, false, latest)
	if err != nil {
		return rollbackPlan{}, false, err
	}
	if !ok {
		log.Info(opRollback, "{situation} and the latest prompt could not be planned", dlog.Context{"situation": situation, "row": latest.GetValue()})
		return rollbackPlan{}, false, nil
	}
	return plan, true, nil
}

// unansweredRollback plans the rollback a turn stop that asked for one
// performs (zettel.v1.InterruptTurn.roll_back_unanswered): the latest
// prompt's, when a turn is open and nothing the agent produced follows the
// prompt. ok is false, and the stop only stops, otherwise.
func (s *server) unansweredRollback(ctx context.Context, ws ids.WorkspaceID, log dlog.Logger) (rollbackPlan, bool, error) {
	plan, ok, err := s.planLatestPrompt(ctx, ws, log, "the stop key found a turn to stop")
	if err != nil || !ok {
		return rollbackPlan{}, false, err
	}
	if !plan.running || plan.followed {
		log.Info(opRollback, "the stop key's prompt is answered or no turn is open, so the stop rolls nothing back", plan.context())
		return rollbackPlan{}, false, nil
	}
	log.Info(opRollback, "nothing follows the stop key's prompt, so the stop rolls it back", plan.context())
	return plan, true, nil
}

// rollBackErrorOf answers the RollBackError a refused rollback ERR is
// relayed as. ERR is always a refusal (workspaceapi.InterruptOutcome
// .RollbackRefused), so a failure here is a defect, answered as one.
func (s *server) rollBackErrorOf(log dlog.Logger, rpc string, err error) (*zettelv1.RollBackError, error) {
	r, ok := s.rollBackRefusalOf(err)
	if !ok {
		return nil, fail(log, rpc, fmt.Errorf("a refused rollback carried a failure, not a refusal: %w", err))
	}
	holder := &zettelv1.RollBackResponse{}
	if !setResponseError(holder, r.Arm, r.Fields) {
		return nil, UnlandedArm(log, rpc, r.Arm, r.Reason, r.NotFound)
	}
	return holder.GetError(), nil
}

// interruptRollbackOffer answers what the stop key's second press offers for
// WS: nil when no prompt can be rolled back; `immediate`, with a token minted
// for the latest prompt, when nothing the agent produced follows it; `choose`
// when agent output does. See endpoint_interrupt.proto.
func (s *server) interruptRollbackOffer(ctx context.Context, ws ids.WorkspaceID, log dlog.Logger) (*zettelv1.InterruptNothingRunningRollback, error) {
	plan, ok, err := s.planLatestPrompt(ctx, ws, log, "the stop key found nothing running")
	if err != nil || !ok {
		return nil, err
	}
	if plan.followed {
		log.Info(opRollback, "the stop key found nothing running; agent output follows the latest prompt, so the reader chooses", plan.context())
		return &zettelv1.InterruptNothingRunningRollback{Offer: &zettelv1.InterruptNothingRunningRollback_Choose{
			Choose: &zettelv1.InterruptNothingRunningRollbackChoose{}}}, nil
	}
	plan.requireBare = true
	token := s.mintRollbackToken(plan)
	log.Info(opRollback, "the stop key found nothing running and nothing after the latest prompt; it is offered for rollback at once", plan.context())
	return &zettelv1.InterruptNothingRunningRollback{Offer: &zettelv1.InterruptNothingRunningRollback_Immediate{
		Immediate: &zettelv1.InterruptNothingRunningRollbackImmediate{Token: &zettelv1.RollbackToken{Value: token}}}}, nil
}

// rollBackRefusalOf answers the RollBackError arm a rollback the verbs
// refused is answered with: the queue's changed holds are a stale plan, and
// the shim's refusal names its own arm. false when ERR is a failure rather
// than a refusal.
func (s *server) rollBackRefusalOf(err error) (refusal, bool) {
	if !workspaceapi.IsRollbackRefusal(err) {
		return refusal{}, false
	}
	if errors.Is(err, promptapi.ErrHoldsChanged) {
		return s.fill(refusal{Arm: "plan_stale", Reason: "the held prompts changed since the rollback was planned", Info: true}), true
	}
	shim, ok := workspaceapi.AsShimRefusal(err)
	if !ok {
		panic(fmt.Sprintf("server: a rollback refusal is neither changed holds nor the shim's: %v", err))
	}
	return rollbackRefusal(s, shim), true
}

// rollbackRefusal maps the shim's refusal onto RollBackError's arm.
func rollbackRefusal(s *server, shim *workspaceapi.ShimRefusal) refusal {
	r := refusal{Arm: shim.Arm, Reason: shim.Detail}
	switch shim.Arm {
	case workspaceapi.ArmShimFilesNotRestorable:
		r.Fields = map[string]any{"vendor_message": shim.Detail}
	}
	return s.fill(r)
}

// planRollback works out what rolling back would do. ROW names the prompt
// (a named prompt, or a plan being checked again); nil resolves it: the
// selected prompt, else the latest. ok is false when no prompt can be rolled back to.
func (s *server) planRollback(ctx context.Context, ws ids.WorkspaceID, log dlog.Logger, restore bool, row *frontendv1.FeedId) (rollbackPlan, bool, error) {
	plan := rollbackPlan{ws: ws, restore: restore, row: row}
	if row == nil {
		if selected, kind, held := s.currentSelection(ws); held && kind == selectionPrompt {
			plan.row, plan.selected = selected, true
		} else if prompts := s.deps.Feed.RollbackPrompts(ws); len(prompts) > 0 {
			plan.row = prompts[len(prompts)-1]
		} else {
			return rollbackPlan{}, false, nil
		}
	}
	target, ok := s.deps.Feed.RollbackTarget(ws, plan.row)
	if !ok {
		return rollbackPlan{}, false, nil
	}
	plan.turns, plan.prompts, plan.said = target.Turns, target.Prompts, target.Said
	plan.excerpt = excerptOf(log, target.Said)
	first, err := s.deps.DB.Turn(ctx, ws, target.Turns[0])
	since := first.StartedAt
	switch {
	case errors.Is(err, state.ErrNotFound):
		// A PROMPT THE WORKSPACE NEVER RECORDED (one the vendor recorded first,
		// adopted from its transcript) has no queue position: no held prompt
		// was queued behind it, so none is dropped.
		since = time.Unix(1<<62, 0)
	case err != nil:
		return rollbackPlan{}, false, err
	}
	plan.since = since
	if plan.dropHeld, err = s.deps.Queue.HeldSince(ctx, ws, since); err != nil {
		return rollbackPlan{}, false, err
	}
	open, err := s.deps.DB.OpenTurns(ctx, ws)
	if err != nil {
		return rollbackPlan{}, false, err
	}
	plan.running = len(open) > 0
	plan.followed = s.deps.Feed.PromptFollowed(ws, plan.row)
	if restore {
		plan.detached = s.deps.Feed.LiveDetachedIn(ws, target.Turns)
	}
	return plan, true, nil
}

// view is the plan as the confirmation draws it.
func (p rollbackPlan) view(token string) *zettelv1.RollbackPlan {
	view := &zettelv1.RollbackPlan{
		Token:  &zettelv1.RollbackToken{Value: token},
		Target: &zettelv1.RollbackPlanTarget{Excerpt: p.excerpt, PromptsDropped: uint32(p.prompts)},
		Files:  &zettelv1.RollbackPlanFiles{},
	}
	switch {
	case p.named:
		view.Target.Chosen = &zettelv1.RollbackPlanTarget_Named{Named: &zettelv1.RollbackPlanTargetNamed{}}
	case p.selected:
		view.Target.Chosen = &zettelv1.RollbackPlanTarget_Selected{Selected: &zettelv1.RollbackPlanTargetSelected{}}
	default:
		view.Target.Chosen = &zettelv1.RollbackPlanTarget_Latest{Latest: &zettelv1.RollbackPlanTargetLatest{}}
	}
	if p.restore {
		restored := &zettelv1.RollbackPlanFilesRestored{}
		if p.detached > 0 {
			restored.CancelDetached = &zettelv1.RollbackPlanCancelDetached{Items: uint32(p.detached)}
		}
		view.Files.Files = &zettelv1.RollbackPlanFiles_Restored{Restored: restored}
	} else {
		view.Files.Files = &zettelv1.RollbackPlanFiles_Kept{Kept: &zettelv1.RollbackPlanFilesKept{}}
	}
	if p.running {
		view.Interrupt = &zettelv1.RollbackPlanInterrupt{}
	}
	if len(p.dropHeld) > 0 {
		view.DropQueued = &zettelv1.RollbackPlanDropQueued{Prompts: uint32(len(p.dropHeld))}
	}
	return view
}

func (p rollbackPlan) context() dlog.Context {
	return dlog.Context{
		"row": p.row.GetValue(), "selected": p.selected, "named": p.named, "restore_files": p.restore,
		"turns": len(p.turns), "prompts": p.prompts, "drop_held": len(p.dropHeld), "running": p.running, "detached": p.detached,
		"followed": p.followed, "require_bare": p.requireBare, "confirmed": p.asked != nil,
	}
}

// saidText is every text block of what the reader said, in order, joined by a
// blank line: the prompt's text in full.
func saidText(said *conversationv1.UserSaid) string {
	var texts []string
	for _, block := range said.GetContent().GetBlocks() {
		if t := block.GetText().GetText(); t != "" {
			texts = append(texts, t)
		}
	}
	return strings.Join(texts, "\n\n")
}

// composerWords is SAID as the composer holds it again after a rollback or a
// stop takes it back: the person's words alone. A reply's quote is left out,
// because a quote is the daemon's, made from a selection, and a resend replies
// to whatever is selected when it is sent (replyquote.Words). A span the host
// or the daemon injected is left out too, because the person never typed it,
// and the resend's delivery injects its own spans again (prompts.Wrap). A
// text block that held nothing but injected spans is dropped.
func composerWords(log dlog.Logger, said *conversationv1.UserSaid) *conversationv1.UserSaid {
	strip := prompts.SentinelStripper(log)
	words := replyquote.Words(said)
	blocks := make([]*conversationv1.UserContentBlock, 0, len(words.GetContent().GetBlocks()))
	for _, block := range words.GetContent().GetBlocks() {
		text := block.GetText()
		if text == nil {
			blocks = append(blocks, block)
			continue
		}
		stripped := strip(text.GetText())
		if stripped == "" {
			continue
		}
		block = proto.Clone(block).(*conversationv1.UserContentBlock)
		block.GetText().Text = stripped
		blocks = append(blocks, block)
	}
	return &conversationv1.UserSaid{Content: &conversationv1.UserContent{Blocks: blocks}}
}

// composerText is the text of SAID's words as the composer would hold them
// again (composerWords): how a rollback's choices and its confirmation name a
// prompt, so they name it as the person typed it.
func composerText(log dlog.Logger, said *conversationv1.UserSaid) string {
	return saidText(composerWords(log, said))
}

// excerptOf is the prompt's opening words, for the confirmation to name it.
func excerptOf(log dlog.Logger, said *conversationv1.UserSaid) string {
	words := strings.Join(strings.Fields(composerText(log, said)), " ")
	if utf8.RuneCountInString(words) <= rollbackExcerptRunes {
		return words
	}
	return string([]rune(words)[:rollbackExcerptRunes]) + "…"
}
