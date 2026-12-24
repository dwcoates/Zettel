package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/testsclient"
)

// testredundancyfollow.go — following one measurement to its end, across the
// daemons that serve while it runs.
//
// A MEASUREMENT OUTLIVES ITS DAEMON: it runs on the tests service, and every
// daemon relays it. When a stream ends before the run's end (a deploy cut it,
// the daemon said it was handing over or stopping, or it could not reach the
// service) the command watches the same run from the line after the last it
// printed, on whatever daemon serves now, so every line is printed exactly
// once. It never starts one again. It gives up once the run has not been
// served for testsclient.UnwatchedBound, by when the service has stopped it.

// redundancyRetryPause is the wait before each attempt to watch the run again:
// small beside a handover (p99 12.6s, testsclient.UnwatchedBound), so it adds
// little to one, and long enough that a tests service that is down costs the
// daemon at most one record a second.
const redundancyRetryPause = time.Second

// redundancyFollow is one measurement being followed.
type redundancyFollow struct {
	c *cliCall
	// run is the measurement's run, "" until a daemon names it; next is the
	// number of the line due.
	run  string
	next uint64
}

// streamRedundancy starts one measurement and follows it to its end.
func streamRedundancy(c *cliCall, stateDir string, req *zettelv1.RunRedundancyRequest) int {
	stream, err := openDaemonStream(c.ctx, c.client.RunRedundancy, req)
	if errors.Is(err, errDryRun) {
		return exitSuccess
	}
	if err != nil {
		c.failed("the daemon failed the call: %v", err)
		return exitFailure
	}
	defer stream.Close() //nolint:errcheck // the stream has ended either way
	f := &redundancyFollow{c: c, next: 1}
	why := ""
read:
	for stream.Receive() {
		frame := stream.Msg()
		switch frame.GetFrame().(type) {
		case *zettelv1.RunRedundancyResponse_Error:
			return f.refused(frame)
		case *zettelv1.RunRedundancyResponse_Started:
			f.run = frame.GetStarted().GetRun().GetValue()
			c.noted("the measurement is run %s on the tests service", f.run)
		case *zettelv1.RunRedundancyResponse_Line:
			if !f.line(frame.GetLine()) {
				return exitFailure
			}
		case *zettelv1.RunRedundancyResponse_Ended:
			return f.ended(frame.GetEnded())
		case *zettelv1.RunRedundancyResponse_Failure:
			if code, done := f.failure(frame.GetFailure()); done {
				return code
			}
			why = frame.GetFailure().GetDetail()
			break read
		default:
			return f.unknownFrame(frame.String())
		}
	}
	if why == "" {
		why = streamEnd(stream.Err())
	}
	if f.run == "" {
		c.failed("%s before the daemon named the measurement's run; it is not started again", why)
		return exitFailure
	}
	return f.follow(stateDir, why)
}

// follow watches the run on whatever daemon serves now, until it ends. WHY
// is why the last watch of it ended.
func (f *redundancyFollow) follow(stateDir, why string) int {
	for {
		f.c.noted("%s; watching run %s again from line %d", why, f.run, f.next)
		deadline := f.c.deps.now().Add(testsclient.UnwatchedBound)
		for reached := false; !reached; {
			if err := f.c.deps.pause(f.c.ctx, redundancyRetryPause); err != nil {
				f.c.failed("stopped following run %s: %v", f.run, err)
				return exitFailure
			}
			remaining := deadline.Sub(f.c.deps.now())
			if remaining <= 0 {
				f.c.failed("run %s could not be watched again within %s, by when the tests service has stopped it: %s", f.run, testsclient.UnwatchedBound, why)
				return exitFailure
			}
			var code int
			var done bool
			code, done, reached, why = f.watch(stateDir, remaining)
			if done {
				return code
			}
		}
	}
}

