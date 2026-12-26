package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/mergeapi"
	testrunv1 "zettel/proto/testrun/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/testsclient"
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

// fakeRedundancyTests is the tests service: it starts run, or answers
// startErr, and a watch tells lines from the line asked for, then answers end
// and watchErr. onWatch, when set, runs inside the watch in their place, with
// the watch's context.
type fakeRedundancyTests struct {
	mu       sync.Mutex
	run      string
	startErr error
	lines    []string
	end      testsclient.End
	watchErr error
	onStart  func(ctx context.Context) error
	onWatch  func(ctx context.Context, onLine func(uint64, string)) (testsclient.End, error)
	started  []testsclient.Spec
	watched  []watchedRun
}

type watchedRun struct {
	run  string
	from uint64
}

func (f *fakeRedundancyTests) Start(ctx context.Context, spec testsclient.Spec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = append(f.started, spec)
	if f.onStart != nil {
		return "", f.onStart(ctx)
	}
	if f.startErr != nil {
		return "", f.startErr
	}
	return f.run, nil
}

func (f *fakeRedundancyTests) Watch(ctx context.Context, run string, from uint64, onLine func(uint64, string)) (testsclient.End, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.watched = append(f.watched, watchedRun{run: run, from: from})
	if f.onWatch != nil {
		return f.onWatch(ctx, onLine)
	}
	for i := int(from) - 1; i < len(f.lines); i++ {
		onLine(uint64(i+1), f.lines[i])
	}
	return f.end, f.watchErr
}

// watchRedundancy calls WatchRedundancy and answers every frame it streamed.
func watchRedundancy(t *testing.T, h *harness, req *zettelv1.WatchRedundancyRequest) []*zettelv1.WatchRedundancyResponse {
	t.Helper()
	stream, err := h.Client.WatchRedundancy(context.Background(), connect.NewRequest(req))
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	var frames []*zettelv1.WatchRedundancyResponse
	for stream.Receive() {
		frames = append(frames, stream.Msg())
	}
	if err := stream.Err(); err != nil {
		t.Fatalf("stream: %v", err)
	}
	return frames
}

// loggedHarness is a harness whose every record lands on one test logger.
func loggedHarness(t *testing.T, opts ...option) (*harness, *dlog.TestLogger) {
	t.Helper()
	log := dlog.NewTestLogger()
	opts = append(opts, logsInto(log))
	return newHarness(t, opts...), log
}

func recorded(t *testing.T, log *dlog.TestLogger, level, operation string) {
	t.Helper()
	if _, found := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: level, Operation: operation}); !found {
		t.Fatalf("records = %+v, want one at %s under %s", log.Records(), level, operation)
	}
}

func TestRunRedundancyStartsTheMeasurementThenRelaysItsWatch(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ref := testsWorkspace(t, h, testsDeploy)
	h.TestService.lines = []string{"measuring", "wrote report.md"}
	h.TestService.end = testsclient.End{ExitCode: 1}

	// Act
	frames := runRedundancy(t, h, &zettelv1.RunRedundancyRequest{Workspace: ref, Redundancy: aReport()})

	// Assert
	if len(frames) != 4 || frames[0].GetStarted().GetRun().GetValue() != "r1" ||
		frames[1].GetLine().GetNumber() != 1 || frames[1].GetLine().GetText() != "measuring" ||
		frames[2].GetLine().GetNumber() != 2 || frames[2].GetLine().GetText() != "wrote report.md" ||
		frames[3].GetEnded().GetExitCode() != 1 {
		t.Fatalf("frames = %v, want the run named, both numbered lines and the end with exit 1", frames)
	}
	if !slices.Equal(h.TestService.watched, []watchedRun{{run: "r1", from: 1}}) {
		t.Fatalf("watched %v, want the started run from its first line", h.TestService.watched)
	}
	spec := h.TestService.started[0]
	want := append(mergeapi.TestCommandFor(ref.GetDir(), "bin/test-all.sh", "tests"), "--redundancy")
	input := &testrunv1.RedundancyRequest{}
	if err := proto.Unmarshal(spec.Input, input); err != nil || !proto.Equal(input, aReport()) {
		t.Fatalf("input = (%v, %v), want the request", input, err)
	}
	if spec.Dir != ref.GetDir() || !slices.Equal(spec.Argv, want) || !slices.Equal(spec.Env, []string{"PATH=/gate/bin"}) ||
		spec.Label != "tests redundancy" || spec.UnwatchedBound != testsclient.UnwatchedBound {
		t.Fatalf("spec = %+v, want the daemon's marked test command in the worktree with a no-watcher bound", spec)
	}
}

