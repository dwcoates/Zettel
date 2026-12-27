package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"zettel/daemon/internal/workspaceapi"
	testrunv1 "zettel/proto/testrun/v1"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/proto/zettel/v1/zettelv1connect"
	"zettel/shared/dlog"
	"zettel/shared/h2cclient"
)

type runStream = connect.ServerStream[zettelv1.RunTestsResponse]

// forwardedRun is a daemon forwarding a run to a target that THERE answers.
type forwardedRun struct {
	here             *server
	log              *dlog.TestLogger
	endLife, handOff context.CancelFunc
	client           zettelv1connect.ZettelClient
}

func newForwardedRun(t *testing.T, successor string, there func(context.Context, *runStream) error) *forwardedRun {
	t.Helper()
	target := serving(t, zettelv1connect.ZettelRunTestsProcedure, connect.NewServerStreamHandler(zettelv1connect.ZettelRunTestsProcedure,
		func(ctx context.Context, _ *connect.Request[zettelv1.RunTestsRequest], stream *runStream) error {
			return there(ctx, stream)
		}))
	life, endLife := context.WithCancel(context.Background())
	handedOff, handOff := context.WithCancel(context.Background())
	t.Cleanup(endLife)
	t.Cleanup(handOff)
	log := dlog.NewTestLogger()
	here := &server{log: log, life: life, handedOff: handedOff, deps: Deps{Forward: h2cclient.Client(),
		SuccessorAddress: func() string { return successor }, SharedAddress: func() string { return "" }}}
	address := serving(t, zettelv1connect.ZettelRunTestsProcedure, connect.NewServerStreamHandler(zettelv1connect.ZettelRunTestsProcedure,
		func(ctx context.Context, req *connect.Request[zettelv1.RunTestsRequest], stream *runStream) error {
			return forwardStream[zettelv1.RunTestsRequest, zettelv1.RunTestsResponse](ctx, here, "RunTests", target, req, stream)
		}))
	return &forwardedRun{here: here, log: log, endLife: endLife, handOff: handOff,
		client: zettelv1connect.NewZettelClient(h2cclient.Client(), "http://"+address)}
}

// A RUN THIS DAEMON STOPS RELAYING IS HANDED BACK, never ended in silence
// (2026-12-27: the outgoing daemon's exit ended its relay cleanly, and the run
// was lost).
func TestAForwardedRunThisDaemonStopsRelayingIsHandedBack(t *testing.T) {
	const successor = "127.0.0.1:9999"
	handedOn := func(e *zettelv1.RunTestsError) bool { return e.GetTransferringAway().GetAddress() == successor }
	cases := []struct {
		name      string
		successor string
		// planned is whether the target had sent a frame before the cut.
		planned bool
		cut     func(*forwardedRun)
		check   func(*zettelv1.RunTestsError) bool
	}{
		{name: "the successor accepts before the target answered", successor: successor,
			cut: func(f *forwardedRun) { f.handOff() }, check: handedOn},
		{name: "the successor accepts while the run reports", successor: successor, planned: true,
			cut: func(f *forwardedRun) { f.handOff() }, check: handedOn},
		{name: "the daemon exits for a handover", successor: successor, planned: true,
			cut: func(f *forwardedRun) { f.endLife() }, check: handedOn},
		{name: "the daemon stops with no successor", planned: true,
			cut: func(f *forwardedRun) { f.endLife() },
			check: func(e *zettelv1.RunTestsError) bool {
				return strings.Contains(e.GetRunnerFailed().GetDetail(), "the daemon stopped before the run ended")
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a target whose run stands until its caller leaves.
			running, stopped := make(chan struct{}), make(chan struct{})
			f := newForwardedRun(t, tc.successor, func(ctx context.Context, stream *runStream) error {
				if tc.planned {
					if err := stream.Send(&zettelv1.RunTestsResponse{Run: 1, Frame: &zettelv1.RunTestsResponse_Event{Event: &testrunv1.TestRunEvent{
						Event: &testrunv1.TestRunEvent_Planned{Planned: &testrunv1.TestRunPlanned{}}}}}); err != nil {
						return err
					}
				}
				close(running)
				<-ctx.Done()
				close(stopped)
				return nil
			})
			cut := make(chan struct{})
			go func() {
				defer close(cut)
				<-running
				if tc.planned {
					// The first frame is read before the cut.
					return
				}
				tc.cut(f)
			}()

			// Act
			stream, err := f.client.RunTests(context.Background(), connect.NewRequest(&zettelv1.RunTestsRequest{Workspace: ref()}))
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			<-cut
			if tc.planned {
				if !stream.Receive() || stream.Msg().GetEvent().GetPlanned() == nil {
					t.Fatalf("first frame = %v (%v), want the run's plan", stream.Msg(), stream.Err())
				}
				tc.cut(f)
			}
			var frames []*zettelv1.RunTestsResponse
			for stream.Receive() {
				frames = append(frames, stream.Msg())
			}

			// Assert
			if stream.Err() != nil || len(frames) != 1 || !tc.check(frames[0].GetError()) || frames[0].GetRun() != 1 {
				t.Fatalf("frames after the cut = %v (%v), want the one answer handing run 1 back", frames, stream.Err())
			}
			<-stopped
			if _, ok := dlog.FindRecord(f.log.Records(), dlog.RecordQuery{Level: "info", Operation: opRunTests,
				Message: "this daemon stopped relaying a forwarded test run before its end; the caller is told to send it again"}); !ok {
				t.Fatalf("records = %+v, want the hand-back recorded", f.log.Records())
			}
			if _, found := dlog.FindRecord(f.log.Records(), dlog.RecordQuery{Level: dlog.LevelError}); found {
				t.Fatalf("records = %+v, want no error", f.log.Records())
			}
		})
	}
}

