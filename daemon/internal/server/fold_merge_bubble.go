package server

import (
	"context"
	"fmt"

	"connectrpc.com/connect"

	"zettel/daemon/internal/mergefacts"
	zettelv1 "zettel/proto/zettel/v1"
)

// FoldMergeBubble records the reader's fold on a merge bubble. See
// endpoint_fold_merge_bubble.proto.
//
// THE READER'S FOLD IS DAEMON-HELD, on the bubble's durable head row, and it
// wins over the daemon's default (open, save a success) on every push, reload
// and restart (resolve/feed/mergefold.go).
func (s *server) FoldMergeBubble(
	ctx context.Context,
	req *connect.Request[zettelv1.FoldMergeBubbleRequest],
) (*connect.Response[zettelv1.FoldMergeBubbleResponse], error) {
	const rpc = "FoldMergeBubble"
	if err := validateFoldMergeBubbleRequest(req.Msg); err != nil {
		return nil, err
	}
	resp := &zettelv1.FoldMergeBubbleResponse{}
	subject, cerr, done := s.subjectFor(ctx, rpc, req.Msg.GetWorkspace(), resp)
	if done {
		return answer(resp, cerr)
	}
	row := req.Msg.GetRow()
	folded := req.Msg.GetClose() != nil
	outcome := s.deps.Feed.SetMergeFold(subject.Record.ID, row, folded)
	// A FOLD THAT MET THE RELEASE IS MADE AGAIN AT THE SUCCESSOR: the feed
	// records a late one, but the successor has read its rows already.
	if cerr, late := s.overtaken(subject, rpc, resp); late {
		return answer(resp, cerr)
	}
	switch outcome {
	case mergefacts.MergeFoldKept:
		resp.Result = &zettelv1.FoldMergeBubbleResponse_Success{Success: &zettelv1.FoldMergeBubbleSuccess{}}
		return connect.NewResponse(resp), nil
	case mergefacts.MergeFoldNoHead:
		return answer(resp, s.refuse(subject.Log, rpc, resp, refusal{
			Arm:    "not_a_merge_bubble",
			Reason: fmt.Sprintf("row %q is not a merge bubble's head in this workspace's root feed", row.GetValue()),
			Fields: map[string]any{"row": row},
		}))
	case mergefacts.MergeFoldStoreFailed:
		// The feed recorded the failure with its cause, so it is answered and
		// not recorded again.
		return nil, connect.NewError(connect.CodeInternal,
			fmt.Errorf("%s: the fold of merge bubble %q was not kept: the store failed", rpc, row.GetValue()))
	default:
		panic(fmt.Sprintf("server: the feed answered an unknown merge fold outcome %d", outcome))
	}
}
