package main

import (
	"errors"
	"fmt"
	"strings"

	"connectrpc.com/connect"

	conversationv1 "zettel/proto/conversation/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/resolve/feed"
)

// workspacePrompt sends one prompt from the calling workspace's agent to the
// workspace its first argument names (zettel.v1.SubmitPrompt), or to every one
// of several, comma-separated (zettel.v1.PromptWorkspaces), which the calling
// workspace's feed draws as one bubble.
func workspacePrompt(c *cliCall, args []string) int {
	fs, stateDir := c.flags()
	asUser := fs.Bool("as-user", false, "the user explicitly asked for this send: lifts the fan-out cap")
	slackForward := fs.String("slack-forward", "", "a Slack message link handed to the target with the prompt (the emoji-ack intake's forward)")
	positionals, ok := c.parse(fs, args)
	if !ok {
		return exitFailure
	}
	if len(positionals) == 0 {
		return c.usageFailed("the command names its workspace")
	}
	names := commaNames(positionals[0])
	switch {
	case len(names) == 0:
		return c.usageFailed("the command names its workspace")
	case len(positionals) != 2 || strings.TrimSpace(positionals[1]) == "":
		return c.usageFailed("the command names the prompt's text, once")
	case len(names) > 1 && *slackForward != "":
		return c.usageFailed("-slack-forward hands its thread to one workspace, never to several")
	}
	if !c.dial(*stateDir) {
		return exitFailure
	}
	// EVERY NAME IS RESOLVED BEFORE ANYTHING IS SENT, so a mistyped one sends
	// the prompt to nobody.
	names, refs, ok := c.promptRecipients(names)
	if !ok {
		return exitFailure
	}
	// THE SENDER IS THE CALLING WORKSPACE: the recipient's feed heads the
	// prompt with it.
	sender, ok := c.calling()
	if !ok {
		return exitFailure
	}
	key, err := c.deps.mintKey("agent-prompt")
	if err != nil {
		c.failed("%v", err)
		return exitFailure
	}
	said := feed.SaidText(positionals[1])
	if len(refs) > 1 {
		return c.promptSeveral(names, &zettelv1.PromptWorkspacesRequest{Sender: sender, Recipients: refs, Said: said, AsUser: *asUser, IdempotencyKey: key})
	}
	req := &zettelv1.SubmitPromptRequest{Workspace: refs[0], Said: said,
		IdempotencyKey: key, Origin: conversationv1.PromptOrigin_PROMPT_ORIGIN_AGENT_SENT, SentBy: sender, AsUser: *asUser}
	if *slackForward != "" {
		req.SlackForward = &zettelv1.SubmitPromptSlackForward{ThreadUrl: *slackForward}
	}
	resp, err := c.client.SubmitPrompt(c.ctx, connect.NewRequest(req))
	return answerDescribed(c, resp, err, func(msg *zettelv1.SubmitPromptResponse) (string, error) {
		return describePromptRefusal(names[0], msg.GetError())
	})
}

// promptRecipients resolves NAMES to the workspaces they name, each once, in
// order, with the name each was first given by.
func (c *cliCall) promptRecipients(names []string) ([]string, []*workspacev1.WorkspaceRef, bool) {
	var (
		kept []string
		refs []*workspacev1.WorkspaceRef
	)
	seen := map[string]bool{}
	for _, name := range names {
		ref, ok := c.named(name)
		if !ok {
			return nil, nil, false
		}
		if seen[ref.GetId()] {
			continue
		}
		seen[ref.GetId()] = true
		kept, refs = append(kept, name), append(refs, ref)
	}
	return kept, refs, true
}

// promptSeveral sends REQ, whose recipients the caller named NAMES, prints the
// answer, and says in a sentence each recipient that did not take the prompt.
// It exits refused when none took it, and failed when the daemon failed any,
// since that recipient's send is the caller's to make again.
func (c *cliCall) promptSeveral(names []string, req *zettelv1.PromptWorkspacesRequest) int {
	resp, err := c.client.PromptWorkspaces(c.ctx, connect.NewRequest(req))
	code := answerDescribed(c, resp, err, func(msg *zettelv1.PromptWorkspacesResponse) (string, error) {
		return describePromptWorkspacesRefusal(msg.GetError())
	})
	if code != exitSuccess || err != nil {
		return code
	}
	recipients := resp.Msg.GetSuccess().GetRecipients()
	if len(recipients) != len(names) {
		c.failed("the daemon answered for %d workspaces of the %d prompted", len(recipients), len(names))
		return exitFailure
	}
	taken, failed := 0, false
	for i, r := range recipients {
		switch outcome := r.GetOutcome().(type) {
		case *zettelv1.PromptWorkspacesRecipient_Turn:
			taken++
		case *zettelv1.PromptWorkspacesRecipient_Refused:
			line, err := describePromptRefusal(names[i], outcome.Refused)
			if err != nil {
				c.failed("%v", err)
				return exitFailure
			}
			c.noted("%s", line)
		case *zettelv1.PromptWorkspacesRecipient_Failed:
			failed = true
			c.noted("the daemon failed to prompt %s: %s", names[i], outcome.Failed.GetDetail())
		default:
			c.failed("the daemon did not say what became of the prompt to %s", names[i])
			return exitFailure
		}
	}
	switch {
	case failed:
		return exitFailure
	case taken == 0:
		return exitRefused
	}
	return exitSuccess
}

// errUndescribedPromptWorkspacesRefusal is a refusal arm this command has no
// sentence for: a new arm landed without one, a bug the unit tests catch.
var errUndescribedPromptWorkspacesRefusal = errors.New("the daemon refused the prompt to several workspaces with an arm this command has no sentence for")

// describePromptWorkspacesRefusal says in one plain sentence why nobody was
// prompted.
func describePromptWorkspacesRefusal(e *zettelv1.PromptWorkspacesError) (string, error) {
	switch cause := e.GetCause().(type) {
	case *zettelv1.PromptWorkspacesError_UnknownSender:
		return "this workspace is unknown to the daemon, so it cannot prompt", nil
	case nil:
		return "", fmt.Errorf("%w: the error names no cause", errUndescribedPromptWorkspacesRefusal)
	default:
		return "", fmt.Errorf("%w: %T", errUndescribedPromptWorkspacesRefusal, cause)
	}
}
