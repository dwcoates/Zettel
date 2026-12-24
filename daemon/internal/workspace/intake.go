package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"

	conversationv1 "zettel/proto/conversation/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lifecycleconfig"
	"zettel/daemon/internal/wsm"
)

// opIntake is the operation an intake workspace's creation is recorded under,
// and opIntakeRetire the one its retirement is.
const (
	opIntake       = "daemon.workspace.intake"
	opIntakeRetire = "daemon.workspace.intake_retire"
)

// BriefQuestionIntake is the brief a feed card's `?` question hands its
// intake workspace (prompts/question-intake.md).
const BriefQuestionIntake = "question-intake"

// IntakeSpec is one EPHEMERAL INTAKE WORKSPACE to create: a backlogged workspace
// with a fresh context whose single job is to work out what a request is and
// hand it on, by answering the workspace that asked or by creating the
// workspace that does the work. It does none of that work itself.
//
// ONE HELPER SERVES EVERY INTAKE (a card's `?` question, a Slack emoji ack),
// so what an intake workspace guarantees is stated once:
//
//   - it is created with its brief as its initial prompt, or not at all: a
//     brief that will not compose creates nothing, and a create that fails
//     after its worktree was made undoes itself (Create);
//   - it is recorded as an intake workspace and backlogged before its session
//     exists (wsm.MarkIntake), so no turn of it ever ends unmarked;
//   - the daemon retires it when a turn of it ends (retireIntake), whatever
//     its agent did or did not do.
type IntakeSpec struct {
	// RepoDir is the repository the intake workspace is cut from, which is
	// the one it explores.
	RepoDir string
	// Name is the workspace's name, the caller's: unique per request, so two
	// intakes never contend for one branch.
	Name string
	// Model is the model its session starts under.
	Model string
	// Brief names the prompt file it is handed (prompts/<Brief>.md), and
	// Values fills that brief's placeholders.
	Brief  string
	Values map[string]string
	// Card is the feed card the intake is made for, nil for none (a Slack
	// emoji ack's). It is recorded in the insert's own transaction, so the
	// card's next question always finds this intake (AskAboutCard).
	Card *wsm.IntakeCard
	// Request is the service request the intake is made for (a Watcher's
	// fired reaction, a card's question), nil for none. It is recorded in the
	// insert's own transaction, so a repeated request finds this intake.
	Request *wsm.ServiceRequest
}

// CreateIntake implements Verbs. ONE REQUEST HAS ONE INTAKE, HOWEVER OFTEN IT IS
// MADE: under SPEC's Request, the intake an earlier try made is answered, once
// it is certain to have its brief (intakeMadeFor), rather than a second one made.
// The look holds the create gate as the create does, since what it finds half
// made it undoes: a daemon standing down waits for it, and starts none.
func (v *verbs) CreateIntake(ctx context.Context, spec IntakeSpec) (wsm.Workspace, error) {
	if spec.Request == nil {
		return v.createIntake(ctx, spec)
	}
	ctx, release, err := v.holdCreateGate(ctx, spec.RepoDir)
	if err != nil {
		return wsm.Workspace{}, fmt.Errorf("create the intake workspace %q: %w", spec.Name, err)
	}
	defer release()
	defer v.intakeRequests.Lock(*spec.Request)()
	made, found, err := v.intakeMadeFor(ctx, v.deps.Log.Global().With(dlog.Context{"name": spec.Name}), *spec.Request)
	if err != nil {
		return wsm.Workspace{}, fmt.Errorf("create the intake workspace %q: %w", spec.Name, err)
	}
	if found {
		return made, nil
	}
	return v.createIntake(ctx, spec)
}

