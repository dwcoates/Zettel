package server

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/mergeapi"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/ctxend"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/standdown"
	"zettel/daemon/internal/testsclient"
)

// runredundancy.go — RunRedundancy and WatchRedundancy: a `testrun
// redundancy` measurement, run on the tests service and relayed.
//
// A MEASUREMENT IS A TEST RUN. It runs every case alone and under every
// mutant, so it goes through the workspace's own test script
// (`bin/test-all.sh --redundancy FILE`) exactly as RunTests does: the
// worktree's own runner, background priority, the git-state net, and the
// daemon's test-run marker. Its output is relayed line by line; its result is
// the tool's measurement.json and report.md under the request's out_dir.
//
// A MEASUREMENT OUTLIVES ITS DAEMON. It takes longer than a daemon serves
// between deploys, so it runs on the tests service, as a merge gate's run
// does: RunRedundancy starts it, names it in its first frame and relays its
// watch, and WatchRedundancy relays the watch of a run the caller names, from
// the line after its last, so a caller follows a handover without losing or
// repeating a line. THE DAEMON NEVER STOPS ONE: the service does, once it has
// stood with no watcher for testsclient.UnwatchedBound, so a caller that left
// and a daemon that exited need no telling apart. The service holds the
// request file too, for as long as the run lasts.

const (
	opRunRedundancy   = "daemon.server.run_redundancy"
	opWatchRedundancy = "daemon.server.watch_redundancy"
)

// RedundancyTests is the tests service as a measurement uses it
// (testsclient.Client).
type RedundancyTests interface {
	Start(ctx context.Context, spec testsclient.Spec) (run string, err error)
	Watch(ctx context.Context, run string, from uint64, onLine func(uint64, string)) (testsclient.End, error)
}

// redundancySink is one redundancy stream as a relayed watch writes it.
type redundancySink struct {
	line    func(*zettelv1.RedundancyRunLine) error
	ended   func(*zettelv1.RedundancyRunEnded) error
	failure func(*zettelv1.RedundancyRunFailure) error
}