func TestRunRedundancyAnswersAStartThatFailed(t *testing.T) {
	cases := []struct {
		name  string
		err   error
		check func(*zettelv1.RunRedundancyError) bool
	}{
		{name: "a tests service that cannot be reached", err: fmt.Errorf("%w: dial", testsclient.ErrUnavailable),
			check: func(e *zettelv1.RunRedundancyError) bool {
				return strings.Contains(e.GetServiceUnavailable().GetDetail(), "dial")
			}},
		{name: "a start the service refuses", err: &testsclient.RefusedError{RPC: "StartRun", Kind: "unstartable", Detail: "no such file"},
			check: func(e *zettelv1.RunRedundancyError) bool {
				return strings.Contains(e.GetRunnerFailed().GetDetail(), "no such file")
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h, log := loggedHarness(t)
			ref := testsWorkspace(t, h, testsDeploy)
			h.TestService.startErr = tc.err

			// Act
			frames := runRedundancy(t, h, &zettelv1.RunRedundancyRequest{Workspace: ref, Redundancy: aReport()})

			// Assert
			if len(frames) != 1 || !tc.check(frames[0].GetError()) || len(h.TestService.watched) != 0 {
				t.Fatalf("frames = %v, watched %v; want the one error and nothing watched", frames, h.TestService.watched)
			}
			recorded(t, log, "error", opRunRedundancy)
		})
	}
}

func TestWatchRedundancyRelaysANamedRunFromALine(t *testing.T) {
	cases := []struct {
		name  string
		from  uint64
		lines []string
	}{
		{name: "from the line asked", from: 2, lines: []string{"b", "c"}},
		{name: "from the first line when none is asked", lines: []string{"a", "b", "c"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.TestService.lines = []string{"a", "b", "c"}

			// Act
			frames := watchRedundancy(t, h, &zettelv1.WatchRedundancyRequest{Run: &zettelv1.RedundancyRunId{Value: "r9"}, FromLine: tc.from})

			// Assert
			if len(frames) != len(tc.lines)+2 || frames[0].GetWatching() == nil || frames[len(frames)-1].GetEnded() == nil {
				t.Fatalf("frames = %v, want watching, the lines and the end", frames)
			}
			for i, want := range tc.lines {
				if frames[i+1].GetLine().GetText() != want {
					t.Fatalf("frames = %v, want lines %v", frames, tc.lines)
				}
			}
			if h.TestService.watched[0] != (watchedRun{run: "r9", from: max(tc.from, 1)}) || len(h.TestService.started) != 0 {
				t.Fatalf("watched %v, started %v; want run r9 watched and nothing started", h.TestService.watched, h.TestService.started)
			}
		})
	}
}

func TestWatchRedundancySaysWhyItTellsNoMoreOfARun(t *testing.T) {
	cases := []struct {
		name   string
		end    testsclient.End
		err    error
		check  func(*zettelv1.RedundancyRunFailure) bool
		detail string
	}{
		{name: "a run the service does not know", err: fmt.Errorf("%w: r9", testsclient.ErrUnknownRun),
			check: func(f *zettelv1.RedundancyRunFailure) bool { return f.GetUnknownRun() != nil }, detail: "holds no such run"},
		{name: "a run the service lost", end: testsclient.End{Lost: true, LostDetail: "the service stopped"},
			check: func(f *zettelv1.RedundancyRunFailure) bool { return f.GetLost() != nil }, detail: "the service stopped"},
		{name: "a run stopped for going unwatched", end: testsclient.End{Unwatched: true, ExitCode: -1},
			check: func(f *zettelv1.RedundancyRunFailure) bool { return f.GetUnwatched() != nil }, detail: "no watcher for 30s"},
		{name: "a tests service that cannot be reached", err: fmt.Errorf("%w: dial", testsclient.ErrUnavailable),
			check: func(f *zettelv1.RedundancyRunFailure) bool { return f.GetServiceUnavailable() != nil }, detail: "dial"},
		{name: "a watch the service refuses", err: &testsclient.RefusedError{RPC: "WatchRun", Kind: "storage_failure", Detail: "disk"},
			check: func(f *zettelv1.RedundancyRunFailure) bool { return f.GetUnreadable() != nil }, detail: "disk"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h, log := loggedHarness(t)
			h.TestService.end, h.TestService.watchErr = tc.end, tc.err

			// Act
			frames := watchRedundancy(t, h, &zettelv1.WatchRedundancyRequest{Run: &zettelv1.RedundancyRunId{Value: "r9"}})

			// Assert
			if len(frames) != 2 || !tc.check(frames[1].GetFailure()) || !strings.Contains(frames[1].GetFailure().GetDetail(), tc.detail) {
				t.Fatalf("frames = %v, want the failure saying %q", frames, tc.detail)
			}
			recorded(t, log, "error", opWatchRedundancy)
		})
	}
}