// watch is one attempt to watch the run. DONE reports that the command is
// over, with CODE; otherwise REACHED reports that the run was served, and WHY
// why the watch ended. An attempt no daemon takes WITHIN that long is ended.
func (f *redundancyFollow) watch(stateDir string, within time.Duration) (code int, done, reached bool, why string) {
	address, err := f.c.deps.address(stateDir)
	if err != nil {
		return 0, false, false, err.Error()
	}
	f.c.dialAddress(address)
	ctx, cancel := context.WithCancel(f.c.ctx)
	defer cancel()
	answered := f.c.deps.after(within, cancel)
	defer answered()
	asked, taken := f.next, f.c.deps.now()
	stream, err := openDaemonStream(ctx, f.c.client.WatchRedundancy,
		&zettelv1.WatchRedundancyRequest{Run: &zettelv1.RedundancyRunId{Value: f.run}, FromLine: asked})
	if err != nil {
		return 0, false, false, streamEnd(err)
	}
	defer stream.Close() //nolint:errcheck // the stream has ended either way
	for stream.Receive() {
		frame := stream.Msg()
		switch frame.GetFrame().(type) {
		case *zettelv1.WatchRedundancyResponse_Watching:
			// THE RUN MAY WRITE NOTHING FOR MINUTES: the watch has no bound
			// once a daemon took it.
			answered()
			reached = true
		case *zettelv1.WatchRedundancyResponse_Line:
			if !f.line(frame.GetLine()) {
				return exitFailure, true, reached, ""
			}
		case *zettelv1.WatchRedundancyResponse_Ended:
			return f.ended(frame.GetEnded()), true, reached, ""
		case *zettelv1.WatchRedundancyResponse_Failure:
			if code, done := f.failure(frame.GetFailure()); done {
				return code, true, reached, ""
			}
			// A DAEMON TAKES A WATCH BEFORE IT ASKS THE SERVICE, so an
			// unreachable service proves the run was served only by a line, or
			// by a watch that stood longer than any attempt to reach it.
			if frame.GetFailure().GetServiceUnavailable() != nil {
				reached = f.next > asked || f.c.deps.now().Sub(taken) >= testsclient.UnwatchedBound
			}
			return 0, false, reached, frame.GetFailure().GetDetail()
		default:
			return f.unknownFrame(frame.String()), true, reached, ""
		}
	}
	return 0, false, reached, streamEnd(stream.Err())
}

// pauseFor waits D, or answers ctx's error once it ends first.
func pauseFor(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// line prints the line due; any other number is a daemon not keeping the
// protocol, and ends the command.
func (f *redundancyFollow) line(l *zettelv1.RedundancyRunLine) bool {
	if l.GetNumber() != f.next {
		return f.c.failed("line %d of the measurement arrived where line %d was due", l.GetNumber(), f.next)
	}
	f.next++
	fmt.Fprintln(f.c.out, l.GetText())
	return true
}

// ended is the command's exit for the run's.
func (f *redundancyFollow) ended(e *zettelv1.RedundancyRunEnded) int {
	if e.GetExitCode() != 0 {
		f.c.failed("the measurement exited %d", e.GetExitCode())
		return exitTestsFailed
	}
	return exitSuccess
}

// failure answers a daemon's account of why it tells no more of the run. DONE
// is false when another watch can tell the rest: by the daemon serving next, or
// once the tests service answers again (a restarted one says the run is lost).
func (f *redundancyFollow) failure(fail *zettelv1.RedundancyRunFailure) (code int, done bool) {
	switch fail.GetCause().(type) {
	case *zettelv1.RedundancyRunFailure_TransferringAway, *zettelv1.RedundancyRunFailure_DaemonStopping,
		*zettelv1.RedundancyRunFailure_ServiceUnavailable:
		return 0, false
	}
	f.c.failed("the measurement failed: %s", fail.GetDetail())
	return exitFailure, true
}

// refused prints the daemon's refusal to start the measurement.
func (f *redundancyFollow) refused(frame *zettelv1.RunRedundancyResponse) int {
	text, _ := protojson.Marshal(frame) //nolint:errcheck // a generated message always renders
	fmt.Fprintln(f.c.out, string(text))
	switch frame.GetError().GetCause().(type) {
	case *zettelv1.RunRedundancyError_RunnerFailed, *zettelv1.RunRedundancyError_ServiceUnavailable:
		return exitFailure
	}
	return exitRefused
}

// unknownFrame ends the command on a frame this build does not know.
func (f *redundancyFollow) unknownFrame(frame string) int {
	f.c.failed("the daemon sent a frame this command does not know (its build differs from this one): %q", frame)
	return exitFailure
}

// streamEnd says how a stream that ended before the run's end did.
func streamEnd(err error) string {
	if err == nil || errors.Is(err, io.EOF) {
		return "the measurement's stream ended before the run's end"
	}
	return "the measurement's stream broke: " + err.Error()
}
