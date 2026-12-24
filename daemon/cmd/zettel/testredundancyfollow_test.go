package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/testsclient"
)

func TestTestRedundancyPrintsTheOutputAndExitsByTheEnd(t *testing.T) {
	refusal := func(e *zettelv1.RunRedundancyError) []*zettelv1.RunRedundancyResponse {
		return []*zettelv1.RunRedundancyResponse{{Frame: &zettelv1.RunRedundancyResponse_Error{Error: e}}}
	}
	failed := func(f *zettelv1.RedundancyRunFailure) []*zettelv1.RunRedundancyResponse {
		f.Detail = "why it failed"
		return []*zettelv1.RunRedundancyResponse{startedAs("r1"), runFailed(f)}
	}
	cases := []struct {
		name    string
		frames  []*zettelv1.RunRedundancyResponse
		want    int
		wantOut string
		wantErr string
	}{
		{name: "a measurement that succeeded", frames: []*zettelv1.RunRedundancyResponse{startedAs("r1"), ran(1, "measuring"), endedWith(0)}, want: exitSuccess, wantOut: "measuring\n", wantErr: "run r1 on the tests service"},
		{name: "a measurement that failed", frames: []*zettelv1.RunRedundancyResponse{startedAs("r1"), ran(1, "boom"), endedWith(1)}, want: exitTestsFailed, wantOut: "boom\n", wantErr: "the measurement exited 1"},
		{name: "a refusal", frames: refusal(&zettelv1.RunRedundancyError{Cause: &zettelv1.RunRedundancyError_NoCommand{NoCommand: &zettelv1.RunRedundancyNoCommand{}}}), want: exitRefused, wantOut: "noCommand"},
		{name: "a runner that could not start", frames: refusal(&zettelv1.RunRedundancyError{Cause: &zettelv1.RunRedundancyError_RunnerFailed{RunnerFailed: &zettelv1.RunRedundancyRunnerFailed{Detail: "x"}}}), want: exitFailure, wantOut: "runnerFailed"},
		{name: "a tests service a start cannot reach", frames: refusal(&zettelv1.RunRedundancyError{Cause: &zettelv1.RunRedundancyError_ServiceUnavailable{ServiceUnavailable: &zettelv1.RunRedundancyServiceUnavailable{Detail: "x"}}}), want: exitFailure, wantOut: "serviceUnavailable"},
		{name: "a run the service does not know", frames: failed(&zettelv1.RedundancyRunFailure{Cause: &zettelv1.RedundancyRunFailure_UnknownRun{UnknownRun: &zettelv1.RedundancyRunUnknownRun{}}}), want: exitFailure, wantErr: "why it failed"},
		{name: "a run the service lost", frames: failed(&zettelv1.RedundancyRunFailure{Cause: &zettelv1.RedundancyRunFailure_Lost{Lost: &zettelv1.RedundancyRunLost{}}}), want: exitFailure, wantErr: "why it failed"},
		{name: "a run stopped for going unwatched", frames: failed(&zettelv1.RedundancyRunFailure{Cause: &zettelv1.RedundancyRunFailure_Unwatched{Unwatched: &zettelv1.RedundancyRunUnwatched{}}}), want: exitFailure, wantErr: "why it failed"},
		{name: "a failure this build does not name", frames: failed(&zettelv1.RedundancyRunFailure{}), want: exitFailure, wantErr: "why it failed"},
		{name: "a line out of its turn", frames: []*zettelv1.RunRedundancyResponse{startedAs("r1"), ran(2, "late"), endedWith(0)}, want: exitFailure, wantErr: "line 2 of the measurement arrived where line 1 was due"},
		{name: "a frame this build does not know", frames: []*zettelv1.RunRedundancyResponse{{}}, want: exitFailure, wantErr: "does not know"},
		{name: "a stream that ends before its run is named", frames: nil, want: exitFailure, wantErr: "it is not started again"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			daemon := &redundancyDaemon{frames: tc.frames}

			// Act
			code, out, errOut := runRedundancyCLI(t, daemon, "report", "-in", "/m.json")

			// Assert
			if code != tc.want || !strings.Contains(out, tc.wantOut) || !strings.Contains(errOut, tc.wantErr) || daemon.starts != 1 || len(daemon.watched) != 0 {
				t.Fatalf("exit %d, stdout %q, stderr %q, %d starts, watches %v; want %d with %q and %q", code, out, errOut, daemon.starts, daemon.watched, tc.want, tc.wantOut, tc.wantErr)
			}
		})
	}
}