func TestAForwardedRunThatHadEndedIsNotHandedBack(t *testing.T) {
	// Arrange: the target's last run ended and its stream has not closed yet.
	f := newForwardedRun(t, "127.0.0.1:9999", func(ctx context.Context, stream *runStream) error {
		if err := stream.Send(&zettelv1.RunTestsResponse{Run: 1, Frame: &zettelv1.RunTestsResponse_Event{Event: endedPassed()}}); err != nil {
			return err
		}
		<-ctx.Done()
		return nil
	})
	stream, err := f.client.RunTests(context.Background(), connect.NewRequest(&zettelv1.RunTestsRequest{Workspace: ref()}))
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if !stream.Receive() {
		t.Fatalf("first frame: %v", stream.Err())
	}

	// Act
	f.handOff()

	// Assert
	if stream.Receive() || stream.Err() != nil {
		t.Fatalf("after the run's end = %v (%v), want a clean end", stream.Msg(), stream.Err())
	}
}

func TestARunRelayKnowsWhetherAnotherFrameCanFollow(t *testing.T) {
	event := func(ev *testrunv1.TestRunEvent) *zettelv1.RunTestsResponse_Event {
		return &zettelv1.RunTestsResponse_Event{Event: ev}
	}
	ended := &testrunv1.TestRunEvent{Event: &testrunv1.TestRunEvent_Ended{Ended: &testrunv1.TestRunEnded{
		Outcome: &testrunv1.TestRunEnded_Failed{Failed: &testrunv1.TestRunEndedFailed{}}}}}
	cases := []struct {
		name    string
		request *zettelv1.RunTestsRequest
		frame   *zettelv1.RunTestsResponse
		over    bool
	}{
		{name: "the only run ended", request: &zettelv1.RunTestsRequest{}, frame: &zettelv1.RunTestsResponse{Run: 1, Frame: event(endedPassed())}, over: true},
		{name: "a run of a repeat ended", request: &zettelv1.RunTestsRequest{Runs: 3}, frame: &zettelv1.RunTestsResponse{Run: 1, Frame: event(endedPassed())}},
		{name: "the last run of a repeat ended", request: &zettelv1.RunTestsRequest{Runs: 3}, frame: &zettelv1.RunTestsResponse{Run: 3, Frame: event(endedPassed())}, over: true},
		{name: "a failure that stops a repeat", request: &zettelv1.RunTestsRequest{Runs: 3, StopAtFirstFailure: true}, frame: &zettelv1.RunTestsResponse{Run: 1, Frame: event(ended)}, over: true},
		{name: "a failure a repeat goes on past", request: &zettelv1.RunTestsRequest{Runs: 3}, frame: &zettelv1.RunTestsResponse{Run: 1, Frame: event(ended)}},
		{name: "a refused run", request: &zettelv1.RunTestsRequest{Runs: 3}, frame: &zettelv1.RunTestsResponse{Run: 1, Frame: event(&testrunv1.TestRunEvent{Event: &testrunv1.TestRunEvent_Refused{Refused: &testrunv1.TestRunRefused{}}})}, over: true},
		{name: "an aborted run", request: &zettelv1.RunTestsRequest{Runs: 3}, frame: &zettelv1.RunTestsResponse{Run: 1, Frame: event(&testrunv1.TestRunEvent{Event: &testrunv1.TestRunEvent_Aborted{Aborted: &testrunv1.TestRunAborted{}}})}, over: true},
		{name: "an error", request: &zettelv1.RunTestsRequest{Runs: 3}, frame: &zettelv1.RunTestsResponse{Run: 1, Frame: &zettelv1.RunTestsResponse_Error{Error: &zettelv1.RunTestsError{}}}, over: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			relay := &runRelay{stream: discardRuns{}, request: tc.request}

			// Act
			err := relay.Send(tc.frame)

			// Assert
			if err != nil || relay.over != tc.over || relay.run != tc.frame.GetRun() {
				t.Fatalf("over = %v, run = %d (%v); want over %v, run %d", relay.over, relay.run, err, tc.over, tc.frame.GetRun())
			}
		})
	}
}

