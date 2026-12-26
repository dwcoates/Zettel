package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/workspaceapi"
	conversationv1 "zettel/proto/conversation/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/forkpeer"
	"zettel/daemon/internal/h2cclient"
	"zettel/daemon/internal/ids"
)

func probePurpose() *zettelv1.HoldForkPointRequest {
	return &zettelv1.HoldForkPointRequest{Workspace: ref(), Purpose: &zettelv1.HoldForkPointRequest_Probe{Probe: &zettelv1.HoldForkPointProbe{}}}
}

func holdPurpose() *zettelv1.HoldForkPointRequest {
	return &zettelv1.HoldForkPointRequest{Workspace: ref(), Purpose: &zettelv1.HoldForkPointRequest_Hold{Hold: &zettelv1.HoldForkPointHold{}}}
}

func awaitPurpose() *zettelv1.HoldForkPointRequest {
	return &zettelv1.HoldForkPointRequest{Workspace: ref(), Purpose: &zettelv1.HoldForkPointRequest_Await{Await: &zettelv1.HoldForkPointAwait{}}}
}

// askForkPoint opens one HoldForkPoint call, closed at the test's end.
func askForkPoint(t *testing.T, ctx context.Context, h *harness, req *zettelv1.HoldForkPointRequest) *connect.ServerStreamForClient[zettelv1.HoldForkPointResponse] {
	t.Helper()
	stream, err := h.Client.HoldForkPoint(ctx, connect.NewRequest(req))
	if err != nil {
		t.Fatalf("HoldForkPoint: %v", err)
	}
	t.Cleanup(func() { _ = stream.Close() })
	return stream
}

// onlyAnswer reads a call that answers once and ends.
func onlyAnswer(t *testing.T, h *harness, req *zettelv1.HoldForkPointRequest) *zettelv1.HoldForkPointResponse {
	t.Helper()
	stream := askForkPoint(t, context.Background(), h, req)
	if !stream.Receive() {
		t.Fatalf("no answer: %v", stream.Err())
	}
	answer := stream.Msg()
	if stream.Receive() || stream.Err() != nil {
		t.Fatalf("the call did not end after its answer: %v", stream.Err())
	}
	return answer
}

func closedLatch() chan struct{} {
	latch := make(chan struct{})
	close(latch)
	return latch
}

func TestHoldForkPointAnswersAProbeAndAWaitForAForkableParent(t *testing.T) {
	cases := []struct {
		name string
		req  *zettelv1.HoldForkPointRequest
	}{
		{name: "probe", req: probePurpose()},
		{name: "await", req: awaitPurpose()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.ForkPoints.latch = closedLatch()

			// Act
			answer := onlyAnswer(t, h, tc.req)

			// Assert
			if answer.GetSuccess().GetForkable() == nil {
				t.Fatalf("answer = %v, want forkable", answer)
			}
		})
	}
}

func TestHoldForkPointAnswersAWaitOnlyOnceTheTurnEnds(t *testing.T) {
	// Arrange
	h := newHarness(t)
	latch, waiting := make(chan struct{}), make(chan struct{})
	h.ForkPoints.latch, h.ForkPoints.waiting = latch, waiting
	answered := make(chan *zettelv1.HoldForkPointResponse, 1)
	go func() {
		stream, err := h.Client.HoldForkPoint(context.Background(), connect.NewRequest(awaitPurpose()))
		if err != nil || !stream.Receive() {
			answered <- nil
			return
		}
		answered <- stream.Msg()
		_ = stream.Close()
	}()
	<-waiting

	// Act
	close(latch)

	// Assert
	if answer := <-answered; answer.GetSuccess().GetForkable() == nil {
		t.Fatalf("answer = %v, want forkable", answer)
	}
}