// RunRedundancy starts one measurement or report from one workspace's worktree
// and streams its output.
func (s *server) RunRedundancy(
	ctx context.Context,
	req *connect.Request[zettelv1.RunRedundancyRequest],
	stream *connect.ServerStream[zettelv1.RunRedundancyResponse],
) error {
	const rpc = "RunRedundancy"
	msg := req.Msg
	if msg.GetRedundancy().GetCommand() == nil {
		s.log.Info(opRunRedundancy, "refused a measurement that names no command", nil)
		return sendRedundancyError(stream, &zettelv1.RunRedundancyError{Cause: &zettelv1.RunRedundancyError_NoCommand{NoCommand: &zettelv1.RunRedundancyNoCommand{}}})
	}
	w, err := s.testWorktreeOf(ctx, rpc, opRunRedundancy, msg.GetWorkspace())
	var noScript *noTestScriptError
	var transferred *transferredTestWorkspace
	switch {
	case errors.As(err, &transferred):
		return sendRedundancyError(stream, &zettelv1.RunRedundancyError{Cause: &zettelv1.RunRedundancyError_TransferringAway{TransferringAway: &zettelv1.RunRedundancyTransferringAway{Address: transferred.address}}})
	case errors.Is(err, errUnknownTestWorkspace):
		return sendRedundancyError(stream, &zettelv1.RunRedundancyError{Cause: &zettelv1.RunRedundancyError_UnknownWorkspace{UnknownWorkspace: &zettelv1.RunRedundancyUnknownWorkspace{}}})
	case errors.As(err, &noScript):
		return sendRedundancyRunnerFailed(stream, noScript.Error())
	case err != nil:
		return err
	}
	log, dir := w.log, w.dir
	input, err := proto.Marshal(msg.GetRedundancy())
	if err != nil {
		log.Error(opRunRedundancy, "a measurement's request could not be encoded", dlog.Context{"dir": dir, "cause": err.Error()})
		return sendRedundancyRunnerFailed(stream, fmt.Sprintf("encode the request: %v", err))
	}
	// THE SERVICE APPENDS THE REQUEST FILE'S PATH, which it writes and removes.
	argv := append(mergeapi.TestCommandFor(dir, w.script, w.name), "--redundancy")
	on, leave, err := s.onTestService(ctx, w.name+" redundancy")
	if err != nil {
		if ctx.Err() != nil {
			log.Info(opRunRedundancy, "a measurement's caller went away before it was started", dlog.Context{"dir": dir, "cause": ctx.Err().Error()})
			return ctx.Err()
		}
		log.Info(opRunRedundancy, "the daemon's exit came before a measurement was started; nothing was started", dlog.Context{"dir": dir, "cause": err.Error()})
		return sendRedundancyRunnerFailed(stream, exitBeforeStartDetail)
	}
	defer leave()
	run, err := s.deps.TestService.Start(on, testsclient.Spec{Dir: dir, Argv: argv, Env: s.deps.TestServiceEnv,
		Label: w.name + " redundancy", Input: input, UnwatchedBound: testsclient.UnwatchedBound})
	switch {
	case standdown.CutShort(ctx, err):
		log.Info(opRunRedundancy, "a measurement's caller went away as it was started; a run the service started anyway is stopped by its no-watcher bound",
			dlog.Context{"dir": dir, "cause": err.Error()})
		return ctx.Err()
	case cutByRestart(on, err):
		log.Info(opRunRedundancy, "a deploy restarted the test service as a measurement was started; its caller is told to run it again", dlog.Context{"dir": dir, "cause": err.Error()})
		return sendRedundancyRunnerFailed(stream, restartLostDetail)
	case standdown.CutShort(s.life, err):
		log.Info(opRunRedundancy, "the daemon's exit cut a measurement's start; a run the service started anyway is stopped by its no-watcher bound", dlog.Context{"dir": dir, "cause": err.Error()})
		return sendRedundancyRunnerFailed(stream, exitBeforeStartDetail)
	case errors.Is(err, testsclient.ErrUnavailable):
		log.Error(opRunRedundancy, "a measurement could not be started: the test service is unreachable", dlog.Context{"dir": dir, "cause": err.Error()})
		return sendRedundancyError(stream, &zettelv1.RunRedundancyError{Cause: &zettelv1.RunRedundancyError_ServiceUnavailable{
			ServiceUnavailable: &zettelv1.RunRedundancyServiceUnavailable{Detail: err.Error()}}})
	case err != nil:
		log.Error(opRunRedundancy, "a measurement could not be run", dlog.Context{"dir": dir, "cause": err.Error()})
		return sendRedundancyRunnerFailed(stream, fmt.Sprintf("run %s: %v", strings.Join(argv, " "), err))
	}
	log.Info(opRunRedundancy, "started a workspace's measurement on the test service", dlog.Context{"dir": dir, "run": run, "argv": strings.Join(argv, " ")})
	if err := stream.Send(&zettelv1.RunRedundancyResponse{Frame: &zettelv1.RunRedundancyResponse_Started{
		Started: &zettelv1.RunRedundancyStarted{Run: &zettelv1.RedundancyRunId{Value: run}}}}); err != nil {
		log.Info(opRunRedundancy, "a measurement's caller went away before it was told its run; its no-watcher bound stops it",
			dlog.Context{"dir": dir, "run": run, "cause": err.Error()})
		return err
	}
	return s.relayRedundancy(ctx, on, opRunRedundancy, log, run, 1, redundancySink{
		line: func(l *zettelv1.RedundancyRunLine) error {
			return stream.Send(&zettelv1.RunRedundancyResponse{Frame: &zettelv1.RunRedundancyResponse_Line{Line: l}})
		},
		ended: func(e *zettelv1.RedundancyRunEnded) error {
			return stream.Send(&zettelv1.RunRedundancyResponse{Frame: &zettelv1.RunRedundancyResponse_Ended{Ended: e}})
		},
		failure: func(f *zettelv1.RedundancyRunFailure) error {
			return stream.Send(&zettelv1.RunRedundancyResponse{Frame: &zettelv1.RunRedundancyResponse_Failure{Failure: f}})
		},
	})
}

