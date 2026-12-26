package server

import (
	"context"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/mergeapi"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// The merges off their queues (merge/offqueue.go): putting one back in line
// as itself, and discarding one.

// RequeueMerge puts a merge that left its queue without landing back in line
// as itself.
func (s *server) RequeueMerge(
	ctx context.Context,
	req *connect.Request[zettelv1.RequeueMergeRequest],
) (*connect.Response[zettelv1.RequeueMergeResponse], error) {
	const rpc = "RequeueMerge"
	if err := validateRequeueMergeRequest(req.Msg); err != nil {
		return nil, err
	}
	resp := &zettelv1.RequeueMergeResponse{}
	subject, cerr, done := s.offQueueSubject(ctx, rpc, req.Msg.GetWorkspace(), req.Msg.GetName(), req.Msg.GetRequester(), resp)
	if done {
		return answer(resp, cerr)
	}
	requeue := requeueOf(subject.Record.ID, req.Msg)
	s.recordOffQueueAsk(rpc, subject.Record.ID, req.Msg.GetName(), req.Msg.GetRequester())
	// THE MODEL IS CHECKED AGAINST THE LOGIN'S CATALOG before anything
	// changes: the session will start under it.
	if requeue.Model != "" {
		if err := s.deps.Verbs.RequireCatalogModel(ctx, subject.Record.ID, requeue.Model); err != nil {
			return answer(resp, s.answerRefusal(subject.Log, rpc, resp, err, nil))
		}
	}
	requeued, err := s.deps.Merge.Requeue(ctx, requeue)
	if err != nil {
		return answer(resp, s.answerRefusal(subject.Log, rpc, resp, err, nil))
	}
	success := &zettelv1.RequeueMergeSuccess{}
	if requeued.InLine {
		position := uint32(requeued.Position)
		success.Position = &position
	}
	resp.Result = &zettelv1.RequeueMergeResponse_Success{Success: success}
	return connect.NewResponse(resp), nil
}

// requeueOf reads the request into the orchestrator's requeue of WS.
func requeueOf(ws ids.WorkspaceID, req *zettelv1.RequeueMergeRequest) mergeapi.Requeue {
	out := mergeapi.Requeue{Workspace: ws, Model: req.GetModel().GetName()}
	out.By, out.Asker = askerOf(req.GetRequester())
	out.Front = req.GetPlacement().GetFront() != nil
	out.PlaceBehind = placedBehind(req.GetPlacement())
	return out
}

// DiscardMerge ends a request standing off its queue without landing it: only
// the request goes.
func (s *server) DiscardMerge(
	ctx context.Context,
	req *connect.Request[zettelv1.DiscardMergeRequest],
) (*connect.Response[zettelv1.DiscardMergeResponse], error) {
	const rpc = "DiscardMerge"
	if err := validateDiscardMergeRequest(req.Msg); err != nil {
		return nil, err
	}
	resp := &zettelv1.DiscardMergeResponse{}
	subject, cerr, done := s.offQueueSubject(ctx, rpc, req.Msg.GetWorkspace(), req.Msg.GetName(), req.Msg.GetRequester(), resp)
	if done {
		return answer(resp, cerr)
	}
	ws := subject.Record.ID
	s.recordOffQueueAsk(rpc, ws, req.Msg.GetName(), req.Msg.GetRequester())
	if err := s.deps.Merge.Discard(ctx, ws); err != nil {
		return answer(resp, s.answerRefusal(subject.Log, rpc, resp, err, nil))
	}
	resp.Result = &zettelv1.DiscardMergeResponse_Success{Success: &zettelv1.DiscardMergeSuccess{}}
	return connect.NewResponse(resp), nil
}

// offQueueSubject answers the workspace a requeue or discard acts on: REF's,
// or the one whose request off its queue NAME names (validateOffQueueMerge
// has left exactly one of the two set). It answers as subjectFor does.
func (s *server) offQueueSubject(
	ctx context.Context,
	rpc string,
	ref *workspacev1.WorkspaceRef,
	name string,
	requester *zettelv1.WorkspaceRequester,
	resp proto.Message,
) (resolved, *connect.Error, bool) {
	if ref == nil {
		ws, err := s.deps.Merge.OffQueueMergeNamed(ctx, name)
		if refusal, refused := mergeapi.Refused(err); refused {
			fields := offQueueAskFields(rpc, name, requester)
			fields["arm"], fields["reason"] = refusal.Arm, refusal.Reason
			s.log.Info(opOffQueueMerge, "refused to act on a merge off its queue: its name resolves to none", fields)
		}
		if err != nil {
			return resolved{}, s.answerRefusal(s.log, rpc, resp, err, nil), true
		}
		ref = &workspacev1.WorkspaceRef{Id: string(ws)}
	}
	return s.subjectFor(ctx, rpc, ref, resp)
}

// opOffQueueMerge is the operation the asks to act on a merge off its queue
// are recorded under.
const opOffQueueMerge = "daemon.server.off_queue_merge"

// recordOffQueueAsk records WHO asked to requeue or discard a merge, before
// it is acted on, as recordMergeQueueAsk records every other queue action,
// with the NAME it was asked for by, if by one.
func (s *server) recordOffQueueAsk(rpc string, ws ids.WorkspaceID, name string, requester *zettelv1.WorkspaceRequester) {
	fields := offQueueAskFields(rpc, name, requester)
	fields["target"] = string(ws)
	s.log.Info(opOffQueueMerge, "asked to act on a merge off its queue", fields)
}

// offQueueAskFields is what every record of an ask to requeue or discard a
// merge carries: the rpc, who asked, and the merge's name when one was given.
func offQueueAskFields(rpc, name string, requester *zettelv1.WorkspaceRequester) dlog.Context {
	by, asker := askerOf(requester)
	fields := dlog.Context{"rpc": rpc, "requested_by": by.String()}
	if asker != "" {
		fields["asker"] = string(asker)
	}
	if name != "" {
		fields["name"] = name
	}
	return fields
}

// offQueueStatusOf renders one repository's merges off its queue
// (zettel.v1.MergeQueueStatus.off_queue).
func offQueueStatusOf(members []mergeapi.OffQueueMember) []*zettelv1.MergeQueueStatusOffQueue {
	out := make([]*zettelv1.MergeQueueStatusOffQueue, 0, len(members))
	for _, member := range members {
		out = append(out, &zettelv1.MergeQueueStatusOffQueue{
			Workspace: &workspacev1.WorkspaceRef{Id: string(member.Workspace)},
			Name:      member.Name,
			Branch:    member.Branch,
			Cause:     mergeapi.OffQueueCause(member.Cause),
			LeftAtMs:  member.LeftAt.UnixMilli(),
		})
	}
	return out
}