func TestAWaitEndsWhenThisDaemonStopsServing(t *testing.T) {
	// Arrange
	h := newHarness(t)
	waiting := make(chan struct{})
	h.ForkPoints.latch, h.ForkPoints.waiting = make(chan struct{}), waiting
	failed := make(chan error, 1)
	go func() {
		stream, err := h.Client.HoldForkPoint(context.Background(), connect.NewRequest(awaitPurpose()))
		if err == nil {
			for stream.Receive() {
			}
			err = stream.Err()
			_ = stream.Close()
		}
		failed <- err
	}()
	<-waiting

	// Act
	if err := h.Server.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Assert
	if code := connectCode(t, <-failed); code != connect.CodeCanceled {
		t.Fatalf("code = %v, want canceled", code)
	}
}

func TestHoldForkPointAnswersEachReasonNoPointIsGiven(t *testing.T) {
	cases := []struct {
		name string
		err  error
		arm  func(*zettelv1.HoldForkPointError) bool
	}{
		{name: "served elsewhere", err: fmt.Errorf("%w: moved", workspaceapi.ErrForkParentMoved), arm: func(e *zettelv1.HoldForkPointError) bool { return e.GetNotServedHere() != nil }},
		{name: "moved away under the hold", err: bounce.ErrMovedAway, arm: func(e *zettelv1.HoldForkPointError) bool { return e.GetNotServedHere() != nil }},
		{name: "nothing finished", err: fmt.Errorf("%w: %w", workspaceapi.ErrForkRefused, workspaceapi.ErrForkNothingFinished), arm: func(e *zettelv1.HoldForkPointError) bool { return e.GetNothingFinished() != nil }},
		{name: "no point", err: fmt.Errorf("%w: the shim said no", workspaceapi.ErrForkRefused), arm: func(e *zettelv1.HoldForkPointError) bool {
			return e.GetNoPoint().GetDetail() == "workspace: the fork could not be made: the shim said no"
		}},
	}
	for _, tc := range cases {
		for _, req := range []struct {
			name string
			req  *zettelv1.HoldForkPointRequest
		}{{"probe", probePurpose()}, {"await", awaitPurpose()}, {"hold", holdPurpose()}} {
			t.Run(tc.name+"/"+req.name, func(t *testing.T) {
				// Arrange
				h := newHarness(t)
				h.ForkPoints.probeErr, h.ForkPoints.awaitErr, h.ForkPoints.holdErr = tc.err, tc.err, tc.err

				// Act
				answer := onlyAnswer(t, h, req.req)

				// Assert
				if !tc.arm(answer.GetError()) {
					t.Fatalf("answer = %v, want the %s arm", answer, tc.name)
				}
			})
		}
	}
}

func TestHoldForkPointFailsOnAFailureThatIsItsOwn(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.ForkPoints.probeErr = errors.New("database locked")
	stream := askForkPoint(t, context.Background(), h, probePurpose())

	// Act
	received := stream.Receive()

	// Assert
	if received || connectCode(t, stream.Err()) != connect.CodeInternal {
		t.Fatalf("received = %t, err = %v, want an internal failure", received, stream.Err())
	}
}

func TestHoldForkPointRefusesARequestItCannotServe(t *testing.T) {
	cases := []struct {
		name string
		req  *zettelv1.HoldForkPointRequest
		code connect.Code
		arm  func(*zettelv1.HoldForkPointError) bool
	}{
		{name: "no purpose", req: &zettelv1.HoldForkPointRequest{Workspace: ref()}, code: connect.CodeInvalidArgument},
		{name: "no workspace", req: &zettelv1.HoldForkPointRequest{Purpose: probePurpose().GetPurpose()}, code: connect.CodeInvalidArgument},
		{
			name: "an unknown workspace",
			req:  &zettelv1.HoldForkPointRequest{Workspace: &workspacev1.WorkspaceRef{Id: "ws-nope"}, Purpose: probePurpose().GetPurpose()},
			arm:  func(e *zettelv1.HoldForkPointError) bool { return e.GetUnknownWorkspace() != nil },
		},
		{
			name: "a ref that disagrees with itself",
			req:  &zettelv1.HoldForkPointRequest{Workspace: &workspacev1.WorkspaceRef{Id: string(testWorkspaceID), Dir: "/elsewhere"}, Purpose: probePurpose().GetPurpose()},
			arm:  func(e *zettelv1.HoldForkPointError) bool { return e.GetWorkspaceRefMismatch() != nil },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			stream := askForkPoint(t, context.Background(), h, tc.req)

			// Act
			received := stream.Receive()

			// Assert
			if tc.arm == nil {
				if received || connectCode(t, stream.Err()) != tc.code {
					t.Fatalf("received = %t, err = %v, want %v", received, stream.Err(), tc.code)
				}
				return
			}
			if !received || !tc.arm(stream.Msg().GetError()) {
				t.Fatalf("answer = %v (%v), want the %s arm", stream.Msg(), stream.Err(), tc.name)
			}
		})
	}
}

