package server

import (
	"context"
	"fmt"

	"connectrpc.com/connect"

	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
)

// ReadMergeTestsRunOutput answers the painted output of one settled run of a
// merge's suites, straight off the store: nothing of it stays in memory once
// the answer is sent. See endpoint_read_merge_tests_run_output.proto.
func (s *server) ReadMergeTestsRunOutput(
	ctx context.Context,
	req *connect.Request[zettelv1.ReadMergeTestsRunOutputRequest],
) (*connect.Response[zettelv1.ReadMergeTestsRunOutputResponse], error) {
	const rpc = "ReadMergeTestsRunOutput"
	if err := validateReadMergeTestsRunOutputRequest(req.Msg); err != nil {
		return nil, err
	}
	resp := &zettelv1.ReadMergeTestsRunOutputResponse{}
	subject, cerr, done := s.subjectFor(ctx, rpc, req.Msg.GetWorkspace(), resp)
	if done {
		return answer(resp, cerr)
	}
	row := req.Msg.GetRow()
	output, found, err := s.deps.DB.MergeTestsRunOutput(ctx, subject.Record.ID, row.GetValue())
	if err != nil {
		return nil, fail(subject.Log, rpc, err)
	}
	if !found {
		return answer(resp, s.refuse(subject.Log, rpc, resp, refusal{
			Arm:    "no_stored_output",
			Reason: fmt.Sprintf("no test output is stored for row %q", row.GetValue()),
			Fields: map[string]any{"row": row},
		}))
	}
	subject.Log.Debug(rpc, "read a merge test run's stored output for the page drawing it",
		dlog.Context{"row": row.GetValue(), "suites": len(output.GetSuites())})
	resp.Result = &zettelv1.ReadMergeTestsRunOutputResponse_Success{Success: &zettelv1.ReadMergeTestsRunOutputSuccess{Output: output}}
	return connect.NewResponse(resp), nil
}
