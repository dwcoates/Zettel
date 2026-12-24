package server

import (
	"context"

	"connectrpc.com/connect"

	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/prompthandler"
	"zettel/daemon/internal/workspace"
)

// submitDaemonPrompt is SubmitPrompt's body for a prompt ANOTHER DAEMON
// submits on its own behalf to a workspace this one serves
// (promptroute.DaemonPromptHeader): a notice, a merge's handback, a
// requester's compaction. It goes to the prompt handler exactly as that
// daemon's own submission would have, and takes nothing of the user's: no
// selection, highlight or question standing in the feed is the daemon's.
//
// AN ADOPTION UNDER WAY IS WAITED OUT. The older daemon hands a workspace on
// before this one has finished adopting it, and a refusal in between would
// leave the prompt with no daemon that takes it. An adoption that does not land
// within its bound is recorded there, and the prompt is then refused as any
// other is.
func (s *server) submitDaemonPrompt(ctx context.Context, msg *zettelv1.SubmitPromptRequest, resp *zettelv1.SubmitPromptResponse) (*connect.Response[zettelv1.SubmitPromptResponse], error) {
	const rpc = "SubmitPrompt"
	ws := ids.WorkspaceID(msg.GetWorkspace().GetId())
	if standing, err := s.deps.Ownership.Standing(ctx, ws); err == nil && standing == workspace.StandingNotYetAdopted {
		if _, err := s.deps.Ownership.AwaitAdopted(ctx, ws); err != nil {
			s.log.Info(opSubmit, "another daemon's prompt waited on its workspace's adoption, which did not land; the prompt is refused",
				dlog.Context{dlog.KeyWorkspaceID: string(ws), "origin": msg.GetOrigin().String(), "cause": err.Error()})
		}
	}
	subject, r, err := s.resolveRef(ctx, rpc, msg.GetWorkspace())
	if err != nil {
		return nil, failResolution(s.log, rpc, err)
	}
	if r != nil {
		return answer(resp, s.refuse(s.log, rpc, resp, submitRefusal(*r)))
	}
	delivery, err := prompthandler.DeliveryOf(msg.Delivery)
	if err != nil {
		return nil, fail(subject.Log, rpc, err)
	}
	outcome, err := s.deps.Prompts.Submit(ctx, subject.Record.ID, msg.GetSaid(), msg.GetIdempotencyKey(), msg.GetOrigin(), nil, delivery, nil)
	if err != nil {
		if refused, ok := s.asRefusal(err); ok {
			return answer(resp, s.refuse(subject.Log, rpc, resp, submitRefusal(modelActRefused(err, bubbleRefused(askRefused(refused))))))
		}
		return nil, fail(subject.Log, rpc, err)
	}
	return answer(resp, s.encodeSubmitOutcome(subject.Log, resp, outcome))
}