// createIntake makes SPEC's intake workspace. A caller with a Request holds the
// lock its tries run under and has looked for an earlier try's (intakeMadeFor).
// The brief's failures are recorded by composeBrief under opIntake, and the
// create's by Create.
func (v *verbs) createIntake(ctx context.Context, spec IntakeSpec) (wsm.Workspace, error) {
	log := v.deps.Log.Global().With(dlog.Context{
		"repo_dir": spec.RepoDir, "name": spec.Name, "model": spec.Model, "brief": spec.Brief,
	})
	prompt, err := v.composeBrief(ctx, log, opIntake, spec.Brief, spec.Values)
	if err != nil {
		return wsm.Workspace{}, fmt.Errorf("create the intake workspace %q: %w", spec.Name, err)
	}
	// AN INTAKE WORKSPACE IS NO EMOJI-ACK WORKSPACE, even one made for an
	// ack: the kind belongs to the workspace that does the work.
	create := NewCreateSpec(lifecycleconfig.OriginatorUserOrWorkspace)
	create.RepoDir, create.InitialPrompt, create.Name, create.Model = spec.RepoDir, prompt, spec.Name, spec.Model
	create.Intake, create.IntakeCard, create.Request = true, spec.Card, spec.Request
	created, err := v.Create(ctx, create)
	if err != nil {
		return wsm.Workspace{}, fmt.Errorf("create the intake workspace %q: %w", spec.Name, err)
	}
	log.Info(opIntake, "created an intake workspace and handed it its brief", dlog.Context{
		dlog.KeyWorkspaceID: string(created.ID), "dir": created.Dir,
	})
	return created, nil
}

// CardQuestionSend sends a card's question, as an agent-sent prompt from its
// asker, to TO, the workspace already addressing the card. A refusal is
// answered as REFUSED, and anything that kept the prompt from being judged as
// an error.
type CardQuestionSend func(ctx context.Context, to wsm.Workspace) (refused *zettelv1.SubmitPromptError, err error)

// CardQuestionAnswer is where AskAboutCard handed a card's question.
type CardQuestionAnswer struct {
	// Recipient is the workspace handed the question: the one already
	// addressing the card, or the intake workspace created for it.
	Recipient wsm.Workspace
	// Refused is the recipient's refusal of the question, nil when it took it.
	// Only a workspace already addressing the card can refuse it.
	Refused *zettelv1.SubmitPromptError
}

