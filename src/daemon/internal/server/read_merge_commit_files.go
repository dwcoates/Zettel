package server

import (
	"context"

	"connectrpc.com/connect"

	zettelv1 "zettel/proto/zettel/v1"
)

// ReadMergeCommitFiles answers the files one commit of a merge's rebase
// changed. See endpoint_read_merge_commit_files.proto.
func (s *server) ReadMergeCommitFiles(
	ctx context.Context,
	req *connect.Request[zettelv1.ReadMergeCommitFilesRequest],
) (*connect.Response[zettelv1.ReadMergeCommitFilesResponse], error) {
	const rpc = "ReadMergeCommitFiles"
	if err := validateReadMergeCommitFilesRequest(req.Msg); err != nil {
		return nil, err
	}
	resp := &zettelv1.ReadMergeCommitFilesResponse{}
	subject, cerr, done := s.subjectFor(ctx, rpc, req.Msg.GetWorkspace(), resp)
	if done {
		return answer(resp, cerr)
	}
	files, err := s.deps.Merge.CommitFiles(ctx, subject.Record.ID, subject.Record.Dir, req.Msg.GetSha())
	if err != nil {
		return answer(resp, s.answerRefusal(subject.Log, rpc, resp, err, nil))
	}
	resp.Result = &zettelv1.ReadMergeCommitFilesResponse_Success{Success: files}
	return connect.NewResponse(resp), nil
}
