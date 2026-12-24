package server

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	testrunv1 "zettel/proto/testrun/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/merge"
)

func aReport() *testrunv1.RedundancyRequest {
	return &testrunv1.RedundancyRequest{Command: &testrunv1.RedundancyRequest_Report{Report: &testrunv1.RedundancyReport{MeasurementFile: "/m.json"}}}
}

// runRedundancy calls RunRedundancy and answers every frame it streamed.
func runRedundancy(t *testing.T, h *harness, req *zettelv1.RunRedundancyRequest) []*zettelv1.RunRedundancyResponse {
	t.Helper()
	stream, err := h.Client.RunRedundancy(context.Background(), connect.NewRequest(req))
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	var frames []*zettelv1.RunRedundancyResponse
	for stream.Receive() {
		frames = append(frames, stream.Msg())
	}
	if err := stream.Err(); err != nil {
		t.Fatalf("stream: %v", err)
	}
	return frames
}

func TestRunRedundancyRelaysTheMeasurementsOutputAndEnd(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ref := testsWorkspace(t, h, testsDeploy)
	h.Tests.lines, h.Tests.exit = []string{"measuring", "wrote report.md"}, 1

	// Act
	frames := runRedundancy(t, h, &zettelv1.RunRedundancyRequest{Workspace: ref, Redundancy: aReport()})

	// Assert
	if len(frames) != 3 || frames[0].GetOutputLine() != "measuring" || frames[1].GetOutputLine() != "wrote report.md" || frames[2].GetEnded().GetExitCode() != 1 {
		t.Fatalf("frames = %v, want both lines and the end with exit 1", frames)
	}
	if !proto.Equal(h.Tests.request, aReport()) || h.Tests.dir != ref.GetDir() {
		t.Fatalf("the runner ran in %s with %v, want the worktree and the request", h.Tests.dir, h.Tests.request)
	}
	want := merge.TestCommandFor(ref.GetDir(), "bin/test-all.sh", "tests")
	if !slices.Equal(h.Tests.argv[:len(want)], want) || h.Tests.argv[len(want)] != "--redundancy" {
		t.Fatalf("argv = %q, want the daemon's marked test command with --redundancy", h.Tests.argv)
	}
}

func TestRunRedundancyRefuses(t *testing.T) {
	cases := []struct {
		name  string
		req   func(h *harness) *zettelv1.RunRedundancyRequest
		check func(*zettelv1.RunRedundancyError) bool
	}{
		{name: "a request naming no command", req: func(h *harness) *zettelv1.RunRedundancyRequest {
			return &zettelv1.RunRedundancyRequest{Workspace: testsWorkspace(t, h, testsDeploy), Redundancy: &testrunv1.RedundancyRequest{}}
		}, check: func(e *zettelv1.RunRedundancyError) bool { return e.GetNoCommand() != nil }},
		{name: "a workspace the daemon does not serve", req: func(h *harness) *zettelv1.RunRedundancyRequest {
			return &zettelv1.RunRedundancyRequest{Workspace: &workspacev1.WorkspaceRef{Id: "ws-nope", Dir: "/nowhere"}, Redundancy: aReport()}
		}, check: func(e *zettelv1.RunRedundancyError) bool { return e.GetUnknownWorkspace() != nil }},
		{name: "a worktree with no deploy config", req: func(h *harness) *zettelv1.RunRedundancyRequest {
			return &zettelv1.RunRedundancyRequest{Workspace: testsWorkspace(t, h, ""), Redundancy: aReport()}
		}, check: func(e *zettelv1.RunRedundancyError) bool {
			return strings.Contains(e.GetRunnerFailed().GetDetail(), "deploy config")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			log := dlog.NewTestLogger()
			h := newHarness(t, func(deps *Deps) { deps.Log = &fakeSurfaces{global: log, workspace: log} })
			req := tc.req(h)

			// Act
			frames := runRedundancy(t, h, req)

			// Assert
			if len(frames) != 1 || !tc.check(frames[0].GetError()) {
				t.Fatalf("frames = %v, want the one refusal", frames)
			}
			if h.Tests.argv != nil {
				t.Fatalf("the runner ran %v for a refused request", h.Tests.argv)
			}
			if _, found := dlog.FindRecord(log.Records(), dlog.RecordQuery{Operation: opRunRedundancy}); !found {
				t.Fatalf("records = %+v, want the refusal recorded", log.Records())
			}
		})
	}
}

