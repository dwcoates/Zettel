package server

import (
	"context"
	"fmt"

	"connectrpc.com/connect"

	"zettel/daemon/internal/viewapi"
	conversationv1 "zettel/proto/conversation/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/protoarm"
)

// PromptWorkspaces sends every named recipient one prompt from the sender's
// agent, in order, each through submitAgentSent, and draws the whole send as
// one row in the sender's feed (batchedSend). A recipient that refuses, or
// that the daemon fails to submit to, stops no other's send.
func (s *server) PromptWorkspaces(
	ctx context.Context,
	req *connect.Request[zettelv1.PromptWorkspacesRequest],
) (*connect.Response[zettelv1.PromptWorkspacesResponse], error) {
	const rpc = "PromptWorkspaces"
	msg := req.Msg
	if err := validatePromptWorkspacesRequest(msg); err != nil {
		return nil, err
	}
	resp := &zettelv1.PromptWorkspacesResponse{}
	// THE SENDER IS KNOWN BEFORE ANYTHING IS SENT: its feed draws the row.
	sender, unknown, err := s.resolveRegistered(ctx, rpc, msg.GetSender())
	if err != nil {
		return nil, failResolution(s.log, rpc, err)
	}
	if unknown != nil {
		return answer(resp, s.refuse(s.log, rpc, resp, submitRefusal(refusal{Arm: "unknown_sender", Reason: unknown.Reason})))
	}
	send := s.newBatchedSend(msg.GetSender(), msg.GetSaid(), msg.GetIdempotencyKey(), msg.GetAsUser())
	success := &zettelv1.PromptWorkspacesSuccess{}
	for _, ref := range msg.GetRecipients() {
		// A RECIPIENT THE REGISTRY DOES NOT NAME IS SUBMITTED TO ALL THE SAME:
		// the submission answers its typed refusal, and no row names it.
		named, _, err := s.resolveRegistered(ctx, rpc, ref)
		if err != nil {
			return nil, failResolution(sender.Log, rpc, err)
		}
		turn, refused, err := send.submit(ctx, ref, named.Record.Name, recipientKey(msg.GetIdempotencyKey(), ref))
		if ctx.Err() != nil {
			return nil, fail(sender.Log, rpc, ctx.Err())
		}
		recipient := &zettelv1.PromptWorkspacesRecipient{Workspace: ref}
		switch {
		case err != nil:
			_ = fail(sender.Log, rpc, fmt.Errorf("submit the prompt to %q: %w", ref.GetId(), err))
			recipient.Outcome = &zettelv1.PromptWorkspacesRecipient_Failed{Failed: &zettelv1.PromptWorkspacesRecipientFailed{Detail: err.Error()}}
		case refused != nil:
			recipient.Outcome = &zettelv1.PromptWorkspacesRecipient_Refused{Refused: refused}
		default:
			recipient.Outcome = &zettelv1.PromptWorkspacesRecipient_Turn{Turn: turn}
		}
		success.Recipients = append(success.Recipients, recipient)
	}
	resp.Result = &zettelv1.PromptWorkspacesResponse_Success{Success: success}
	return connect.NewResponse(resp), nil
}

// recipientKey is the key of one recipient's submission of the send KEY.
func recipientKey(key string, to *workspacev1.WorkspaceRef) string {
	return key + "/" + to.GetId()
}

// batchedSend is one prompt a workspace's agent sends several workspaces, a
// PromptWorkspaces or a gather. ONE SEND IS ONE ROW in the sender's feed: each
// submission is marked batched, so SubmitPrompt draws no row of its own, and
// the send redraws its one row as each recipient's outcome is known. A send
// cut short therefore names exactly the workspaces the prompt was put to.
type batchedSend struct {
	s      *server
	sender *workspacev1.WorkspaceRef
	said   *conversationv1.UserSaid
	// key is the send's idempotency key, which the row is drawn under.
	key    string
	asUser bool
	// sent is every recipient the prompt was put to, in order.
	sent []viewapi.SentTo
}

func (s *server) newBatchedSend(sender *workspacev1.WorkspaceRef, said *conversationv1.UserSaid, key string, asUser bool) *batchedSend {
	return &batchedSend{s: s, sender: sender, said: said, key: key, asUser: asUser}
}

// submit puts the prompt to TO under KEY and answers the turn it minted or its
// typed refusal. The row names TO as NAME, the registry's name for it; one
// with none ("") is not drawn, and neither is a failure to submit at all.
func (b *batchedSend) submit(ctx context.Context, to *workspacev1.WorkspaceRef, name, key string) (*zettelv1.SubmitPromptTurn, *zettelv1.SubmitPromptError, error) {
	req := agentSentPrompt(to, b.sender, b.said, key, b.asUser)
	req.Batched = true
	resp, err := b.s.submitAgentSent(ctx, req)
	if err != nil {
		return nil, nil, err
	}
	if refused := resp.Msg.GetError(); refused != nil {
		// ANOTHER DAEMON MAY HAVE ANSWERED IT, with an arm this build lacks.
		arm, named := protoarm.Name(refused.ProtoReflect(), "reason")
		if !named {
			return nil, nil, fmt.Errorf("%q refused the prompt and named no reason this daemon knows", to.GetId())
		}
		b.draw(name, refusedFate(string(arm)))
		return nil, refused, nil
	}
	turn := resp.Msg.GetSuccess().GetTurn()
	if turn.GetTurn().GetValue() == "" {
		// AN AGENT'S PROMPT ALWAYS MINTS A TURN: it is never a command
		// (refused slash_command_from_agent), never a standing ask's
		// answer, never a revision.
		return nil, nil, fmt.Errorf("an agent-sent prompt to %q was accepted as %T, not a turn", to.GetId(), resp.Msg.GetSuccess().GetOutcome())
	}
	b.draw(name, viewapi.SentFate{Queued: turn.GetHeld()})
	return turn, nil, nil
}

// draw draws the send's one row again, naming NAME too, with how it fared there.
func (b *batchedSend) draw(name string, fate viewapi.SentFate) {
	if name == "" {
		return
	}
	b.sent = append(b.sent, viewapi.SentTo{Name: name, Fate: fate})
	b.s.deps.Feed.SentPrompt(ids.WorkspaceID(b.sender.GetId()), b.key, b.said, b.sent)
}