func TestAnExitingDaemonTurnsAWatchAwayBeforeTakingIt(t *testing.T) {
	cases := []struct {
		name      string
		successor string
		check     func(*zettelv1.RedundancyRunFailure) bool
	}{
		{name: "handed over to a successor", successor: "127.0.0.1:9999",
			check: func(f *zettelv1.RedundancyRunFailure) bool {
				return f.GetTransferringAway().GetAddress() == "127.0.0.1:9999"
			}},
		{name: "stopping with no successor",
			check: func(f *zettelv1.RedundancyRunFailure) bool { return f.GetDaemonStopping() != nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h, log := loggedHarness(t, func(deps *Deps) { deps.SuccessorAddress = func() string { return tc.successor } })
			if err := h.Server.Close(); err != nil {
				t.Fatal(err)
			}

			// Act
			frames := watchRedundancy(t, h, &zettelv1.WatchRedundancyRequest{Run: &zettelv1.RedundancyRunId{Value: "r9"}})

			// Assert
			if len(frames) != 1 || !tc.check(frames[0].GetFailure()) || len(h.TestService.watched) != 0 {
				t.Fatalf("frames = %v, watched %v; want the one failure to follow and nothing watched", frames, h.TestService.watched)
			}
			recorded(t, log, "info", opWatchRedundancy)
		})
	}
}

func TestWatchRedundancyRefusesAWatchNamingNoRun(t *testing.T) {
	// Arrange
	h, log := loggedHarness(t)

	// Act
	frames := watchRedundancy(t, h, &zettelv1.WatchRedundancyRequest{})

	// Assert
	if len(frames) != 1 || frames[0].GetFailure().GetNoRun() == nil || len(h.TestService.watched) != 0 {
		t.Fatalf("frames = %v, watched %v; want no_run and nothing watched", frames, h.TestService.watched)
	}
	recorded(t, log, "info", opWatchRedundancy)
}

// keptSink is a redundancy stream that keeps what it is told, failing every
// send with err when set.
type keptSink struct {
	err      error
	lines    []*zettelv1.RedundancyRunLine
	ends     []*zettelv1.RedundancyRunEnded
	failures []*zettelv1.RedundancyRunFailure
}

func (k *keptSink) sink() redundancySink {
	return redundancySink{
		line:    func(l *zettelv1.RedundancyRunLine) error { k.lines = append(k.lines, l); return k.err },
		ended:   func(e *zettelv1.RedundancyRunEnded) error { k.ends = append(k.ends, e); return k.err },
		failure: func(f *zettelv1.RedundancyRunFailure) error { k.failures = append(k.failures, f); return k.err },
	}
}

// relay is one relay of run r9 on h's server.
func relay(ctx context.Context, h *harness, log dlog.Logger, k *keptSink) error {
	s := h.Server.(*server)
	on, leave, err := s.onTestService(ctx, "r9")
	if err != nil {
		return err
	}
	defer leave()
	return s.relayRedundancy(ctx, on, opWatchRedundancy, log, "r9", 1, k.sink())
}