// AskAboutCard implements Verbs: QUESTION, a feed card's `?` question quoted
// with the person's words, goes from the card's asker to the workspace
// already addressing that card, so every question about one card reaches one
// workspace:
//
//   - the newest open workspace an intake made for the card created, which
//     is doing the work the card's first question asked for;
//   - else the card's intake workspace still open, still taking a question in;
//   - else an intake workspace created for it in the repository Zettel's
//     own checkout is in, recorded with the card. The intake acknowledges the
//     asker, then answers it or creates the workspace that makes the change
//     asked for (prompts/question-intake.md).
//
// A QUESTION SENT TO AN OPEN INTAKE NEVER MEETS ITS RETIREMENT: the lookup
// and the send run under intakeHandoffs, which retireIntake holds from its
// quiet check through its close, so the intake either takes the question
// before it is judged quiet, and is kept for it, or is already closed and is
// no addressee.
//
// ONE SEND REACHES ONE WORKSPACE, HOWEVER OFTEN IT IS TRIED. KEY is the send's
// idempotency key, and the workspace the send was handed to is recorded under
// it (service_requests) before anything is handed over: an intake in the
// transaction that inserts it, an addressee before the question is sent to it.
// So a try made after the first one died, in this daemon or in the one the
// asker moved to, finds that workspace rather than looking for another. The
// record is read BEFORE the card's addressees are: the intake the first try
// made is one of them, and holds the question already.
//
// ONE CARD'S QUESTIONS RUN ONE AFTER ANOTHER (intakeCards), and an open intake
// is settled before a question is handed to it (settleOpenIntake). So a
// question never reaches an intake that a retry of the question it was made for
// would undo.
func (v *verbs) AskAboutCard(ctx context.Context, card wsm.IntakeCard, key, question string, send CardQuestionSend) (CardQuestionAnswer, error) {
	record, log, err := v.owned(ctx, "SubmitPrompt", card.Asker)
	if err != nil {
		return CardQuestionAnswer{}, err
	}
	log = log.With(dlog.Context{"row": card.Row, "idempotency_key": key})
	request := cardQuestionRequest(card.Asker, key)
	intake := wsm.ServiceRequest{Service: wsm.ServiceCardIntake, ID: request}
	defer v.intakeCards.Lock(card)()
	made, found, err := v.intakeMadeFor(ctx, log, intake)
	if err != nil {
		return CardQuestionAnswer{}, fmt.Errorf("ask about a card of %s: %w", card.Asker, err)
	}
	if found {
		return CardQuestionAnswer{Recipient: made}, nil
	}
	if err := v.settleOpenIntake(ctx, log, card); err != nil {
		return CardQuestionAnswer{}, fmt.Errorf("ask about a card of %s: %w", card.Asker, err)
	}
	answer, handed, err := v.handToAddressee(ctx, log, card, key, request, send)
	if err != nil || handed {
		return answer, err
	}
	home, err := v.deps.Git.MainWorktree(ctx, v.deps.CheckoutRoot)
	if err != nil {
		log.Error(opIntake, "git could not name the main worktree of Zettel's own checkout, where a question's intake workspace is cut", dlog.WithCause(dlog.Context{"checkout": v.deps.CheckoutRoot}, err))
		return CardQuestionAnswer{}, fmt.Errorf("ask about a card of %s: %w", card.Asker, err)
	}
	created, err := v.createIntake(ctx, IntakeSpec{
		RepoDir: home,
		// THE INSTANT NAMES IT: one workspace's questions are taken one at a
		// time, so no two of its intakes share an instant.
		Name:  "question-intake-" + strconv.FormatInt(v.now().UnixNano(), 36),
		Model: DefaultLaunchModel,
		Brief: BriefQuestionIntake,
		Values: map[string]string{
			"asker":    record.Name,
			"question": question,
		},
		Card:    &card,
		Request: &intake,
	})
	if err != nil {
		return CardQuestionAnswer{}, err
	}
	return CardQuestionAnswer{Recipient: created}, nil
}

// CardQuestionBegun implements Verbs: whether a try of the question ASKER sent
// under KEY recorded the workspace it was handed to, which AskAboutCard does
// before it hands anything over. A send with such a record is a question, and
// is never delivered to its asker as an ordinary prompt.
func (v *verbs) CardQuestionBegun(ctx context.Context, asker ids.WorkspaceID, key string) (bool, error) {
	request := cardQuestionRequest(asker, key)
	for _, service := range []string{wsm.ServiceCardIntake, wsm.ServiceCardQuestion} {
		_, found, err := v.deps.DB.ServiceRequestWorkspace(ctx, service, request)
		if err != nil {
			v.deps.Log.Global().Error(opIntake, "could not read whether a held prompt was a question already being handed over", dlog.WithCause(dlog.Context{
				"workspace": string(asker), "idempotency_key": key, "service": service,
			}, err))
			return false, fmt.Errorf("read whether the prompt of %s sent under %q was a question: %w", asker, key, err)
		}
		if found {
			return true, nil
		}
	}
	return false, nil
}

// cardQuestionRequest names, in service_requests, the question ASKER sent
// under KEY: a key is unique only in the workspace it was sent in.
func cardQuestionRequest(asker ids.WorkspaceID, key string) string {
	return string(asker) + ":" + key
}

// CardQuestionKey is the idempotency key a card's question sent under KEY is
// submitted to its addressee with (CardQuestionSend).
func CardQuestionKey(key string) string { return key + ":card-question" }

// initialPromptKey is the idempotency key the first prompt of a workspace made
// for REQ is submitted to it under.
func initialPromptKey(req wsm.ServiceRequest) string {
	return "initial:" + req.Service + ":" + req.ID
}