// held opens a hold on a harness whose fork points report each use's return,
// answering the held frame.
func held(t *testing.T, ctx context.Context, h *harness) *zettelv1.HoldForkPointHeld {
	t.Helper()
	h.ForkPoints.cut = &conversationv1.ForkCut{Through: &conversationv1.ConversationThrough{AtMs: 42}}
	h.ForkPoints.returned = make(chan error, 1)
	stream := askForkPoint(t, ctx, h, holdPurpose())
	if !stream.Receive() {
		t.Fatalf("no held frame: %v", stream.Err())
	}
	return stream.Msg().GetSuccess().GetHeld()
}

// holdsForLong takes the hold's bound out of a test it is not the subject of.
func holdsForLong(d *Deps) { d.ForkHoldBound = time.Hour }

func release(t *testing.T, h *harness, holdID string) *zettelv1.ReleaseForkPointResponse {
	t.Helper()
	resp, err := h.Client.ReleaseForkPoint(context.Background(), connect.NewRequest(&zettelv1.ReleaseForkPointRequest{HoldId: holdID}))
	if err != nil {
		t.Fatalf("ReleaseForkPoint: %v", err)
	}
	return resp.Msg
}

func TestAHeldParentStaysHeldUntilItIsReleased(t *testing.T) {
	// Arrange
	h := newHarness(t, holdsForLong)
	point := held(t, context.Background(), h)
	if point.GetCut().GetThrough().GetAtMs() != 42 || point.GetHoldId() == "" {
		t.Fatalf("held = %v, want the cut and a hold id", point)
	}
	select {
	case err := <-h.ForkPoints.returned:
		t.Fatalf("the parent was let go before the release: %v", err)
	default:
	}

	// Act
	answer := release(t, h, point.GetHoldId())

	// Assert
	if answer.GetSuccess() == nil {
		t.Fatalf("release = %v, want success", answer)
	}
	if err := <-h.ForkPoints.returned; err != nil {
		t.Fatalf("the hold's use = %v", err)
	}
	if again := release(t, h, point.GetHoldId()); again.GetError().GetLapsed() == nil {
		t.Fatalf("a second release = %v, want lapsed", again)
	}
}

func TestAHoldIsLetGoWhenItsCallEnds(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	point := held(t, ctx, h)

	// Act
	cancel()
	err := <-h.ForkPoints.returned

	// Assert
	if err != nil {
		t.Fatalf("the hold's use = %v", err)
	}
	if answer := release(t, h, point.GetHoldId()); answer.GetError().GetLapsed() == nil {
		t.Fatalf("release = %v, want lapsed", answer)
	}
}

func TestAHoldNeverReleasedLapsesAtItsBound(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	h := newHarness(t, func(d *Deps) { d.ForkHoldBound = time.Millisecond })
	h.Surfaces.workspace = log
	point := held(t, context.Background(), h)

	// Act
	err := <-h.ForkPoints.returned

	// Assert
	if err != nil {
		t.Fatalf("the hold's use = %v", err)
	}
	if answer := release(t, h, point.GetHoldId()); answer.GetError().GetLapsed() == nil {
		t.Fatalf("release = %v, want lapsed", answer)
	}
	var lapsed bool
	for _, r := range log.Records() {
		lapsed = lapsed || r.Level == "error" && r.Operation == opForkPoint
	}
	if !lapsed {
		t.Fatalf("records = %+v, want the lapse recorded at error", log.Records())
	}
}