func TestADaemonsExitEndsTheRelayNotTheRun(t *testing.T) {
	cases := []struct {
		name      string
		successor string
		check     func(*zettelv1.RedundancyRunFailure) bool
	}{
		{name: "handed over to a successor", successor: "127.0.0.1:9999",
			check: func(f *zettelv1.RedundancyRunFailure) bool {
				return f.GetTransferringAway().GetAddress() == "127.0.0.1:9999"
			}},
		{name: "stopping with no successor",
			check: func(f *zettelv1.RedundancyRunFailure) bool { return f.GetDaemonStopping() != nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the daemon closes while the run is watched.
			h, log := loggedHarness(t, func(deps *Deps) { deps.SuccessorAddress = func() string { return tc.successor } })
			h.TestService.onWatch = func(ctx context.Context, _ func(uint64, string)) (testsclient.End, error) {
				if err := h.Server.Close(); err != nil {
					t.Error(err)
				}
				<-ctx.Done()
				return testsclient.End{}, ctx.Err()
			}
			k := &keptSink{}

			// Act
			err := relay(context.Background(), h, log, k)

			// Assert
			if err != nil || len(k.failures) != 1 || !tc.check(k.failures[0]) || len(k.ends) != 0 {
				t.Fatalf("relay = %v, told %v and %v; want the one failure to follow", err, k.failures, k.ends)
			}
			recorded(t, log, "info", opWatchRedundancy)
			if _, found := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError}); found {
				t.Fatalf("records = %+v, want no error for a daemon's exit", log.Records())
			}
		})
	}
}

func TestACallerGoneLeavesTheMeasurementRunning(t *testing.T) {
	cases := []struct {
		name string
		// arrange sets the watch and the sink, answering the relay's context.
		arrange func(h *harness, k *keptSink) context.Context
		// runFailed says the run itself failed, which is an error whether or not
		// the caller stayed to be told.
		runFailed bool
	}{
		{name: "gone while the run is watched", arrange: func(h *harness, _ *keptSink) context.Context {
			ctx, cancel := context.WithCancel(context.Background())
			h.TestService.onWatch = func(watch context.Context, _ func(uint64, string)) (testsclient.End, error) {
				cancel()
				<-watch.Done()
				return testsclient.End{}, watch.Err()
			}
			return ctx
		}},
		{name: "a line it cannot be sent", arrange: func(h *harness, k *keptSink) context.Context {
			k.err = errors.New("broken pipe")
			h.TestService.onWatch = func(watch context.Context, onLine func(uint64, string)) (testsclient.End, error) {
				onLine(1, "a")
				onLine(2, "b")
				<-watch.Done()
				return testsclient.End{}, watch.Err()
			}
			return context.Background()
		}},
		{name: "an end it cannot be sent", arrange: func(_ *harness, k *keptSink) context.Context {
			k.err = errors.New("broken pipe")
			return context.Background()
		}},
		{name: "a failure it cannot be sent", runFailed: true, arrange: func(h *harness, k *keptSink) context.Context {
			k.err = errors.New("broken pipe")
			h.TestService.watchErr = testsclient.ErrUnknownRun
			return context.Background()
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h, log := loggedHarness(t)
			k := &keptSink{}
			ctx := tc.arrange(h, k)

			// Act
			err := relay(ctx, h, log, k)

			// Assert
			if err == nil || len(k.lines) > 1 {
				t.Fatalf("relay = %v, told %d lines; want the relay ended at the first failed send", err, len(k.lines))
			}
			if _, found := dlog.FindRecord(log.Records(), dlog.RecordQuery{Operation: opWatchRedundancy,
				Message: "a measurement's caller went away; the measurement goes on until its no-watcher bound"}); !found {
				t.Fatalf("records = %+v, want the caller's leaving recorded", log.Records())
			}
			if _, found := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError}); found != tc.runFailed {
				t.Fatalf("records = %+v, error recorded = %t; want one only for the run's own failure, never for the caller leaving", log.Records(), found)
			}
		})
	}
}

func TestNewRefusesAMissingTestsServiceClient(t *testing.T) {
	// Arrange
	h := newHarness(t)
	deps := h.withoutDep(func(d *Deps) { d.TestService = nil })

	// Act
	_, err := New(deps)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "a tests service client") {
		t.Fatalf("New = %v, want the refusal naming the tests service client", err)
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
			h, log := loggedHarness(t)
			req := tc.req(h)

			// Act
			frames := runRedundancy(t, h, req)

			// Assert
			if len(frames) != 1 || !tc.check(frames[0].GetError()) {
				t.Fatalf("frames = %v, want the one refusal", frames)
			}
			if len(h.TestService.started) != 0 {
				t.Fatalf("the tests service started %v for a refused request", h.TestService.started)
			}
			recorded(t, log, "", opRunRedundancy)
		})
	}
}