// WatchRedundancy relays a measurement the caller names, from a line.
func (s *server) WatchRedundancy(
	ctx context.Context,
	req *connect.Request[zettelv1.WatchRedundancyRequest],
	stream *connect.ServerStream[zettelv1.WatchRedundancyResponse],
) error {
	sink := redundancySink{
		line: func(l *zettelv1.RedundancyRunLine) error {
			return stream.Send(&zettelv1.WatchRedundancyResponse{Frame: &zettelv1.WatchRedundancyResponse_Line{Line: l}})
		},
		ended: func(e *zettelv1.RedundancyRunEnded) error {
			return stream.Send(&zettelv1.WatchRedundancyResponse{Frame: &zettelv1.WatchRedundancyResponse_Ended{Ended: e}})
		},
		failure: func(f *zettelv1.RedundancyRunFailure) error {
			return stream.Send(&zettelv1.WatchRedundancyResponse{Frame: &zettelv1.WatchRedundancyResponse_Failure{Failure: f}})
		},
	}
	run := req.Msg.GetRun().GetValue()
	if run == "" {
		s.log.Info(opWatchRedundancy, "refused a watch of a measurement that names no run", nil)
		return sink.failure(&zettelv1.RedundancyRunFailure{Detail: "the watch names no run",
			Cause: &zettelv1.RedundancyRunFailure_NoRun{NoRun: &zettelv1.RedundancyRunNoRun{}}})
	}
	// AN EXITING DAEMON DOES NOT TAKE THE WATCH: a caller told it had would
	// count the run as served and ask the same daemon again without end.
	if s.life.Err() != nil {
		f := s.redundancyExitFailure()
		s.log.Info(opWatchRedundancy, "turned a measurement's watcher away: the daemon is exiting and the measurement goes on",
			dlog.Context{"run": run, "why": f.GetDetail()})
		return sink.failure(f)
	}
	// THE CALLER IS TOLD IT REACHED A DAEMON AT ONCE: a run may write nothing
	// for minutes.
	if err := stream.Send(&zettelv1.WatchRedundancyResponse{Frame: &zettelv1.WatchRedundancyResponse_Watching{Watching: &zettelv1.WatchRedundancyWatching{}}}); err != nil {
		s.log.Info(opWatchRedundancy, "a measurement's watcher went away before it was watched", dlog.Context{"run": run, "cause": err.Error()})
		return err
	}
	from := max(req.Msg.GetFromLine(), 1)
	s.log.Info(opWatchRedundancy, "watching a measurement for a caller", dlog.Context{"run": run, "from_line": from})
	on, leave, err := s.onTestService(ctx, run)
	if err != nil {
		if ctx.Err() != nil {
			s.log.Info(opWatchRedundancy, "a measurement's watcher went away while the test service restarted", dlog.Context{"run": run, "cause": ctx.Err().Error()})
			return ctx.Err()
		}
		f := s.redundancyExitFailure()
		s.log.Info(opWatchRedundancy, "the daemon's exit came before a measurement was watched; the measurement goes on", dlog.Context{"run": run, "why": f.GetDetail()})
		return sink.failure(f)
	}
	defer leave()
	return s.relayRedundancy(ctx, on, opWatchRedundancy, s.log, run, from, sink)
}

// restartLostDetail is what a caller is told of a measurement the daemon's own
// restart of the test service ended.
const restartLostDetail = "a deploy restarted the test service, which ended the measurement; run it again"

// exitBeforeStartDetail is what a caller is told of a measurement the daemon's exit
// came before the start of.
const exitBeforeStartDetail = "this daemon is stopping, and started no measurement; run it again"

// onTestService puts RUN on the test service under its restarts' hold
// (merge.Orchestrator.EnterTestService), within CTX and the daemon's life. It
// answers the context the run's start and watch take, and its release.
//
// THE DAEMON'S OWN RESTART OF THE SERVICE IS TOLD, NEVER INFERRED from the error it
// leaves (2026-12-26 02:55:21: a deploy's restart cut a measurement's watch, and
// the daemon recorded its own act as the service being unreachable).
func (s *server) onTestService(ctx context.Context, run string) (context.Context, func(), error) {
	lived, release := ctxend.WithLife(ctx, s.life)
	on, leave, err := s.deps.Merge.EnterTestService(lived, run)
	if err != nil {
		release()
		return nil, nil, err
	}
	return on, func() { leave(); release() }, nil
}

// cutByRestart reports whether ERR is a call a restart of the test service cut, ON
// being the context onTestService answered it.
func cutByRestart(on context.Context, err error) bool {
	return err != nil && errors.Is(context.Cause(on), mergeapi.ErrTestServiceRestart)
}