func TestAFailureAfterThePointWasSentFailsTheCall(t *testing.T) {
	// Arrange
	h := newHarness(t, holdsForLong)
	h.ForkPoints.afterUse = errors.New("boom")
	h.ForkPoints.returned = make(chan error, 1)
	stream := askForkPoint(t, context.Background(), h, holdPurpose())
	if !stream.Receive() {
		t.Fatalf("no held frame: %v", stream.Err())
	}

	// Act
	release(t, h, stream.Msg().GetSuccess().GetHeld().GetHoldId())
	more := stream.Receive()

	// Assert
	if more || connectCode(t, stream.Err()) != connect.CodeInternal {
		t.Fatalf("more = %t, err = %v, want an internal failure", more, stream.Err())
	}
}

func TestReleaseForkPointRefusesAMissingHoldID(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	_, err := h.Client.ReleaseForkPoint(context.Background(), connect.NewRequest(&zettelv1.ReleaseForkPointRequest{}))

	// Assert
	if code := connectCode(t, err); code != connect.CodeInvalidArgument {
		t.Fatalf("code = %v, want invalid_argument", code)
	}
}

func TestNewRefusesASurfaceWithoutForkCollaborators(t *testing.T) {
	cases := []struct {
		name  string
		strip func(*Deps)
	}{
		{name: "fork points", strip: func(d *Deps) { d.ForkPoints = nil }},
		{name: "turn ends", strip: func(d *Deps) { d.TurnEnds = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)

			// Act
			surface, err := New(h.withoutDep(tc.strip))

			// Assert
			if err == nil || surface != nil {
				t.Fatalf("New = %v, %v, want a refusal", surface, err)
			}
		})
	}
}

func TestAReleaseProvesNothingUnlessThePointStoodUnderTheHold(t *testing.T) {
	cases := []struct {
		name string
		// arrange sets what the check of the held point answers.
		arrange func(h *harness, leave func())
		code    connect.Code
	}{
		{name: "the point no longer stands", arrange: func(h *harness, leave func()) {
			h.ForkPoints.standsErr = fmt.Errorf("%w: handed on", workspaceapi.ErrForkPointPassed)
		}},
		{name: "the hold lapses while the point is checked", arrange: func(h *harness, leave func()) {
			h.ForkPoints.onStands = func() {
				leave()
				<-h.ForkPoints.returned
			}
		}},
		{name: "the point cannot be checked", code: connect.CodeInternal, arrange: func(h *harness, leave func()) {
			h.ForkPoints.standsErr = errors.New("database locked")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t, holdsForLong)
			h.ForkPoints.returned = make(chan error, 1)
			h.ForkPoints.cut = &conversationv1.ForkCut{Through: &conversationv1.ConversationThrough{AtMs: 42}}
			ctx, leave := context.WithCancel(context.Background())
			defer leave()
			point := held(t, ctx, h)
			tc.arrange(h, leave)

			// Act
			resp, err := h.Client.ReleaseForkPoint(context.Background(), connect.NewRequest(&zettelv1.ReleaseForkPointRequest{HoldId: point.GetHoldId()}))

			// Assert
			if got := h.ForkPoints.checked.GetThrough().GetAtMs(); got != 42 {
				t.Fatalf("the point checked is at %d, want the held one", got)
			}
			if tc.code != 0 {
				if connectCode(t, err) != tc.code {
					t.Fatalf("err = %v, want %v", err, tc.code)
				}
				return
			}
			if err != nil || resp.Msg.GetError().GetLapsed() == nil {
				t.Fatalf("release = %v (%v), want lapsed", resp, err)
			}
		})
	}
}