func TestTestRedundancyFollowsARunAcrossDaemons(t *testing.T) {
	cut := connect.NewError(connect.CodeUnavailable, errors.New("GOAWAY"))
	first := []*zettelv1.RunRedundancyResponse{startedAs("r1"), ran(1, "a"), ran(2, "b")}
	rest := redundancyWatch{frames: []*zettelv1.WatchRedundancyResponse{watching(), watchedLine(3, "c"), watchedEnd(0)}}
	cases := []struct {
		name    string
		frames  []*zettelv1.RunRedundancyResponse
		cut     error
		watches []redundancyWatch
		from    []uint64
		want    int
		wantErr string
	}{
		{name: "a stream cut mid-run", frames: first, cut: cut, watches: []redundancyWatch{rest}, from: []uint64{3}, want: exitSuccess},
		{name: "a stream that ends before the run's end", frames: first, watches: []redundancyWatch{rest}, from: []uint64{3}, want: exitSuccess},
		{name: "a daemon handing over", frames: append(slices.Clone(first), runFailed(handingOver())), watches: []redundancyWatch{rest}, from: []uint64{3}, want: exitSuccess},
		{name: "a daemon stopping", frames: append(slices.Clone(first), runFailed(&zettelv1.RedundancyRunFailure{Detail: "stopping",
			Cause: &zettelv1.RedundancyRunFailure_DaemonStopping{DaemonStopping: &zettelv1.RedundancyRunDaemonStopping{}}})), watches: []redundancyWatch{rest}, from: []uint64{3}, want: exitSuccess},
		{name: "a watch cut in its turn, and one handed over", frames: []*zettelv1.RunRedundancyResponse{startedAs("r1"), ran(1, "a")}, cut: cut,
			watches: []redundancyWatch{
				{frames: []*zettelv1.WatchRedundancyResponse{watching(), watchedLine(2, "b")}, cut: cut},
				{frames: []*zettelv1.WatchRedundancyResponse{watching(), watchFailed(handingOver())}},
				rest,
			}, from: []uint64{2, 3, 3}, want: exitSuccess},
		{name: "a tests service the first stream could not reach", frames: append(slices.Clone(first), runFailed(unreachableService())), watches: []redundancyWatch{rest}, from: []uint64{3}, want: exitSuccess},
		{name: "a tests service a watch could not reach", frames: first, cut: cut,
			watches: []redundancyWatch{{frames: []*zettelv1.WatchRedundancyResponse{watching(), watchFailed(unreachableService())}}, rest}, from: []uint64{3, 3}, want: exitSuccess},
		{name: "a tests service lost after a watch that stood past the bound", frames: first, cut: cut,
			watches: []redundancyWatch{
				{stand: func(c *followClock) { c.advance(testsclient.UnwatchedBound) }, frames: []*zettelv1.WatchRedundancyResponse{watching(), watchFailed(unreachableService())}},
				rest,
			}, from: []uint64{3, 3}, want: exitSuccess},
		{name: "a tests service lost after a watch that told a line", frames: []*zettelv1.RunRedundancyResponse{startedAs("r1"), ran(1, "a")}, cut: cut,
			watches: []redundancyWatch{
				{stand: func(c *followClock) { c.advance(testsclient.UnwatchedBound - redundancyRetryPause) },
					frames: []*zettelv1.WatchRedundancyResponse{watching(), watchedLine(2, "b"), watchFailed(unreachableService())}},
				rest,
			}, from: []uint64{2, 3}, want: exitSuccess},
		{name: "a followed run that failed", frames: first, cut: cut,
			watches: []redundancyWatch{{frames: []*zettelv1.WatchRedundancyResponse{watching(), watchedLine(3, "c"), watchedEnd(1)}}}, from: []uint64{3}, want: exitTestsFailed, wantErr: "the measurement exited 1"},
		{name: "a followed run the service no longer knows", frames: first, cut: cut,
			watches: []redundancyWatch{{frames: []*zettelv1.WatchRedundancyResponse{watching(), watchedLine(3, "c"),
				watchFailed(&zettelv1.RedundancyRunFailure{Detail: "no record of it", Cause: &zettelv1.RedundancyRunFailure_UnknownRun{UnknownRun: &zettelv1.RedundancyRunUnknownRun{}}})}}},
			from: []uint64{3}, want: exitFailure, wantErr: "no record of it"},
		{name: "a followed line repeated", frames: first, cut: cut,
			watches: []redundancyWatch{{frames: []*zettelv1.WatchRedundancyResponse{watching(), watchedLine(2, "b")}}}, from: []uint64{3}, want: exitFailure, wantErr: "where line 3 was due"},
		{name: "a followed frame this build does not know", frames: first, cut: cut,
			watches: []redundancyWatch{{frames: []*zettelv1.WatchRedundancyResponse{watching(), {}}}}, from: []uint64{3}, want: exitFailure, wantErr: "does not know"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			daemon := &redundancyDaemon{frames: tc.frames, cut: tc.cut, watches: tc.watches}

			// Act
			code, out, errOut := runRedundancyCLI(t, daemon, "report", "-in", "/m.json")

			// Assert
			var from []uint64
			for _, w := range daemon.watched {
				if w.GetRun().GetValue() != "r1" {
					t.Fatalf("watched %v, want run r1", w)
				}
				from = append(from, w.GetFromLine())
			}
			wantOut := "a\nb\nc\n"
			if tc.name == "a followed line repeated" || tc.name == "a followed frame this build does not know" {
				wantOut = "a\nb\n"
			}
			if code != tc.want || out != wantOut || !strings.Contains(errOut, tc.wantErr) || !slices.Equal(from, tc.from) || daemon.starts != 1 {
				t.Fatalf("exit %d, stdout %q, stderr %q, watched from %v, %d starts; want %d from %v", code, out, errOut, from, daemon.starts, tc.want, tc.from)
			}
		})
	}
}