// relayRedundancy tells SINK run RUN's lines from line FROM on, then its end
// or why the daemon tells no more of it. The run goes on whatever this relay
// does. ON is the context onTestService answered for CTX, the caller's.
func (s *server) relayRedundancy(ctx, on context.Context, op string, log dlog.Logger, run string, from uint64, sink redundancySink) error {
	watchCtx, cancel := context.WithCancel(on)
	defer cancel()
	var sendErr error
	end, err := s.deps.TestService.Watch(watchCtx, run, from, func(n uint64, text string) {
		if sendErr != nil {
			return
		}
		if sendErr = sink.line(&zettelv1.RedundancyRunLine{Number: n, Text: text}); sendErr != nil {
			cancel()
		}
	})
	gone := func(cause error) {
		log.Info(op, "a measurement's caller went away; the measurement goes on until its no-watcher bound",
			dlog.Context{"run": run, "cause": cause.Error()})
	}
	fail := func(f *zettelv1.RedundancyRunFailure) error {
		if err := sink.failure(f); err != nil {
			gone(err)
			return err
		}
		return nil
	}
	switch {
	case sendErr != nil:
		gone(sendErr)
		return sendErr
	case standdown.CutShort(ctx, err):
		gone(ctx.Err())
		return ctx.Err()
	case cutByRestart(on, err):
		log.Info(op, "a deploy's restart of the test service ended a measurement; its caller is told to run it again", dlog.Context{"run": run})
		return fail(&zettelv1.RedundancyRunFailure{Detail: restartLostDetail,
			Cause: &zettelv1.RedundancyRunFailure_Lost{Lost: &zettelv1.RedundancyRunLost{}}})
	case standdown.CutShort(s.life, err):
		// THE DAEMON'S EXIT ENDS THE RELAY, not the run: the caller watches it
		// on whatever daemon serves next.
		f := s.redundancyExitFailure()
		log.Info(op, "the daemon's exit ended a measurement's relay; the measurement goes on", dlog.Context{"run": run, "why": f.GetDetail()})
		return fail(f)
	case errors.Is(err, testsclient.ErrUnknownRun):
		log.Error(op, "a watched measurement is one the test service holds no record of", dlog.Context{"run": run, "cause": err.Error()})
		return fail(&zettelv1.RedundancyRunFailure{Detail: err.Error(),
			Cause: &zettelv1.RedundancyRunFailure_UnknownRun{UnknownRun: &zettelv1.RedundancyRunUnknownRun{}}})
	case errors.Is(err, testsclient.ErrUnavailable):
		log.Error(op, "a measurement could not be watched: the test service is unreachable", dlog.Context{"run": run, "cause": err.Error()})
		return fail(&zettelv1.RedundancyRunFailure{Detail: err.Error(),
			Cause: &zettelv1.RedundancyRunFailure_ServiceUnavailable{ServiceUnavailable: &zettelv1.RedundancyRunServiceUnavailable{}}})
	case err != nil:
		log.Error(op, "a measurement's watch could not be read", dlog.Context{"run": run, "cause": err.Error()})
		return fail(&zettelv1.RedundancyRunFailure{Detail: err.Error(),
			Cause: &zettelv1.RedundancyRunFailure_Unreadable{Unreadable: &zettelv1.RedundancyRunUnreadable{}}})
	case end.Lost:
		log.Error(op, "a measurement was lost by the test service", dlog.Context{"run": run, "cause": end.LostDetail})
		return fail(&zettelv1.RedundancyRunFailure{Detail: end.LostDetail,
			Cause: &zettelv1.RedundancyRunFailure_Lost{Lost: &zettelv1.RedundancyRunLost{}}})
	case end.Unwatched:
		detail := fmt.Sprintf("run %s stood with no watcher for %s and was stopped", run, testsclient.UnwatchedBound)
		log.Error(op, "a measurement was stopped for standing with no watcher", dlog.Context{"run": run, "cause": detail})
		return fail(&zettelv1.RedundancyRunFailure{Detail: detail,
			Cause: &zettelv1.RedundancyRunFailure_Unwatched{Unwatched: &zettelv1.RedundancyRunUnwatched{}}})
	}
	log.Info(op, "a workspace's measurement ended", dlog.Context{"run": run, "exit_code": end.ExitCode, "wall_seconds": end.Wall.Seconds()})
	if err := sink.ended(&zettelv1.RedundancyRunEnded{ExitCode: int32(end.ExitCode)}); err != nil {
		gone(err)
		return err
	}
	return nil
}

// redundancyExitFailure is what an exiting daemon says of a measurement it
// relays no more: a cause its caller follows to the daemon serving next.
func (s *server) redundancyExitFailure() *zettelv1.RedundancyRunFailure {
	if s.deps.SuccessorAddress() != "" {
		return &zettelv1.RedundancyRunFailure{Detail: "this daemon handed over to its successor",
			Cause: &zettelv1.RedundancyRunFailure_TransferringAway{TransferringAway: &zettelv1.RedundancyRunTransferringAway{Address: s.successorForClients()}}}
	}
	return &zettelv1.RedundancyRunFailure{Detail: "this daemon is stopping",
		Cause: &zettelv1.RedundancyRunFailure_DaemonStopping{DaemonStopping: &zettelv1.RedundancyRunDaemonStopping{}}}
}

func sendRedundancyError(stream *connect.ServerStream[zettelv1.RunRedundancyResponse], e *zettelv1.RunRedundancyError) error {
	return stream.Send(&zettelv1.RunRedundancyResponse{Frame: &zettelv1.RunRedundancyResponse_Error{Error: e}})
}

func sendRedundancyRunnerFailed(stream *connect.ServerStream[zettelv1.RunRedundancyResponse], detail string) error {
	return sendRedundancyError(stream, &zettelv1.RunRedundancyError{Cause: &zettelv1.RunRedundancyError_RunnerFailed{
		RunnerFailed: &zettelv1.RunRedundancyRunnerFailed{Detail: detail}}})
}