// submitRequestedPrompt submits SAID, the first prompt of RECORD, a workspace
// made for the service request REQ, under that request's claim, so a request
// tried again after this process died can tell whether its workspace was ever
// handed the prompt (intakeMadeFor). THE TURN IS NOT RECORDED HERE, as an
// ordinary create records it: the queue records it as it delivers it, so a
// turn row proves the queue had the prompt.
func (v *verbs) submitRequestedPrompt(ctx context.Context, log dlog.Logger, record wsm.Workspace, req wsm.ServiceRequest, said *conversationv1.UserSaid) error {
	key := initialPromptKey(req)
	fields := dlog.Context{"idempotency_key": key}
	claim, err := v.deps.DB.ClaimIdempotencyKey(ctx, record.ID, key, wsm.NewTurnID())
	if err != nil {
		log.Error(opCreate, "could not claim the initial prompt of a workspace made for a request", dlog.WithCause(fields, err))
		return fmt.Errorf("create %q: claim the initial prompt: %w", record.Name, err)
	}
	return v.submitClaimedPrompt(ctx, log, record, key, claim.Turn, said)
}

// submitClaimedPrompt submits SAID to RECORD as TURN, which KEY is claimed
// for, and records the claim accepted once the queue took it. The record
// outlives CTX: the queue already has the prompt.
func (v *verbs) submitClaimedPrompt(ctx context.Context, log dlog.Logger, record wsm.Workspace, key string, turn ids.TurnID, said *conversationv1.UserSaid) error {
	fields := dlog.Context{"idempotency_key": key, "turn": string(turn)}
	disposition, err := v.deps.Queue.Submit(ctx, promptSubmission(record.ID, turn, said))
	if err != nil {
		log.Error(opCreate, "the initial prompt was not accepted", dlog.WithCause(fields, err))
		return fmt.Errorf("create %q: submit the initial prompt: %w", record.Name, err)
	}
	if err := v.deps.DB.AcceptIdempotencyKey(context.WithoutCancel(ctx), record.ID, key, turn); err != nil {
		log.Error(opCreate, "the queue accepted the initial prompt but its claim could not be recorded accepted", dlog.WithCause(fields, err))
		return fmt.Errorf("create %q: record the initial prompt accepted: %w", record.Name, err)
	}
	log.Debug(opCreate, "submitted the initial prompt under its request's claim", dlog.Context{
		"turn": string(turn), "delivered": disposition.Delivered, "refused_arm": disposition.RefusedArm,
	})
	return nil
}

// cardAddressees reads the workspaces addressing CARD's questions.
func (v *verbs) cardAddressees(ctx context.Context, log dlog.Logger, card wsm.IntakeCard) (wsm.CardAddressees, error) {
	addressees, err := v.deps.DB.CardAddressees(ctx, card)
	if err != nil {
		log.Error(opIntake, "could not read which workspace already addresses the card's questions", dlog.WithCause(nil, err))
		return wsm.CardAddressees{}, fmt.Errorf("read its addressees: %w", err)
	}
	return addressees, nil
}

// settleOpenIntake makes certain that the open intake CARD's next question would
// be handed to has the question it was made for, undoing one that was never
// handed it (intakeMadeFor), until the intake left is certain or none is left.
// The caller holds intakeCards for CARD, so no new one appears meanwhile. A card
// whose work a workspace is already doing hands no question to its intake.
func (v *verbs) settleOpenIntake(ctx context.Context, log dlog.Logger, card wsm.IntakeCard) error {
	for {
		addressees, err := v.cardAddressees(ctx, log, card)
		if err != nil {
			return err
		}
		open := addressees.OpenIntake
		if addressees.Work != nil || open == nil {
			return nil
		}
		req, found, err := v.deps.DB.ServiceRequestOf(ctx, wsm.ServiceCardIntake, *open)
		if err != nil {
			log.Error(opIntake, "could not read which question the card's open intake workspace was made for", dlog.WithCause(dlog.Context{"intake": string(*open)}, err))
			return fmt.Errorf("read what its intake %s was made for: %w", *open, err)
		}
		if !found {
			// AN INTAKE FROM BEFORE QUESTIONS WERE RECORDED: no retry can undo it.
			return nil
		}
		_, standing, err := v.intakeMadeFor(ctx, log, req)
		if err != nil || standing {
			return err
		}
	}
}