func TestRunRedundancyAnswersAMeasurementThatCouldNotRun(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	h := newHarness(t, func(deps *Deps) { deps.Log = &fakeSurfaces{global: log, workspace: log} })
	ref := testsWorkspace(t, h, testsDeploy)
	h.Tests.err = errors.New("exec: no such file")

	// Act
	frames := runRedundancy(t, h, &zettelv1.RunRedundancyRequest{Workspace: ref, Redundancy: aReport()})

	// Assert
	if len(frames) != 1 || !strings.Contains(frames[0].GetError().GetRunnerFailed().GetDetail(), "exec: no such file") {
		t.Fatalf("frames = %v, want runner_failed naming the cause", frames)
	}
	if _, found := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: opRunRedundancy}); !found {
		t.Fatalf("records = %+v, want the failure recorded at error", log.Records())
	}
}

// startedMeasurement starts a measurement that lasts until its context ends,
// under ctx, and answers its stream once its first line arrived.
func startedMeasurement(t *testing.T, ctx context.Context, h *harness) *connect.ServerStreamForClient[zettelv1.RunRedundancyResponse] {
	t.Helper()
	ref := testsWorkspace(t, h, testsDeploy)
	h.Tests.lines, h.Tests.running = []string{"measuring"}, make(chan struct{})
	stream, err := h.Client.RunRedundancy(ctx, connect.NewRequest(&zettelv1.RunRedundancyRequest{Workspace: ref, Redundancy: aReport()}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stream.Close() }) //nolint:errcheck // the stream has ended either way
	if !stream.Receive() || stream.Msg().GetOutputLine() != "measuring" {
		t.Fatalf("first frame = %v (%v), want the measurement's line", stream.Msg(), stream.Err())
	}
	return stream
}

func TestRunRedundancyWhoseCallerLeftIsStoppedWithoutAnError(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	h := newHarness(t, func(deps *Deps) { deps.Log = &fakeSurfaces{global: log, workspace: log} })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startedMeasurement(t, ctx, h)

	// Act: the caller leaves.
	cancel()

	// Assert: the stop is recorded at INFO once the server has seen it.
	query := dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opRunRedundancy, Message: "a measurement's caller went away, so the measurement was stopped"}
	// Bound: the same 2s a test run's departure record is awaited under
	// (runtests_test.go); the fake run ends the instant its context does.
	stopped, endWait := context.WithTimeout(context.Background(), 2*time.Second)
	defer endWait()
	if _, err := log.Await(stopped, query); err != nil {
		t.Fatalf("records = %+v, want the stop at INFO: %v", log.Records(), err)
	}
	if _, found := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError}); found {
		t.Fatalf("records = %+v, want no error for a caller that left", log.Records())
	}
}

func TestRunRedundancyStoppedByTheDaemonsExitSaysWhereItGoes(t *testing.T) {
	cases := []struct {
		name       string
		successor  string
		check      func(*zettelv1.RunRedundancyError) bool
		wantRecord string
	}{
		{name: "a handover names its successor", successor: "127.0.0.1:9999", check: func(e *zettelv1.RunRedundancyError) bool {
			return e.GetTransferringAway().GetAddress() == "127.0.0.1:9999"
		}, wantRecord: "this daemon is exiting for a handover; it stopped a measurement and names its successor"},
		{name: "a stop with no successor says the measurement must be run again", check: func(e *zettelv1.RunRedundancyError) bool {
			return strings.Contains(e.GetRunnerFailed().GetDetail(), "the daemon stopped before the measurement ended")
		}, wantRecord: "this daemon is stopping; it stopped a measurement before its end"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			log := dlog.NewTestLogger()
			h := newHarness(t, func(deps *Deps) {
				deps.Log = &fakeSurfaces{global: log, workspace: log}
				deps.SuccessorAddress = func() string { return tc.successor }
			})
			stream := startedMeasurement(t, context.Background(), h)

			// Act
			if err := h.Server.(*server).Close(); err != nil {
				t.Fatal(err)
			}

			// Assert
			var frames []*zettelv1.RunRedundancyResponse
			for stream.Receive() {
				frames = append(frames, stream.Msg())
			}
			if err := stream.Err(); err != nil {
				t.Fatalf("stream: %v, want an ended stream", err)
			}
			if len(frames) != 1 || !tc.check(frames[0].GetError()) {
				t.Fatalf("frames after the exit = %v, want the one answer naming where the measurement goes", frames)
			}
			if _, found := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opRunRedundancy, Message: tc.wantRecord}); !found {
				t.Fatalf("records = %+v, want %q at info", log.Records(), tc.wantRecord)
			}
			if _, found := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError}); found {
				t.Fatalf("records = %+v, want no error: the exit stopped the measurement on purpose", log.Records())
			}
		})
	}
}
