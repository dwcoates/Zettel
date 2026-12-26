package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"time"

	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/workspacestate"
	conversationv1 "zettel/proto/conversation/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/creategate"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lifecycleconfig"
	"zettel/logging/clock"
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
	Card *workspacestate.IntakeCard
	// Request is the service request the intake is made for (a Watcher's
	// fired reaction, a card's question), nil for none. It is recorded in the
	// insert's own transaction, so a repeated request finds this intake.
	Request *linkstate.ServiceRequest
}

// CreateIntake implements Verbs. ONE REQUEST HAS ONE INTAKE, HOWEVER OFTEN IT IS
// MADE: under SPEC's Request, the intake an earlier try made is answered, once
// it is certain to have its brief (intakeMadeFor), rather than a second one made.
// The look holds the create gate as the create does, since what it finds half
// made it undoes: a daemon standing down waits for it, and starts none.
func (v *verbs) CreateIntake(ctx context.Context, spec IntakeSpec) (workspacestate.Workspace, error) {
	if spec.Request == nil {
		return v.createIntake(ctx, spec)
	}
	ctx, release, err := v.holdCreateGate(ctx, spec.RepoDir)
	if err != nil {
		return workspacestate.Workspace{}, fmt.Errorf("create the intake workspace %q: %w", spec.Name, err)
	}
	defer release()
	defer v.intakeRequests.Lock(*spec.Request)()
	made, found, err := v.intakeMadeFor(ctx, v.deps.Log.Global().With(dlog.Context{"name": spec.Name}), *spec.Request)
	if err != nil {
		return workspacestate.Workspace{}, fmt.Errorf("create the intake workspace %q: %w", spec.Name, err)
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
func (v *verbs) createIntake(ctx context.Context, spec IntakeSpec) (workspacestate.Workspace, error) {
	log := v.deps.Log.Global().With(dlog.Context{
		"repo_dir": spec.RepoDir, "name": spec.Name, "model": spec.Model, "brief": spec.Brief,
	})
	prompt, err := v.composeBrief(ctx, log, opIntake, spec.Brief, spec.Values)
	if err != nil {
		return workspacestate.Workspace{}, fmt.Errorf("create the intake workspace %q: %w", spec.Name, err)
	}
	// AN INTAKE WORKSPACE IS NO EMOJI-ACK WORKSPACE, even one made for an
	// ack: the kind belongs to the workspace that does the work.
	create := NewCreateSpec(lifecycleconfig.OriginatorUserOrWorkspace)
	create.RepoDir, create.InitialPrompt, create.Name, create.Model = spec.RepoDir, prompt, spec.Name, spec.Model
	create.Intake, create.IntakeCard, create.Request = true, spec.Card, spec.Request
	created, err := v.Create(ctx, create)
	if err != nil {
		return workspacestate.Workspace{}, fmt.Errorf("create the intake workspace %q: %w", spec.Name, err)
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
type CardQuestionSend func(ctx context.Context, to workspacestate.Workspace) (refused *zettelv1.SubmitPromptError, err error)

// CardQuestionAnswer is where AskAboutCard handed a card's question.
type CardQuestionAnswer struct {
	// Recipient is the workspace handed the question: the one already
	// addressing the card, or the intake workspace created for it.
	Recipient workspacestate.Workspace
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
//
// ONLY MAKING OR UNDOING A WORKSPACE WAITS FOR THE CREATE GATE. The gate can
// stay shut for a whole handover, and a question for a workspace already
// addressing the card has no reason to wait one out. So the question is handed
// over under a ticket when the gate is open, and without one when it is shut. A
// try without a ticket that comes to need one stops there, gives the card up,
// waits for the gate and starts from the beginning, since anything it read may
// have changed meanwhile.
func (v *verbs) AskAboutCard(ctx context.Context, card workspacestate.IntakeCard, key, question string, send CardQuestionSend) (CardQuestionAnswer, error) {
	record, log, err := v.owned(ctx, "SubmitPrompt", card.Asker)
	if err != nil {
		return CardQuestionAnswer{}, err
	}
	log = log.With(dlog.Context{"row": card.Row, "idempotency_key": key})
	q := cardQuestion{card: card, key: key, request: cardQuestionRequest(card.Asker, key), askerName: record.Name, text: question, send: send}
	ticket, release, shut := v.deps.Creates.Admit(ctx)
	if shut != nil {
		answer, err := v.tryCardQuestion(ctx, log, q)
		if !errors.Is(err, errNeedsCreateGate) {
			return answer, err
		}
		log.Info(opIntake, "handing the card's question over makes or undoes a workspace, and the daemon is standing down; it waits until creates are admitted again", dlog.WithCause(nil, shut))
		ticket, release, err = v.holdCreateGate(ctx, v.deps.CheckoutRoot)
		if err != nil {
			return CardQuestionAnswer{}, fmt.Errorf("ask about a card of %s: %w", card.Asker, err)
		}
	}
	defer release()
	if shut != nil {
		// THE ASKER MAY HAVE MOVED to the daemon that was taking over, which has
		// the question then: an intake it is making would read here as one never
		// handed its question, and be undone under it.
		if _, _, err := v.owned(ctx, "SubmitPrompt", card.Asker); err != nil {
			return CardQuestionAnswer{}, err
		}
	}
	return v.tryCardQuestion(ticket, log, q)
}

// cardQuestion is one question about a card, on its way to its recipient.
type cardQuestion struct {
	card workspacestate.IntakeCard
	// key is the send's idempotency key, and request the question's name in
	// service_requests (cardQuestionRequest).
	key, request string
	askerName    string
	text         string
	send         CardQuestionSend
}

// errNeedsCreateGate is a step that makes or undoes a workspace, reached by a
// try that holds no create-gate ticket. Nothing of the step was begun.
var errNeedsCreateGate = errors.New("workspace: the question's hand-off needs a create-gate ticket")

// DefaultCardQuestionBound bounds one try at handing a card's question over,
// whose long case is creating an intake workspace. MEASURED from the daemon's
// records of 113 creates, 2026-12-21 to 2026-12-24, from the worktree step's
// start to the created workspace: median 10.7s, p90 45.6s, slowest 99.1s, on an
// ordinary host. On a busy one the worktree step alone is healthy for as long as
// five minutes (DefaultWorktreeBound, 2026-12-23), so the slowest healthy create
// is taken as five and a half. Twelve minutes is a little over twice that, and
// past the worktree step's own bound, which therefore names a step that hangs. A
// second question about one card waits out the first's create inside its own
// bound and then only sends, so its slowest healthy case is the same create's.
// Waiting for the create gate is no part of a try, so no part of what this
// bounds: how long a stand-down lasts says nothing about the hand-off.
const DefaultCardQuestionBound = 12 * time.Minute

// tryCardQuestion is handCardQuestion under its bound, whose overrun is
// recorded here. The overrun's error is no context's end: a caller still
// waiting reads one as its own leaving.
func (v *verbs) tryCardQuestion(ctx context.Context, log dlog.Logger, q cardQuestion) (CardQuestionAnswer, error) {
	bounded, cancel := clock.System{}.WithTimeout(ctx, v.cardQuestionBound)
	defer cancel()
	answer, err := v.handCardQuestion(bounded, log, q)
	if err != nil && ctx.Err() == nil && errors.Is(bounded.Err(), context.DeadlineExceeded) {
		log.Error(opIntake, "handing the card's question over ran past its bound; it was stopped", dlog.WithCause(dlog.Context{
			"bound_ms": v.cardQuestionBound.Milliseconds(),
		}, err))
		return answer, fmt.Errorf("ask about a card of %s: stopped after %s: %v", q.card.Asker, v.cardQuestionBound, err)
	}
	return answer, err
}

// handCardQuestion hands Q over once (AskAboutCard), answering
// errNeedsCreateGate when that takes a ticket CTX does not hold.
func (v *verbs) handCardQuestion(ctx context.Context, log dlog.Logger, q cardQuestion) (CardQuestionAnswer, error) {
	intake := linkstate.ServiceRequest{Service: linkstate.ServiceCardIntake, ID: q.request}
	defer v.intakeCards.Lock(q.card)()
	made, found, err := v.intakeMadeFor(ctx, log, intake)
	if err != nil {
		return CardQuestionAnswer{}, fmt.Errorf("ask about a card of %s: %w", q.card.Asker, err)
	}
	if found {
		return CardQuestionAnswer{Recipient: made}, nil
	}
	for {
		settled, err := v.settleOpenIntake(ctx, log, q.card)
		if err != nil {
			return CardQuestionAnswer{}, fmt.Errorf("ask about a card of %s: %w", q.card.Asker, err)
		}
		answer, end, err := v.handToAddressee(ctx, log, q, settled)
		if err != nil {
			return CardQuestionAnswer{}, err
		}
		if end == handedToAddressee {
			return answer, nil
		}
		if end == noAddressee {
			break
		}
	}
	if !creategate.Held(ctx) {
		return CardQuestionAnswer{}, errNeedsCreateGate
	}
	home, err := v.deps.Git.MainWorktree(ctx, v.deps.CheckoutRoot)
	if err != nil {
		log.Error(opIntake, "git could not name the main worktree of Zettel's own checkout, where a question's intake workspace is cut", dlog.WithCause(dlog.Context{"checkout": v.deps.CheckoutRoot}, err))
		return CardQuestionAnswer{}, fmt.Errorf("ask about a card of %s: %w", q.card.Asker, err)
	}
	created, err := v.createIntake(ctx, IntakeSpec{
		RepoDir: home,
		// THE INSTANT NAMES IT: one workspace's questions are taken one at a
		// time, so no two of its intakes share an instant.
		Name:  "question-intake-" + strconv.FormatInt(v.now().UnixNano(), 36),
		Model: DefaultLaunchModel,
		Brief: BriefQuestionIntake,
		Values: map[string]string{
			"asker":    q.askerName,
			"question": q.text,
		},
		Card:    &q.card,
		Request: &intake,
	})
	if err != nil {
		return CardQuestionAnswer{}, err
	}
	return CardQuestionAnswer{Recipient: created}, nil
}

// BeginCardQuestion implements Verbs: it records that the prompt ASKER sent
// under KEY is a question being handed over. The caller records it BEFORE it
// claims the key, so a claimed key of a prompt with no such record was one
// submitted to ASKER itself. Recording it again changes nothing.
func (v *verbs) BeginCardQuestion(ctx context.Context, asker ids.WorkspaceID, key string) error {
	if _, err := v.deps.DB.ClaimServiceRequest(ctx, linkstate.ServiceCardQuestionBegun, cardQuestionRequest(asker, key), asker); err != nil {
		v.deps.Log.Global().Error(opIntake, "could not record that a prompt is a question being handed over; it was not handed over", dlog.WithCause(dlog.Context{
			dlog.KeyWorkspaceID: string(asker), "idempotency_key": key,
		}, err))
		return fmt.Errorf("record that the prompt of %s sent under %q is a question: %w", asker, key, err)
	}
	return nil
}

// CardQuestionBegun implements Verbs: whether the prompt ASKER sent under KEY
// is a question whose hand-off was begun (BeginCardQuestion). Such a prompt is
// never delivered to its asker, whatever became of the hand-off.
func (v *verbs) CardQuestionBegun(ctx context.Context, asker ids.WorkspaceID, key string) (bool, error) {
	_, begun, err := v.deps.DB.ServiceRequestWorkspace(ctx, linkstate.ServiceCardQuestionBegun, cardQuestionRequest(asker, key))
	if err != nil {
		v.deps.Log.Global().Error(opIntake, "could not read whether a held prompt was a question already being handed over", dlog.WithCause(dlog.Context{
			dlog.KeyWorkspaceID: string(asker), "idempotency_key": key,
		}, err))
		return false, fmt.Errorf("read whether the prompt of %s sent under %q was a question: %w", asker, key, err)
	}
	return begun, nil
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
func initialPromptKey(req linkstate.ServiceRequest) string {
	return "initial:" + req.Service + ":" + req.ID
}

// submitRequestedPrompt submits SAID, the first prompt of RECORD, a workspace
// made for the service request REQ, under that request's claim, so a request
// tried again after this process died can tell whether its workspace was ever
// handed the prompt (intakeMadeFor). THE TURN IS NOT RECORDED HERE, as an
// ordinary create records it: the queue records it as it delivers it, so a
// turn row proves the queue had the prompt.
func (v *verbs) submitRequestedPrompt(ctx context.Context, log dlog.Logger, record workspacestate.Workspace, req linkstate.ServiceRequest, said *conversationv1.UserSaid) error {
	key := initialPromptKey(req)
	fields := dlog.Context{"idempotency_key": key}
	claim, err := v.deps.DB.ClaimIdempotencyKey(ctx, record.ID, key, ids.NewTurnID())
	if err != nil {
		log.Error(opCreate, "could not claim the initial prompt of a workspace made for a request", dlog.WithCause(fields, err))
		return fmt.Errorf("create %q: claim the initial prompt: %w", record.Name, err)
	}
	return v.submitClaimedPrompt(ctx, log, record, key, claim.Turn, said)
}

// submitClaimedPrompt submits SAID to RECORD as TURN, which KEY is claimed
// for, and records the claim accepted once the queue took it. The record
// outlives CTX: the queue already has the prompt.
func (v *verbs) submitClaimedPrompt(ctx context.Context, log dlog.Logger, record workspacestate.Workspace, key string, turn ids.TurnID, said *conversationv1.UserSaid) error {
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
func (v *verbs) cardAddressees(ctx context.Context, log dlog.Logger, card workspacestate.IntakeCard) (workspacestate.CardAddressees, error) {
	addressees, err := v.deps.DB.CardAddressees(ctx, card)
	if err != nil {
		log.Error(opIntake, "could not read which workspace already addresses the card's questions", dlog.WithCause(nil, err))
		return workspacestate.CardAddressees{}, fmt.Errorf("read its addressees: %w", err)
	}
	return addressees, nil
}

// settleOpenIntake makes certain that the open intake CARD's next question would
// be handed to has the question it was made for, undoing one that was never
// handed it (intakeMadeFor), until the intake left is certain or none is left.
// It answers the certain one, the only intake the question may be handed to, and
// nil when there is none. The caller holds intakeCards for CARD, so no new one
// appears meanwhile. A card whose work a workspace is already doing hands no
// question to its intake, so its intake is left as it is and none is answered.
func (v *verbs) settleOpenIntake(ctx context.Context, log dlog.Logger, card workspacestate.IntakeCard) (*ids.WorkspaceID, error) {
	for {
		addressees, err := v.cardAddressees(ctx, log, card)
		if err != nil {
			return nil, err
		}
		open := addressees.OpenIntake
		if addressees.Work != nil || open == nil {
			return nil, nil
		}
		req, found, err := v.deps.DB.ServiceRequestOf(ctx, linkstate.ServiceCardIntake, *open)
		if err != nil {
			log.Error(opIntake, "could not read which question the card's open intake workspace was made for", dlog.WithCause(dlog.Context{"intake": string(*open)}, err))
			return nil, fmt.Errorf("read what its intake %s was made for: %w", *open, err)
		}
		if !found {
			// AN INTAKE FROM BEFORE QUESTIONS WERE RECORDED: no retry can undo it.
			return open, nil
		}
		_, standing, err := v.intakeMadeFor(ctx, log, req)
		if err != nil {
			return nil, err
		}
		if standing {
			return open, nil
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
//   - never claimed, with a create's turn recorded: a daemon from before the
//     claims made it, which recorded the first prompt's turn as it submitted it,
//     so the intake has the prompt;
//   - never offered to the queue: the create is undone as any failed create
//     is, and the caller makes the intake again. The undo takes the request's
//     row with it, so two intakes never stand for one request. An intake
//     already finished here is an undo that stopped part way, never one that
//     took its prompt, so its purge is what is left to do. Either needs a
//     create-gate ticket, and a caller without one is answered
//     errNeedsCreateGate with nothing undone.
func (v *verbs) intakeMadeFor(ctx context.Context, log dlog.Logger, req linkstate.ServiceRequest) (workspacestate.Workspace, bool, error) {
	none := workspacestate.Workspace{}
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
	claim, err := v.deps.DB.ClaimIdempotencyKey(ctx, made, key, ids.NewTurnID())
	if err != nil {
		log.Error(opIntake, "could not read whether the request's intake workspace was handed its first prompt", dlog.WithCause(fields, err))
		return none, false, fmt.Errorf("claim the first prompt of the request's intake %s: %w", made, err)
	}
	if claim.Standing == promptstate.ClaimAccepted {
		log.Info(opIntake, "an earlier try of the request made its intake workspace, which has its first prompt; nothing is made again", fields)
		return record, true, nil
	}
	if claim.Standing == promptstate.ClaimRedriven {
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
		if !errors.Is(err, state.ErrNotFound) {
			log.Error(opIntake, "could not read the first turn of the request's intake workspace", dlog.WithCause(fields, err))
			return none, false, fmt.Errorf("read the first turn of the request's intake %s: %w", made, err)
		}
	}
	if !creategate.Held(ctx) {
		return none, false, errNeedsCreateGate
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

// promptedUnclaimed reports whether the intake MADE was handed its first prompt
// by a daemon from before first prompts were claimed: KEY, the prompt's, was
// never claimed, and the turn such a daemon's create recorded for it stands. Any
// other turn is somebody else's prompt, which says nothing about the first.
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
	prompted, err := v.deps.DB.HasTurnOfOrigin(ctx, made, conversationv1.PromptOrigin_PROMPT_ORIGIN_WORKSPACE_CREATED.String())
	if err != nil {
		log.Error(opIntake, "could not read whether the request's intake workspace was handed its first prompt as it was created", dlog.WithCause(fields, err))
		return false, fmt.Errorf("read whether the request's intake %s has its creating turn: %w", made, err)
	}
	return prompted, nil
}

// sentAddressee answers the workspace an earlier try of the question REQUEST
// names was sent to, with whether that workspace accepted it, and nil when
// there is none to go back to: no earlier try was sent, or the workspace has
// closed without accepting it.
func (v *verbs) sentAddressee(ctx context.Context, log dlog.Logger, key, request string) (to *ids.WorkspaceID, accepted bool, err error) {
	sent, found, err := v.deps.DB.ServiceRequestWorkspace(ctx, linkstate.ServiceCardQuestion, request)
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

// handToAddresseeEnd is how handToAddressee ended without a failure.
type handToAddresseeEnd int

const (
	// noAddressee: no workspace addresses the card's questions.
	noAddressee handToAddresseeEnd = iota
	// handedToAddressee: the question is with its addressee, or was refused by it.
	handedToAddressee
	// unsettledIntake: the addressee is an open intake that was not settled,
	// because the card's work, or the intake settled, closed since.
	unsettledIntake
)

// handToAddressee sends Q to the workspace an earlier try of it was sent to
// (sentAddressee), else to the one already addressing the card, whose open
// intake is one only as SETTLED (settleOpenIntake). It holds intakeHandoffs
// throughout (AskAboutCard).
func (v *verbs) handToAddressee(ctx context.Context, log dlog.Logger, q cardQuestion, settled *ids.WorkspaceID) (CardQuestionAnswer, handToAddresseeEnd, error) {
	card := q.card
	v.intakeHandoffs.Lock()
	defer v.intakeHandoffs.Unlock()
	sent, accepted, err := v.sentAddressee(ctx, log, q.key, q.request)
	if err != nil {
		return CardQuestionAnswer{}, noAddressee, fmt.Errorf("ask about a card of %s: %w", card.Asker, err)
	}
	addressees, err := v.cardAddressees(ctx, log, card)
	if err != nil {
		return CardQuestionAnswer{}, noAddressee, fmt.Errorf("ask about a card of %s: %w", card.Asker, err)
	}
	to, by := sent, "earlier_try"
	if to == nil {
		to, by = addressees.Work, "work"
	}
	if to == nil {
		to, by = addressees.OpenIntake, "intake"
		if to != nil && (settled == nil || *settled != *to) {
			log.Info(opIntake, "the workspace that was to take the card's question closed as it was handed over; the card's open intake is settled first", dlog.Context{"intake": string(*to)})
			return CardQuestionAnswer{}, unsettledIntake, nil
		}
	}
	if to == nil {
		log.Debug(opIntake, "no workspace addresses the card's questions yet; an intake workspace is created for this one", nil)
		return CardQuestionAnswer{}, noAddressee, nil
	}
	recipient, err := v.deps.DB.Workspace(ctx, *to)
	if err != nil {
		log.Error(opIntake, "could not read the workspace already addressing the card's questions", dlog.WithCause(dlog.Context{"recipient": string(*to), "addressee": by}, err))
		return CardQuestionAnswer{}, noAddressee, fmt.Errorf("ask about a card of %s: read %s: %w", card.Asker, *to, err)
	}
	fields := dlog.Context{"recipient": string(recipient.ID), "recipient_name": recipient.Name, "addressee": by}
	if accepted {
		log.Info(opIntake, "the workspace an earlier try of the question was sent to has accepted it; it is not sent again", fields)
		return CardQuestionAnswer{Recipient: recipient}, handedToAddressee, nil
	}
	if err := v.deps.DB.PutServiceRequest(ctx, linkstate.ServiceCardQuestion, q.request, recipient.ID); err != nil {
		log.Error(opIntake, "could not record which workspace the card's question is sent to; it was not sent", dlog.WithCause(fields, err))
		return CardQuestionAnswer{}, noAddressee, fmt.Errorf("ask about a card of %s: record its addressee %q: %w", card.Asker, recipient.Name, err)
	}
	refused, err := q.send(ctx, recipient)
	if err != nil {
		log.Error(opIntake, "could not send the card's question to the workspace already addressing it", dlog.WithCause(fields, err))
		return CardQuestionAnswer{}, noAddressee, fmt.Errorf("ask about a card of %s: send to %q: %w", card.Asker, recipient.Name, err)
	}
	if refused != nil {
		fields["refusal"] = fmt.Sprintf("%T", refused.GetReason())
		log.Info(opIntake, "the workspace already addressing the card refused its question", fields)
	} else {
		log.Info(opIntake, "sent the card's question to the workspace already addressing it, creating no intake", fields)
	}
	return CardQuestionAnswer{Recipient: recipient, Refused: refused}, handedToAddressee, nil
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
	// THE DIRECTORY GATE IS HELD FROM BEFORE THE CLOSE until the storage is
	// destroyed, as every end of a workspace holds it (holdDirGate).
	release, err := v.holdDirGate(ctx, log, opIntakeRetire, ws)
	if err != nil {
		return fmt.Errorf("retire the intake workspace: %w", err)
	}
	defer release()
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
	if err := v.deps.DB.MarkFinished(ctx, ws, workspacestate.Finish{At: v.now(), By: workspacestate.FinishByDaemon, Outcome: workspacestate.OutcomeDelivered}); err != nil {
		log.Error(opIntakeRetire, "could not record the intake workspace's finish; it is kept", dlog.WithCause(fields, err))
		return false, fmt.Errorf("retire the intake workspace %q: record finished: %w", ws, err)
	}
	return true, nil
}