// intakeMadeFor answers the intake workspace an earlier try of REQ made, handed
// its first prompt, and false when there is none. The caller holds the lock
// everything that makes an intake for REQ runs under (its card's in
// intakeCards, or its own in intakeRequests), so an intake it finds half made is
// one whose maker is gone, never one still being made.
//
// A PROCESS CAN DIE BETWEEN THE INTAKE'S INSERT AND ITS FIRST PROMPT. The
// claim on that prompt says how far it came:
//
//   - accepted: the intake has the prompt, and so has one that has finished;
//   - claimed with its turn recorded: the queue was delivering it, so it is
//     submitted again under the same turn, which the shim starts once;
//   - never claimed, with a turn recorded: a daemon from before the claims made
//     it, which recorded the first prompt's turn as it submitted it, so the
//     intake has the prompt;
//   - never offered to the queue: the create is undone as any failed create
//     is, and the caller makes the intake again. The undo takes the request's
//     row with it, so two intakes never stand for one request. An intake
//     already finished here is an undo that stopped part way, never one that
//     took its prompt, so its purge is what is left to do.
func (v *verbs) intakeMadeFor(ctx context.Context, log dlog.Logger, req wsm.ServiceRequest) (wsm.Workspace, bool, error) {
	none := wsm.Workspace{}
	log = log.With(dlog.Context{"service": req.Service, "request": req.ID})
	made, found, err := v.deps.DB.ServiceRequestWorkspace(ctx, req.Service, req.ID)
	if err != nil {
		log.Error(opIntake, "could not read whether an earlier try of the request made an intake workspace", dlog.WithCause(nil, err))
		return none, false, fmt.Errorf("read the request's intake: %w", err)
	}
	if !found {
		return none, false, nil
	}
	fields := dlog.Context{"intake": string(made)}
	record, err := v.deps.DB.Workspace(ctx, made)
	if err != nil {
		log.Error(opIntake, "could not read the intake workspace an earlier try of the request made", dlog.WithCause(fields, err))
		return none, false, fmt.Errorf("read the request's intake %s: %w", made, err)
	}
	key := initialPromptKey(req)
	unclaimed, err := v.promptedUnclaimed(ctx, log, made, key)
	if err != nil {
		return none, false, err
	}
	if unclaimed {
		log.Info(opIntake, "a daemon from before first prompts were claimed made the request's intake workspace and handed it its prompt; nothing is made again", fields)
		return record, true, nil
	}
	claim, err := v.deps.DB.ClaimIdempotencyKey(ctx, made, key, wsm.NewTurnID())
	if err != nil {
		log.Error(opIntake, "could not read whether the request's intake workspace was handed its first prompt", dlog.WithCause(fields, err))
		return none, false, fmt.Errorf("claim the first prompt of the request's intake %s: %w", made, err)
	}
	if claim.Standing == wsm.ClaimAccepted {
		log.Info(opIntake, "an earlier try of the request made its intake workspace, which has its first prompt; nothing is made again", fields)
		return record, true, nil
	}
	if claim.Standing == wsm.ClaimRedriven {
		turn, err := v.deps.DB.Turn(ctx, made, claim.Turn)
		if err == nil && record.Finished {
			log.Info(opIntake, "the request's intake workspace was handed its first prompt and has finished; it is not handed it again", fields)
			return record, true, nil
		}
		if err == nil {
			if err := v.submitClaimedPrompt(ctx, log, record, key, turn.ID, SaidText(turn.Text)); err != nil {
				return none, false, err
			}
			log.Info(opIntake, "the request's intake workspace was handed its first prompt again under the same turn, after an earlier try ended before that was recorded", fields)
			return record, true, nil
		}
		if !errors.Is(err, wsm.ErrNotFound) {
			log.Error(opIntake, "could not read the first turn of the request's intake workspace", dlog.WithCause(fields, err))
			return none, false, fmt.Errorf("read the first turn of the request's intake %s: %w", made, err)
		}
	}
	undo := v.undoCreation
	if record.Finished {
		undo = v.purge
	}
	if err := undo(ctx, log, record); err != nil {
		log.Error(opIntake, "could not undo an intake workspace that was never handed its first prompt; none is made in its place", dlog.WithCause(fields, err))
		return none, false, fmt.Errorf("undo the request's intake %s: %w", made, err)
	}
	log.Info(opIntake, "undid an intake workspace an earlier try made and never handed its first prompt", fields)
	return none, false, nil
}

