package server

import (
	"context"

	"connectrpc.com/connect"

	zettelv1 "zettel/proto/zettel/v1"
)

// ReadMergeTestsRunTests answers the tests of one run of a merge's suites,
// read off the events the run has written so far. See
// endpoint_read_merge_tests_run_tests.proto.
func (s *server) ReadMergeTestsRunTests(
	ctx context.Context,
	req *connect.Request[zettelv1.ReadMergeTestsRunTestsRequest],
) (*connect.Response[zettelv1.ReadMergeTestsRunTestsResponse], error) {
	const rpc = "ReadMergeTestsRunTests"
	if err := validateReadMergeTestsRunTestsRequest(req.Msg); err != nil {
		return nil, err
	}
	resp := &zettelv1.ReadMergeTestsRunTestsResponse{}
	subject, cerr, done := s.subjectFor(ctx, rpc, req.Msg.GetWorkspace(), resp)
	if done {
		return answer(resp, cerr)
	}
	tests, err := s.deps.Merge.RunTests(ctx, subject.Record.ID, req.Msg.GetLog().GetValue())
	if err != nil {
		return answer(resp, s.answerRefusal(subject.Log, rpc, resp, err, nil))
	}
	resp.Result = &zettelv1.ReadMergeTestsRunTestsResponse_Success{Success: tests}
	return connect.NewResponse(resp), nil
}
