package server

import (
	"context"

	"connectrpc.com/connect"

	"zettel/daemon/internal/ctxend"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/proto/zettel/v1/zettelv1connect"
	"zettel/shared/dlog"
)

// forwardrun.go — a test run relayed to the daemon serving its workspace.

// forwardRunTests re-issues the test run REQ to the daemon at TARGET and relays
// its frames onto STREAM.
//
// A RELAYED RUN IS HANDED BACK, NEVER CUT IN SILENCE. This daemon stops
// relaying once the successor accepts on the shared address (handedOff), or
// once its serving life ends (Close), and ending the relay stops the run at
// TARGET. The stream then ends exactly as a run this daemon's own exit stopped
// does (runCutError), and the caller sends the run again. Ended as a standing
// stream is, with a clean close, the run was lost: its caller read "the run did
// not report how it ended" (2026-12-27 15:46:31, the outgoing daemon exited
// 0.4s after it relayed a run to its successor).
//
// IT IS HANDED BACK AT THE PROMOTION, not at the exit, so a run restarts while
// it is young: the exit waits on busy workspaces, for minutes.
func (s *server) forwardRunTests(ctx context.Context, target string, req *connect.Request[zettelv1.RunTestsRequest], stream *connect.ServerStream[zettelv1.RunTestsResponse]) error {
	const rpc = "RunTests"
	lived, releaseLife := ctxend.WithLife(ctx, s.life)
	defer releaseLife()
	relayCtx, releaseHandOff := ctxend.WithLife(lived, s.handedOff)
	defer releaseHandOff()
	workspace := req.Msg.GetWorkspace().GetId()
	s.log.Info("daemon.server.forward", "forwarding a test run to the daemon serving its workspace", dlog.Context{"rpc": rpc, "target": target, "workspace_id": workspace})
	relay := &runRelay{stream: stream, request: req.Msg, run: 1}
	err := pipeStream[zettelv1.RunTestsRequest, zettelv1.RunTestsResponse](relayCtx, s, rpc, target, zettelv1connect.ZettelRunTestsProcedure,
		forwardRequest(req), relay, func() { s.acceptStream(relayCtx, rpc) })
	stoppedHere := s.life.Err() != nil || s.handedOff.Err() != nil
	if !stoppedHere || ctx.Err() != nil || connect.CodeOf(err) != connect.CodeCanceled {
		return err
	}
	record := dlog.Context{"target": target, "workspace_id": workspace, "run": relay.run, "successor": s.deps.SuccessorAddress()}
	if relay.over {
		s.log.Info(opRunTests, "this daemon stopped relaying a forwarded test run that had already ended", record)
		return nil
	}
	s.log.Info(opRunTests, "this daemon stopped relaying a forwarded test run before its end; the caller is told to send it again", record)
	return sendRunTestsError(stream, relay.run, s.runCutError())
}

// runRelay is the sink of a relayed test run, which keeps where the run
// stands.
type runRelay struct {
	stream  streamSink[zettelv1.RunTestsResponse]
	request *zettelv1.RunTestsRequest
	// run is the run the last frame belongs to.
	run uint32
	// over is true once a frame was relayed that no other can follow.
	over bool
}

func (r *runRelay) Send(frame *zettelv1.RunTestsResponse) error {
	if err := r.stream.Send(frame); err != nil {
		return err
	}
	r.run = max(frame.GetRun(), 1)
	ev := frame.GetEvent()
	switch {
	case frame.GetError() != nil, ev.GetRefused() != nil, ev.GetAborted() != nil:
		r.over = true
	case ev.GetEnded() != nil:
		r.over = r.run >= r.request.GetRuns() || r.request.GetStopAtFirstFailure() && ev.GetEnded().GetFailed() != nil
	}
	return nil
}