// promptedUnclaimed reports whether the intake MADE has taken a turn while KEY,
// its first prompt's, was never claimed.
func (v *verbs) promptedUnclaimed(ctx context.Context, log dlog.Logger, made ids.WorkspaceID, key string) (bool, error) {
	fields := dlog.Context{"intake": string(made)}
	claimed, err := v.deps.DB.SubmissionClaimed(ctx, made, key)
	if err != nil {
		log.Error(opIntake, "could not read whether the request's intake workspace had its first prompt claimed", dlog.WithCause(fields, err))
		return false, fmt.Errorf("read the first prompt's claim of the request's intake %s: %w", made, err)
	}
	if claimed {
		return false, nil
	}
	turned, err := v.deps.DB.HasTurns(ctx, made)
	if err != nil {
		log.Error(opIntake, "could not read whether the request's intake workspace has taken a turn", dlog.WithCause(fields, err))
		return false, fmt.Errorf("read whether the request's intake %s has taken a turn: %w", made, err)
	}
	return turned, nil
}

// sentAddressee answers the workspace an earlier try of the question REQUEST
// names was sent to, with whether that workspace accepted it, and nil when
// there is none to go back to: no earlier try was sent, or the workspace has
// closed without accepting it.
func (v *verbs) sentAddressee(ctx context.Context, log dlog.Logger, key, request string) (to *ids.WorkspaceID, accepted bool, err error) {
	sent, found, err := v.deps.DB.ServiceRequestWorkspace(ctx, wsm.ServiceCardQuestion, request)
	if err != nil {
		log.Error(opIntake, "could not read which workspace an earlier try of the question was sent to", dlog.WithCause(nil, err))
		return nil, false, fmt.Errorf("read the question's addressee: %w", err)
	}
	if !found {
		return nil, false, nil
	}
	fields := dlog.Context{"recipient": string(sent)}
	accepted, err = v.deps.DB.SubmissionAccepted(ctx, sent, CardQuestionKey(key))
	if err != nil {
		log.Error(opIntake, "could not read whether the question's addressee accepted it", dlog.WithCause(fields, err))
		return nil, false, fmt.Errorf("read whether %s accepted the question: %w", sent, err)
	}
	if accepted {
		return &sent, true, nil
	}
	record, err := v.deps.DB.Workspace(ctx, sent)
	if err != nil {
		log.Error(opIntake, "could not read the workspace an earlier try of the question was sent to", dlog.WithCause(fields, err))
		return nil, false, fmt.Errorf("read the question's addressee %s: %w", sent, err)
	}
	if record.Finished {
		log.Info(opIntake, "the workspace the question was sent to finished without accepting it; the question goes to another", fields)
		return nil, false, nil
	}
	return &sent, false, nil
}