// serves is a daemon that serves every workspace it is asked about.
type serves struct{}

func (serves) Standing(ids.WorkspaceID) deployapi.Standing { return deployapi.StandingOwned }
func (serves) AwaitAdopted(context.Context, ids.WorkspaceID) (deployapi.Standing, error) {
	return deployapi.StandingOwned, nil
}
func (serves) SuccessorAddress() string { return "" }

// peersOf is another daemon's fork peers, and the address they reach H at.
func peersOf(t *testing.T, h *harness) (*forkpeer.Peers, string) {
	t.Helper()
	peers, err := forkpeer.New(forkpeer.Deps{
		Serving:          serves{},
		ServingElsewhere: func(context.Context, ids.WorkspaceID) (string, bool, error) { return "", false, nil },
		AwaitLeft:        func(context.Context, ids.WorkspaceID, string) error { return nil },
		Client:           h2cclient.Client(),
		AnswerBound:      openBound,
		Log:              dlog.NewTestLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return peers, strings.TrimPrefix(h.HTTP.URL, "http://")
}

// TestAnotherDaemonsForkIsProvenByTheHold runs both ends of a fork whose parent
// another daemon serves.
func TestAnotherDaemonsForkIsProvenByTheHold(t *testing.T) {
	cases := []struct {
		name  string
		bound time.Duration
		// use runs while the fork is made, with what leaves the caller.
		use    func(h *harness, leave func())
		want   error
		saying string
	}{
		{name: "held throughout", bound: time.Hour, use: func(*harness, func()) {}},
		{name: "the hold lapsed first", bound: time.Millisecond, want: workspaceapi.ErrForkRefused, saying: "lapsed while the fork was being made", use: func(h *harness, _ func()) {
			<-h.ForkPoints.returned
		}},
		{name: "the point stopped standing meanwhile", bound: time.Hour, want: workspaceapi.ErrForkRefused, saying: "lapsed while the fork was being made", use: func(h *harness, _ func()) {
			h.ForkPoints.standsErr = workspaceapi.ErrForkPointPassed
		}},
		{name: "the caller left meanwhile", bound: time.Hour, want: context.Canceled, saying: "the caller went away", use: func(h *harness, leave func()) {
			leave()
			<-h.ForkPoints.returned
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t, func(d *Deps) { d.ForkHoldBound = tc.bound })
			h.ForkPoints.cut = &conversationv1.ForkCut{Through: &conversationv1.ConversationThrough{AtMs: 42}}
			h.ForkPoints.returned = make(chan error, 1)
			peers, address := peersOf(t, h)
			ctx, leave := context.WithCancel(context.Background())
			defer leave()
			var at int64

			// Act
			err := peers.Hold(ctx, address, testWorkspaceID, func(_ context.Context, cut *conversationv1.ForkCut) error {
				at = cut.GetThrough().GetAtMs()
				tc.use(h, leave)
				return nil
			})

			// Assert
			if at != 42 {
				t.Fatalf("the fork was made at %d, want the serving daemon's point", at)
			}
			if !errors.Is(err, tc.want) || err != nil && !strings.Contains(err.Error(), tc.saying) {
				t.Fatalf("Hold = %v, want %v saying %q", err, tc.want, tc.saying)
			}
		})
	}
}

func TestAnotherDaemonsWaitFollowsAParentWhoseDaemonStops(t *testing.T) {
	// Arrange
	h := newHarness(t)
	waiting := make(chan struct{})
	h.ForkPoints.waiting = waiting
	peers, address := peersOf(t, h)
	ended := make(chan error, 1)
	go func() { ended <- peers.Await(context.Background(), address, testWorkspaceID) }()
	<-waiting

	// Act
	if err := h.Server.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Assert
	if err := <-ended; !errors.Is(err, workspaceapi.ErrForkParentMoved) {
		t.Fatalf("Await = %v, want the parent looked for again", err)
	}
}
