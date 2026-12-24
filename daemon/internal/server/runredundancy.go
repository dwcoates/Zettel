package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"connectrpc.com/connect"

	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/ctxend"
	"zettel/daemon/internal/daemonaddr"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/merge"
	"zettel/daemon/internal/scriptrunner"
	"zettel/daemon/internal/standdown"
)

// runredundancy.go — RunRedundancy: a `testrun redundancy` measurement, run
// where every test run is, by the daemon.
//
// A MEASUREMENT IS A TEST RUN. It runs every case alone and under every
// mutant, so it goes through the workspace's own test script
// (`bin/test-all.sh --redundancy FILE`) exactly as RunTests does: the
// worktree's own runner, background priority, the git-state net, and the
// daemon's test-run marker. Its output is relayed line by line; its result is
// the tool's measurement.json and report.md under the request's out_dir.

const opRunRedundancy = "daemon.server.run_redundancy"

// RunRedundancy runs one measurement or report from one workspace's worktree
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
	log, dir, script := w.log, w.dir, w.script
	request, err := writeRequest(msg.GetRedundancy(), "zettel-run-redundancy-*.pb")
	if err != nil {
		log.Error(opRunRedundancy, "a measurement's request could not be handed to its runner", dlog.Context{"dir": dir, "cause": err.Error()})
		return sendRedundancyRunnerFailed(stream, err.Error())
	}
	defer os.Remove(request) //nolint:errcheck // a temp file the run is done with
	argv := append(merge.TestCommandFor(dir, script, w.name), "--redundancy", request)
	log.Info(opRunRedundancy, "running a workspace's measurement", dlog.Context{"dir": dir, "argv": strings.Join(argv, " ")})

	// THE DAEMON'S EXIT STOPS THE MEASUREMENT AND SAYS SO, as it does a test
	// run (RunTests), so an exit is never read as the caller leaving.
	runCtx, cancel := ctxend.WithLife(ctx, s.life)
	defer cancel()
	// THE LINES ARRIVE FROM THE RUNNER'S READERS; one send at a time, and a
	// caller gone stops the measurement.
	var mu sync.Mutex
	var sendErr error
	onLine := func(line string) {
		mu.Lock()
		defer mu.Unlock()
		if sendErr != nil {
			return
		}
		if sendErr = stream.Send(&zettelv1.RunRedundancyResponse{Frame: &zettelv1.RunRedundancyResponse_OutputLine{OutputLine: line}}); sendErr != nil {
			log.Info(opRunRedundancy, "a measurement's caller went away; the measurement is stopped", dlog.Context{"dir": dir, "cause": sendErr.Error()})
			cancel()
		}
	}
	result, err := s.deps.Tests.RunLinesWith(runCtx, dir, argv, scriptrunner.Options{}, onLine)
	mu.Lock()
	defer mu.Unlock()
	if sendErr != nil {
		return sendErr
	}
	switch {
	case standdown.CutShort(ctx, err):
		// THE CALLER LEFT (its command was stopped, or its session ended),
		// which cancels the measurement and kills its script: stopped as
		// asked, no failure of the runner's (2026-12-23: seven measurements
		// whose agents stopped their background command were ERRORs).
		log.Info(opRunRedundancy, "a measurement's caller went away, so the measurement was stopped", dlog.Context{"dir": dir, "cause": err.Error()})
		return ctx.Err()
	case standdown.CutShort(s.life, err):
		return s.answerMeasurementCutByExit(log, stream, dir)
	case err != nil:
		log.Error(opRunRedundancy, "a measurement could not be run", dlog.Context{"dir": dir, "cause": err.Error()})
		return sendRedundancyRunnerFailed(stream, fmt.Sprintf("run %s: %v", strings.Join(argv, " "), err))
	}
	log.Info(opRunRedundancy, "a workspace's measurement ended", dlog.Context{"dir": dir, "exit_code": result.ExitCode, "wall_seconds": result.Wall.Seconds()})
	return stream.Send(&zettelv1.RunRedundancyResponse{Frame: &zettelv1.RunRedundancyResponse_Ended{Ended: &zettelv1.RunRedundancyEnded{ExitCode: int32(result.ExitCode)}}})
}

// answerMeasurementCutByExit ends the stream of a measurement this daemon's
// exit stopped: handed to the successor that serves its workspace next, or the
// runner's failure when none does.
func (s *server) answerMeasurementCutByExit(log dlog.Logger, stream *connect.ServerStream[zettelv1.RunRedundancyResponse], dir string) error {
	if successor := s.deps.SuccessorAddress(); successor != "" {
		log.Info(opRunRedundancy, "this daemon is exiting for a handover; it stopped a measurement and names its successor", dlog.Context{"dir": dir, "successor": successor})
		return sendRedundancyError(stream, &zettelv1.RunRedundancyError{Cause: &zettelv1.RunRedundancyError_TransferringAway{TransferringAway: &zettelv1.RunRedundancyTransferringAway{Address: daemonaddr.ClientAddress(s.deps.SharedAddress(), successor)}}})
	}
	log.Info(opRunRedundancy, "this daemon is stopping; it stopped a measurement before its end", dlog.Context{"dir": dir})
	return sendRedundancyRunnerFailed(stream, "the daemon stopped before the measurement ended, and no successor serves; run it again once the daemon is back")
}

func sendRedundancyError(stream *connect.ServerStream[zettelv1.RunRedundancyResponse], e *zettelv1.RunRedundancyError) error {
	return stream.Send(&zettelv1.RunRedundancyResponse{Frame: &zettelv1.RunRedundancyResponse_Error{Error: e}})
}

func sendRedundancyRunnerFailed(stream *connect.ServerStream[zettelv1.RunRedundancyResponse], detail string) error {
	return sendRedundancyError(stream, &zettelv1.RunRedundancyError{Cause: &zettelv1.RunRedundancyError_RunnerFailed{
		RunnerFailed: &zettelv1.RunRedundancyRunnerFailed{Detail: detail}}})
}
