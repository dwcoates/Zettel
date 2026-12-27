package workspaceapi

import (
	"context"

	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/workspacestate"
	zettelv1 "zettel/proto/zettel/v1"
)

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
	// Brief names the prompt file it is handed (harness/prompts/<Brief>.md), and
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

// CardQuestionKey is the idempotency key a card's question sent under KEY is
// submitted to its addressee with (CardQuestionSend).
func CardQuestionKey(key string) string { return key + ":card-question" }