// handToAddressee sends CARD's question through SEND to the workspace an
// earlier try of it was sent to (sentAddressee), else to the one already
// addressing the card, answering false when there is neither. It holds
// intakeHandoffs throughout (AskAboutCard).
func (v *verbs) handToAddressee(ctx context.Context, log dlog.Logger, card wsm.IntakeCard, key, request string, send CardQuestionSend) (CardQuestionAnswer, bool, error) {
	v.intakeHandoffs.Lock()
	defer v.intakeHandoffs.Unlock()
	sent, accepted, err := v.sentAddressee(ctx, log, key, request)
	if err != nil {
		return CardQuestionAnswer{}, false, fmt.Errorf("ask about a card of %s: %w", card.Asker, err)
	}
	addressees, err := v.cardAddressees(ctx, log, card)
	if err != nil {
		return CardQuestionAnswer{}, false, fmt.Errorf("ask about a card of %s: %w", card.Asker, err)
	}
	to, by := sent, "earlier_try"
	if to == nil {
		to, by = addressees.Work, "work"
	}
	if to == nil {
		to, by = addressees.OpenIntake, "intake"
	}
	if to == nil {
		log.Debug(opIntake, "no workspace addresses the card's questions yet; an intake workspace is created for this one", nil)
		return CardQuestionAnswer{}, false, nil
	}
	recipient, err := v.deps.DB.Workspace(ctx, *to)
	if err != nil {
		log.Error(opIntake, "could not read the workspace already addressing the card's questions", dlog.WithCause(dlog.Context{"recipient": string(*to), "addressee": by}, err))
		return CardQuestionAnswer{}, false, fmt.Errorf("ask about a card of %s: read %s: %w", card.Asker, *to, err)
	}
	fields := dlog.Context{"recipient": string(recipient.ID), "recipient_name": recipient.Name, "addressee": by}
	if accepted {
		log.Info(opIntake, "the workspace an earlier try of the question was sent to has accepted it; it is not sent again", fields)
		return CardQuestionAnswer{Recipient: recipient}, true, nil
	}
	if err := v.deps.DB.PutServiceRequest(ctx, wsm.ServiceCardQuestion, request, recipient.ID); err != nil {
		log.Error(opIntake, "could not record which workspace the card's question is sent to; it was not sent", dlog.WithCause(fields, err))
		return CardQuestionAnswer{}, false, fmt.Errorf("ask about a card of %s: record its addressee %q: %w", card.Asker, recipient.Name, err)
	}
	refused, err := send(ctx, recipient)
	if err != nil {
		log.Error(opIntake, "could not send the card's question to the workspace already addressing it", dlog.WithCause(fields, err))
		return CardQuestionAnswer{}, false, fmt.Errorf("ask about a card of %s: send to %q: %w", card.Asker, recipient.Name, err)
	}
	if refused != nil {
		fields["refusal"] = fmt.Sprintf("%T", refused.GetReason())
		log.Info(opIntake, "the workspace already addressing the card refused its question", fields)
	} else {
		log.Info(opIntake, "sent the card's question to the workspace already addressing it, creating no intake", fields)
	}
	return CardQuestionAnswer{Recipient: recipient, Refused: refused}, true, nil
}