func TestADeploysRestartOfTheTestServiceEndsAMeasurementAsItsOwnAct(t *testing.T) {
	// Arrange: the service restarts while the run is watched.
	h, log := loggedHarness(t)
	restarts := make(chan struct{})
	h.Server.(*server).deps.Merge.(*fakeMerge).restarts = restarts
	h.TestService.onWatch = func(ctx context.Context, _ func(uint64, string)) (testsclient.End, error) {
		close(restarts)
		<-ctx.Done()
		return testsclient.End{}, ctx.Err()
	}

	// Act
	frames := watchRedundancy(t, h, &zettelv1.WatchRedundancyRequest{Run: &zettelv1.RedundancyRunId{Value: "r9"}})

	// Assert
	if len(frames) != 2 || frames[1].GetFailure().GetLost() == nil || frames[1].GetFailure().GetDetail() != restartLostDetail {
		t.Fatalf("frames = %v, want the run lost to the deploy's restart", frames)
	}
	recorded(t, log, "info", opWatchRedundancy)
	if rec, found := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: opWatchRedundancy}); found {
		t.Fatalf("record %+v, want the daemon's own restart no error", rec)
	}
}

func TestAMeasurementTheTestServicesHoldRefusesStartsNothing(t *testing.T) {
	// Arrange: the daemon's exit ends the wait for the restarting service.
	h, log := loggedHarness(t)
	ref := testsWorkspace(t, h, testsDeploy)
	h.Server.(*server).deps.Merge.(*fakeMerge).enterErr = context.Canceled

	// Act
	started := runRedundancy(t, h, &zettelv1.RunRedundancyRequest{Workspace: ref, Redundancy: aReport()})
	watched := watchRedundancy(t, h, &zettelv1.WatchRedundancyRequest{Run: &zettelv1.RedundancyRunId{Value: "r9"}})

	// Assert
	if len(started) != 1 || started[0].GetError().GetRunnerFailed() == nil || len(h.TestService.started) != 0 {
		t.Fatalf("frames = %v, started %v; want the one refusal and nothing started", started, h.TestService.started)
	}
	if len(watched) != 2 || watched[1].GetFailure().GetTransferringAway() == nil || len(h.TestService.watched) != 0 {
		t.Fatalf("frames = %v, watched %v; want the exit named and nothing watched", watched, h.TestService.watched)
	}
	recorded(t, log, "info", opRunRedundancy)
	recorded(t, log, "info", opWatchRedundancy)
}

func TestARestartAsAMeasurementStartsTellsItsCallerToRunItAgain(t *testing.T) {
	// Arrange
	h, log := loggedHarness(t)
	ref := testsWorkspace(t, h, testsDeploy)
	restarts := make(chan struct{})
	h.Server.(*server).deps.Merge.(*fakeMerge).restarts = restarts
	h.TestService.onStart = func(ctx context.Context) error {
		close(restarts)
		<-ctx.Done()
		return ctx.Err()
	}

	// Act
	frames := runRedundancy(t, h, &zettelv1.RunRedundancyRequest{Workspace: ref, Redundancy: aReport()})

	// Assert
	if len(frames) != 1 || frames[0].GetError().GetRunnerFailed().GetDetail() != restartLostDetail || len(h.TestService.watched) != 0 {
		t.Fatalf("frames = %v, want the caller told to run it again", frames)
	}
	recorded(t, log, "info", opRunRedundancy)
}

func TestTheDaemonsExitAsAMeasurementStartsIsNoFailure(t *testing.T) {
	// Arrange: the daemon closes while the service is asked for the run.
	h, log := loggedHarness(t)
	ref := testsWorkspace(t, h, testsDeploy)
	closed := make(chan error, 1)
	h.TestService.onStart = func(ctx context.Context) error {
		go func() { closed <- h.Server.Close() }()
		<-ctx.Done()
		return ctx.Err()
	}

	// Act
	frames := runRedundancy(t, h, &zettelv1.RunRedundancyRequest{Workspace: ref, Redundancy: aReport()})

	// Assert
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	if len(frames) != 1 || frames[0].GetError().GetRunnerFailed().GetDetail() != exitBeforeStartDetail {
		t.Fatalf("frames = %v, want the caller told the daemon is stopping", frames)
	}
	recorded(t, log, "info", opRunRedundancy)
	if rec, found := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: opRunRedundancy}); found {
		t.Fatalf("record %+v, want the daemon's exit no error", rec)
	}
}