type discardRuns struct{}

func (discardRuns) Send(*zettelv1.RunTestsResponse) error { return nil }

// The run of 2026-12-27: a run sent to the outgoing daemon is forwarded to its
// successor, the outgoing daemon exits, and the caller is told to send it
// again; the successor's run records that its caller was a relaying daemon.
func TestARunForwardedToTheSuccessorSurvivesTheForwardersExit(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	there := newHarness(t, logsInto(log))
	workspace := testsWorkspace(t, there, testsDeploy)
	there.Tests.events = []*testrunv1.TestRunEvent{{Event: &testrunv1.TestRunEvent_Planned{Planned: &testrunv1.TestRunPlanned{}}}}
	there.Tests.running = make(chan struct{})
	target := hostOf(t, there)
	here := newHarness(t, func(d *Deps) {
		d.Ownership = &fakeOwnership{standing: workspaceapi.StandingTransferringAway}
		d.SuccessorAddress = func() string { return target }
	})
	stream, err := here.Unmarked.RunTests(context.Background(), connect.NewRequest(&zettelv1.RunTestsRequest{Workspace: workspace, Run: oneHarness(), Requester: agent()}))
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if !stream.Receive() || stream.Msg().GetEvent().GetPlanned() == nil {
		t.Fatalf("first frame = %v (%v), want the run's plan", stream.Msg(), stream.Err())
	}

	// Act
	if err := here.Server.(*server).Close(); err != nil {
		t.Fatal(err)
	}

	// Assert
	if !stream.Receive() || stream.Msg().GetError().GetTransferringAway() == nil {
		t.Fatalf("after the exit = %v (%v), want transferring_away", stream.Msg(), stream.Err())
	}
	// Bound: as TestRunTestsWhoseCallerLeftIsStoppedWithoutAnError's.
	stopped, endWait := context.WithTimeout(context.Background(), 2*time.Second)
	defer endWait()
	record, err := log.Await(stopped, dlog.RecordQuery{Level: "info", Operation: opRunTests, Message: "a test run's caller went away, so its run was stopped"})
	if err != nil {
		t.Fatalf("records = %+v, want the successor's run stopped: %v", log.Records(), err)
	}
	if record.Context["forwarded"] != true {
		t.Fatalf("record context = %v, want it marked forwarded", record.Context)
	}
}