// retireIntake retires the intake workspace WS at the end of a turn of it:
// its session stopped, its worktree and branch destroyed, the workspace
// closed by the daemon. Its record stays, so its feed can still be read.
//
// IT RUNS AT EVERY TURN END OF AN INTAKE WORKSPACE (RetireIntakeAtTurnEnd), so a
// retirement something blocks (work still running in the background, a held
// prompt) is tried again when the turn that work wakes has ended, and one a
// git failure cut short is finished by the next.
func (v *verbs) retireIntake(ctx context.Context, ws ids.WorkspaceID) error {
	record, log, err := v.owned(ctx, opIntakeRetire, ws)
	if err != nil {
		return err
	}
	fields := dlog.Context{"dir": record.Dir, "branch": record.Branch}
	if _, err := os.Stat(record.Dir); errors.Is(err, fs.ErrNotExist) {
		log.Debug(opIntakeRetire, "the intake workspace's worktree is already gone; it was retired before", fields)
		return nil
	} else if err != nil {
		log.Error(opIntakeRetire, "could not read the intake workspace's worktree; it is kept", dlog.WithCause(fields, err))
		return fmt.Errorf("retire the intake workspace %q: stat %s: %w", ws, record.Dir, err)
	}
	closed, err := v.closeQuietIntake(ctx, log, ws, fields)
	if err != nil || !closed {
		return err
	}
	v.republishRegistry(ctx, log, opIntakeRetire)
	if _, err := v.endSession(ctx, log, ws, "intake retirement"); err != nil {
		log.Error(opIntakeRetire, "could not stop the intake workspace's session; it is finished and its worktree is kept", dlog.WithCause(fields, err))
		return fmt.Errorf("retire the intake workspace %q: %w", ws, err)
	}
	if err := v.destroyStorage(ctx, log, opIntakeRetire, record); err != nil {
		log.Error(opIntakeRetire, "could not destroy the intake workspace's worktree and branch; it is finished and they are kept", dlog.WithCause(fields, err))
		return fmt.Errorf("retire the intake workspace %q: %w", ws, err)
	}
	log.Info(opIntakeRetire, "retired the intake workspace: its session stopped, its worktree and branch destroyed", fields)
	return nil
}

// closeQuietIntake records the intake workspace WS closed when it is quiet,
// answering whether it did; one still busy is kept, to be retired at a later
// turn's end.
//
// THE QUIET CHECK AND THE CLOSE ARE ONE STEP to a card's next question
// (AskAboutCard), under intakeHandoffs: a question handed in between would be
// lost with the session.
func (v *verbs) closeQuietIntake(ctx context.Context, log dlog.Logger, ws ids.WorkspaceID, fields dlog.Context) (bool, error) {
	v.intakeHandoffs.Lock()
	defer v.intakeHandoffs.Unlock()
	blocked, err := v.closeBlocker(ctx, ws)
	if err != nil {
		log.Error(opIntakeRetire, "could not judge whether the intake workspace is quiet; it is kept", dlog.WithCause(fields, err))
		return false, fmt.Errorf("retire the intake workspace %q: %w", ws, err)
	}
	// A HELD CARD QUESTION IS THE INTAKE'S OWN WORK still to run: retirement is
	// the daemon's housekeeping, not anybody closing the workspace, and it
	// destroys the storage, so it waits for the question.
	held, err := v.deps.DB.HeldPrompts(ctx, ws)
	if err != nil {
		log.Error(opIntakeRetire, "could not read the intake workspace's held prompts; it is kept", dlog.WithCause(fields, err))
		return false, fmt.Errorf("retire the intake workspace %q: %w", ws, err)
	}
	if len(held) > 0 {
		fields["held_prompts"] = len(held)
		log.Info(opIntakeRetire, "the intake workspace still holds a question to run; it is retired at a later turn's end", fields)
		return false, nil
	}
	if blocked != nil {
		fields["blocked"] = blocked.Reason
		log.Info(opIntakeRetire, "the intake workspace's turn ended with something still standing; it is retired at a later turn's end", fields)
		return false, nil
	}
	// THE FINISH IS RECORDED BEFORE THE SESSION DIES: a finished workspace's
	// session is never brought back. An intake workspace's work is the routing
	// it delivered.
	if err := v.deps.DB.MarkFinished(ctx, ws, wsm.Finish{At: v.now(), By: wsm.FinishByDaemon, Outcome: wsm.OutcomeDelivered}); err != nil {
		log.Error(opIntakeRetire, "could not record the intake workspace's finish; it is kept", dlog.WithCause(fields, err))
		return false, fmt.Errorf("retire the intake workspace %q: record finished: %w", ws, err)
	}
	return true, nil
}