func TestTestRedundancyGivesUpOnceNoDaemonServedTheRunForItsBound(t *testing.T) {
	// Arrange: no daemon serves after the measurement's stream breaks.
	daemon := &redundancyDaemon{frames: []*zettelv1.RunRedundancyResponse{startedAs("r1")}}
	clock := &followClock{}

	// Act
	code, _, errOut := runRedundancyFollow(t, context.Background(), daemon, clock,
		func() (string, error) { return "", errors.New("no daemon is serving") }, "report", "-in", "/m.json")

	// Assert
	if code != exitFailure || !strings.Contains(errOut, "run r1 could not be watched again within 30s") || !strings.Contains(errOut, "no daemon is serving") {
		t.Fatalf("exit %d, stderr %q; want it given up naming why", code, errOut)
	}
	if waited := clock.Now().Sub(time.Time{}); waited != testsclient.UnwatchedBound {
		t.Fatalf("tried for %s, want %s", waited, testsclient.UnwatchedBound)
	}
}

func TestTestRedundancyGivesUpOnATestsServiceThatStaysUnreachable(t *testing.T) {
	// Arrange: every watch is taken, and none reaches the service.
	daemon := &redundancyDaemon{frames: []*zettelv1.RunRedundancyResponse{startedAs("r1")},
		always: &redundancyWatch{frames: []*zettelv1.WatchRedundancyResponse{watching(), watchFailed(unreachableService())}}}
	clock := &followClock{}

	// Act
	code, _, errOut := runRedundancyFollow(t, context.Background(), daemon, clock, nil, "report", "-in", "/m.json")

	// Assert
	want := int(testsclient.UnwatchedBound/redundancyRetryPause) - 1
	if code != exitFailure || !strings.Contains(errOut, "run r1 could not be watched again within 30s") ||
		!strings.Contains(errOut, "the test service is unavailable") || len(daemon.watched) != want {
		t.Fatalf("exit %d, stderr %q, %d watches; want it given up after %d", code, errOut, len(daemon.watched), want)
	}
	if waited := clock.Now().Sub(time.Time{}); waited != testsclient.UnwatchedBound {
		t.Fatalf("tried for %s, want %s", waited, testsclient.UnwatchedBound)
	}
}

func TestTestRedundancyEndsAWatchNoDaemonAnswersWithinItsBound(t *testing.T) {
	// Arrange: a daemon takes the watch and never answers it.
	clock := &followClock{}
	daemon := &redundancyDaemon{frames: []*zettelv1.RunRedundancyResponse{startedAs("r1")},
		watches: []redundancyWatch{{hang: clock.expire}}}

	// Act
	code, _, errOut := runRedundancyFollow(t, context.Background(), daemon, clock, nil, "report", "-in", "/m.json")

	// Assert
	if code != exitFailure || !strings.Contains(errOut, "run r1 could not be watched again") || len(daemon.watched) != 1 {
		t.Fatalf("exit %d, stderr %q, watches %v; want the attempt ended and the run given up", code, errOut, daemon.watched)
	}
}

func TestTestRedundancyEndedWhileItWaitsStopsFollowing(t *testing.T) {
	// Arrange
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	daemon := &redundancyDaemon{frames: []*zettelv1.RunRedundancyResponse{startedAs("r1")}}

	// Act
	code, _, errOut := runRedundancyFollow(t, ctx, daemon, &followClock{onPause: cancel}, nil, "report", "-in", "/m.json")

	// Assert
	if code != exitFailure || !strings.Contains(errOut, "stopped following run r1") || len(daemon.watched) != 0 {
		t.Fatalf("exit %d, stderr %q, watches %v; want the follow ended", code, errOut, daemon.watched)
	}
}

func TestPauseForWaitsItsDurationOrItsContext(t *testing.T) {
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	cases := []struct {
		name string
		ctx  context.Context
		d    time.Duration
		want error
	}{
		{name: "its duration passing", ctx: context.Background()},
		{name: "its context ending first", ctx: ended, d: time.Hour, want: context.Canceled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			err := pauseFor(tc.ctx, tc.d)

			// Assert
			if !errors.Is(err, tc.want) {
				t.Fatalf("pauseFor = %v, want %v", err, tc.want)
			}
		})
	}
}
