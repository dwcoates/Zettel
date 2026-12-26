package forkpeer

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/workspaceapi"
	conversationv1 "zettel/proto/conversation/v1"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/proto/zettel/v1/zettelv1connect"

	"zettel/daemon/internal/daemonpeers"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

const parent = ids.WorkspaceID("parent")

type fakeServing struct {
	standing  deployapi.Standing
	adopted   deployapi.Standing
	awaitErr  error
	successor string
}

func (f *fakeServing) Standing(ids.WorkspaceID) deployapi.Standing { return f.standing }

func (f *fakeServing) AwaitAdopted(context.Context, ids.WorkspaceID) (deployapi.Standing, error) {
	return f.adopted, f.awaitErr
}

func (f *fakeServing) SuccessorAddress() string { return f.successor }

// daemonDeps are complete peer deps: this daemon serves every workspace.
func daemonDeps() Deps {
	return Deps{
		Serving:          &fakeServing{standing: deployapi.StandingOwned},
		ServingElsewhere: elsewhere("", false, nil),
		AwaitLeft:        func(context.Context, ids.WorkspaceID, string) error { return nil },
		Client:           http.DefaultClient,
		Log:              dlog.NewTestLogger(),
	}
}

// elsewhere is a serving row's read that always answers the same.
func elsewhere(address string, ok bool, err error) func(context.Context, ids.WorkspaceID) (string, bool, error) {
	return func(context.Context, ids.WorkspaceID) (string, bool, error) { return address, ok, err }
}

func newPeers(t *testing.T, deps Deps) *Peers {
	t.Helper()
	p, err := New(deps)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return p
}

func TestNewRefusesAMissingCollaborator(t *testing.T) {
	cases := []struct {
		name  string
		strip func(*Deps)
	}{
		{name: "standing", strip: func(d *Deps) { d.Serving = nil }},
		{name: "serving row", strip: func(d *Deps) { d.ServingElsewhere = nil }},
		{name: "wait for an exit", strip: func(d *Deps) { d.AwaitLeft = nil }},
		{name: "client", strip: func(d *Deps) { d.Client = nil }},
		{name: "logger", strip: func(d *Deps) { d.Log = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			deps := daemonDeps()
			tc.strip(&deps)

			// Act
			p, err := New(deps)

			// Assert
			if err == nil || p != nil {
				t.Fatalf("New = %v, %v, want a refusal", p, err)
			}
		})
	}
}

func TestServedByNamesTheDaemonThatServesAWorkspace(t *testing.T) {
	boom := errors.New("boom")
	cases := []struct {
		name    string
		arrange func(*Deps)
		want    string
		wantErr bool
	}{
		{name: "an owned workspace is served here", arrange: func(*Deps) {}},
		{name: "one this daemon only takes for its own is the live daemon's its row names", arrange: func(d *Deps) {
			d.ServingElsewhere = elsewhere("elder:1", true, nil)
		}, want: "elder:1"},
		{name: "a row that cannot be read fails", arrange: func(d *Deps) { d.ServingElsewhere = elsewhere("", false, boom) }, wantErr: true},
		{name: "one an elder still holds is the elder's", arrange: func(d *Deps) {
			d.Serving = &fakeServing{standing: deployapi.StandingNotYetAdopted}
			d.ServingElsewhere = elsewhere("elder:1", true, nil)
		}, want: "elder:1"},
		{name: "one handed on is the successor's", arrange: func(d *Deps) {
			d.Serving = &fakeServing{standing: deployapi.StandingTransferringAway, successor: "successor:1"}
		}, want: "successor:1"},
		{name: "a route that cannot be told fails", arrange: func(d *Deps) {
			d.Serving = &fakeServing{standing: deployapi.StandingTransferringAway}
		}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			deps := daemonDeps()
			tc.arrange(&deps)
			p := newPeers(t, deps)

			// Act
			got, err := p.ServedBy(context.Background(), parent)

			// Assert
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Fatalf("ServedBy = %q, %v, want %q with error = %t", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

// server is another daemon answering the fork point calls: it sends answer (when
// set), then holds the call open until it is released or its caller leaves.
type server struct {
	zettelv1connect.UnimplementedZettelHandler
	answer        *zettelv1.HoldForkPointResponse
	releaseAnswer *zettelv1.ReleaseForkPointResponse
	releaseErr    error
	// holdErr and releaseSilent fail a question, and leave a release unanswered.
	holdErr       error
	releaseSilent bool
	// silent, when set, leaves every question unanswered until its caller goes.
	silent bool
	// ended is closed once a question's call has ended here.
	ended     chan struct{}
	asked     []*zettelv1.HoldForkPointRequest
	released  []string
	forwarded []string
	release   chan struct{}
	address   string
}

func (s *server) HoldForkPoint(ctx context.Context, req *connect.Request[zettelv1.HoldForkPointRequest], stream *connect.ServerStream[zettelv1.HoldForkPointResponse]) error {
	s.asked = append(s.asked, req.Msg)
	s.forwarded = append(s.forwarded, req.Header().Get(daemonpeers.ForwardedHeader))
	defer close(s.ended)
	if s.silent {
		<-ctx.Done()
		return ctx.Err()
	}
	if s.holdErr != nil || s.answer == nil {
		return s.holdErr
	}
	if err := stream.Send(s.answer); err != nil {
		return err
	}
	if s.answer.GetSuccess().GetHeld() == nil {
		return nil
	}
	select {
	case <-s.release:
	case <-ctx.Done():
	}
	return nil
}

func (s *server) ReleaseForkPoint(ctx context.Context, req *connect.Request[zettelv1.ReleaseForkPointRequest]) (*connect.Response[zettelv1.ReleaseForkPointResponse], error) {
	s.released = append(s.released, req.Msg.GetHoldId())
	s.forwarded = append(s.forwarded, req.Header().Get(daemonpeers.ForwardedHeader))
	if s.releaseSilent {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if s.releaseErr != nil {
		return nil, s.releaseErr
	}
	close(s.release)
	return connect.NewResponse(s.releaseAnswer), nil
}

// newServer starts the other daemon and the peers that dial it.
func newServer(t *testing.T, answer *zettelv1.HoldForkPointResponse) (*server, *Peers) {
	t.Helper()
	s := &server{answer: answer, release: make(chan struct{}), ended: make(chan struct{}), releaseAnswer: &zettelv1.ReleaseForkPointResponse{
		Result: &zettelv1.ReleaseForkPointResponse_Success{Success: &zettelv1.ReleaseForkPointSuccess{}},
	}}
	mux := http.NewServeMux()
	mux.Handle(zettelv1connect.NewZettelHandler(s))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	s.address = strings.TrimPrefix(srv.URL, "http://")
	deps := daemonDeps()
	deps.Client = srv.Client()
	return s, newPeers(t, deps)
}

func forkableAnswer() *zettelv1.HoldForkPointResponse {
	return &zettelv1.HoldForkPointResponse{Result: &zettelv1.HoldForkPointResponse_Success{Success: &zettelv1.HoldForkPointSuccess{
		Outcome: &zettelv1.HoldForkPointSuccess_Forkable{Forkable: &zettelv1.HoldForkPointForkable{}},
	}}}
}

func heldAnswer(holdID string) *zettelv1.HoldForkPointResponse {
	return heldAnswerAt(holdID, &conversationv1.ForkCut{Through: &conversationv1.ConversationThrough{AtMs: 77}})
}

func heldAnswerAt(holdID string, cut *conversationv1.ForkCut) *zettelv1.HoldForkPointResponse {
	return &zettelv1.HoldForkPointResponse{Result: &zettelv1.HoldForkPointResponse_Success{Success: &zettelv1.HoldForkPointSuccess{
		Outcome: &zettelv1.HoldForkPointSuccess_Held{Held: &zettelv1.HoldForkPointHeld{Cut: cut, HoldId: holdID}},
	}}}
}

func errorAnswer(e *zettelv1.HoldForkPointError) *zettelv1.HoldForkPointResponse {
	return &zettelv1.HoldForkPointResponse{Result: &zettelv1.HoldForkPointResponse_Error{Error: e}}
}

// calls are the three questions, each as one function of the address.
func calls(p *Peers) map[string]func(address string) error {
	ctx := context.Background()
	return map[string]func(string) error{
		"probe": func(a string) error { return p.Probe(ctx, a, parent) },
		"await": func(a string) error { return p.Await(ctx, a, parent) },
		"hold": func(a string) error {
			return p.Hold(ctx, a, parent, func(context.Context, *conversationv1.ForkCut) error { return nil })
		},
	}
}

func TestProbeAndAwaitAskTheServingDaemonTheirOwnQuestion(t *testing.T) {
	cases := []struct {
		name string
		want func(*zettelv1.HoldForkPointRequest) bool
	}{
		{name: "probe", want: func(r *zettelv1.HoldForkPointRequest) bool { return r.GetProbe() != nil }},
		{name: "await", want: func(r *zettelv1.HoldForkPointRequest) bool { return r.GetAwait() != nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			s, p := newServer(t, forkableAnswer())

			// Act
			err := calls(p)[tc.name](s.address)

			// Assert
			if err != nil {
				t.Fatalf("%s = %v", tc.name, err)
			}
			if len(s.asked) != 1 || !tc.want(s.asked[0]) || s.asked[0].GetWorkspace().GetId() != string(parent) {
				t.Fatalf("asked = %v, want one %s of the parent", s.asked, tc.name)
			}
			if !slices.Equal(s.forwarded, []string{"1"}) {
				t.Fatalf("forwarded headers = %v, want the call marked forwarded", s.forwarded)
			}
		})
	}
}

func TestEveryQuestionReadsTheServingDaemonsErrorArm(t *testing.T) {
	cases := []struct {
		name  string
		error *zettelv1.HoldForkPointError
		want  []error
		text  string
	}{
		{
			name:  "not served there",
			error: &zettelv1.HoldForkPointError{Cause: &zettelv1.HoldForkPointError_NotServedHere{NotServedHere: &zettelv1.HoldForkPointNotServedHere{}}},
			want:  []error{workspaceapi.ErrForkParentMoved},
		},
		{
			name:  "nothing finished",
			error: &zettelv1.HoldForkPointError{Cause: &zettelv1.HoldForkPointError_NothingFinished{NothingFinished: &zettelv1.HoldForkPointNothingFinished{}}},
			want:  []error{workspaceapi.ErrForkRefused, workspaceapi.ErrForkNothingFinished},
		},
		{
			name:  "no point",
			error: &zettelv1.HoldForkPointError{Cause: &zettelv1.HoldForkPointError_NoPoint{NoPoint: &zettelv1.HoldForkPointNoPoint{Detail: "the shim said no"}}},
			want:  []error{workspaceapi.ErrForkRefused},
			text:  "the shim said no",
		},
		{
			name:  "an unknown workspace",
			error: &zettelv1.HoldForkPointError{Cause: &zettelv1.HoldForkPointError_UnknownWorkspace{UnknownWorkspace: &zettelv1.HoldForkPointUnknownWorkspace{}}},
			want:  []error{workspaceapi.ErrForkRefused},
			text:  "it answered unknown_workspace",
		},
		{
			name:  "no reason at all",
			error: &zettelv1.HoldForkPointError{},
			want:  []error{workspaceapi.ErrForkRefused},
			text:  "neither a point nor why",
		},
	}
	for _, tc := range cases {
		for _, question := range []string{"probe", "await", "hold"} {
			t.Run(tc.name+"/"+question, func(t *testing.T) {
				// Arrange
				s, p := newServer(t, errorAnswer(tc.error))

				// Act
				err := calls(p)[question](s.address)

				// Assert
				for _, want := range tc.want {
					if !errors.Is(err, want) {
						t.Fatalf("%s = %v, want %v", question, err, want)
					}
				}
				if tc.text != "" && !strings.Contains(err.Error(), tc.text) {
					t.Fatalf("%s = %v, want the detail %q", question, err, tc.text)
				}
			})
		}
	}
}

func TestEveryQuestionRefusesAnAnswerItCannotUse(t *testing.T) {
	cases := []struct {
		name     string
		question string
		answer   *zettelv1.HoldForkPointResponse
		text     string
	}{
		{name: "a probe answered held", question: "probe", answer: heldAnswer(""), text: "a malformed answer"},
		{name: "a wait answered held", question: "await", answer: heldAnswer(""), text: "a malformed answer"},
		{name: "a hold answered forkable", question: "hold", answer: forkableAnswer(), text: "a malformed answer"},
		{name: "a hold with no id", question: "hold", answer: heldAnswer(""), text: "a malformed answer"},
		{name: "a hold with no point", question: "hold", answer: heldAnswerAt("hold-1", nil), text: "a malformed answer"},
		{name: "a call ended with no answer", question: "probe", answer: nil, text: "failed to answer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			s, p := newServer(t, tc.answer)

			// Act
			err := calls(p)[tc.question](s.address)

			// Assert
			if !errors.Is(err, workspaceapi.ErrForkRefused) || !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("%s = %v, want a refusal saying %q", tc.question, err, tc.text)
			}
		})
	}
}

// goneAddress is an address no daemon listens at any more.
func goneAddress(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return ln.Addr().String()
}

func TestADaemonThatNoLongerRunsServesTheParentNoMore(t *testing.T) {
	gone := goneAddress(t)
	for _, question := range []string{"probe", "await", "hold"} {
		t.Run(question, func(t *testing.T) {
			// Arrange
			p := newPeers(t, daemonDeps())

			// Act
			err := calls(p)[question](gone)

			// Assert
			if !errors.Is(err, workspaceapi.ErrForkParentMoved) || !strings.Contains(err.Error(), gone) {
				t.Fatalf("%s = %v, want the parent read as moved from %s", question, err, gone)
			}
		})
	}
}

func TestADaemonThatDoesNotAnswerRefusesTheForkAndSaysWhy(t *testing.T) {
	const bound = 20 * time.Millisecond
	cases := []struct {
		name     string
		question string
		arrange  func(s *server)
		text     string
	}{
		{name: "a probe out of time", question: "probe", arrange: func(s *server) { s.silent = true }, text: "did not answer within 20ms"},
		{name: "a hold out of time", question: "hold", arrange: func(s *server) { s.silent = true }, text: "did not answer within 20ms"},
		{name: "a daemon going away", question: "probe", arrange: func(s *server) { s.holdErr = connect.NewError(connect.CodeUnavailable, errors.New("going away")) }, text: "could not be reached"},
		{name: "a daemon that broke", question: "hold", arrange: func(s *server) { s.holdErr = connect.NewError(connect.CodeInternal, errors.New("boom")) }, text: "failed to answer"},
		{name: "a probe of an older version", question: "probe", text: "an older version of Zettel"},
		{name: "a hold on an older version", question: "hold", text: "an older version of Zettel"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			log := dlog.NewTestLogger()
			address := olderServer(t)
			deps := daemonDeps()
			if tc.arrange != nil {
				s, _ := newServer(t, nil)
				tc.arrange(s)
				address = s.address
				if s.silent {
					deps.AnswerBound = bound
				}
			}
			deps.Log = log

			// Act
			err := calls(newPeers(t, deps))[tc.question](address)

			// Assert
			if !errors.Is(err, workspaceapi.ErrForkRefused) || errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("%s = %v, want a refusal saying %q", tc.question, err, tc.text)
			}
			records := log.Records()
			if len(records) != 1 || records[0].Level != "error" || records[0].Context["address"] != address {
				t.Fatalf("records = %+v, want one error naming the address", records)
			}
		})
	}
}

func TestADaemonThatStopsServingWhileAskedServesTheParentNoMore(t *testing.T) {
	for _, question := range []string{"probe", "await", "hold"} {
		t.Run(question, func(t *testing.T) {
			// Arrange
			s, p := newServer(t, nil)
			s.holdErr = connect.NewError(connect.CodeCanceled, context.Canceled)

			// Act
			err := calls(p)[question](s.address)

			// Assert
			if !errors.Is(err, workspaceapi.ErrForkParentMoved) {
				t.Fatalf("%s = %v, want the parent read as moved", question, err)
			}
		})
	}
}

// stopping is a daemon that stops serving as it is asked, and peers whose wait
// for its exit is AWAITLEFT.
func stopping(t *testing.T, awaitLeft func(context.Context, ids.WorkspaceID, string) error) (*Peers, *dlog.TestLogger, string) {
	t.Helper()
	s, _ := newServer(t, nil)
	s.holdErr = connect.NewError(connect.CodeCanceled, context.Canceled)
	deps, log := daemonDeps(), dlog.NewTestLogger()
	deps.Log, deps.AwaitLeft = log, awaitLeft
	return newPeers(t, deps), log, s.address
}

func TestADaemonThatStoppedServingIsWaitedOutBeforeTheParentIsLookedForAgain(t *testing.T) {
	// Arrange
	var waited []string
	p, _, address := stopping(t, func(_ context.Context, ws ids.WorkspaceID, address string) error {
		waited = append(waited, address+" "+string(ws))
		return nil
	})

	// Act
	err := p.Probe(context.Background(), address, parent)

	// Assert
	if !errors.Is(err, workspaceapi.ErrForkParentMoved) || !slices.Equal(waited, []string{address + " " + string(parent)}) {
		t.Fatalf("Probe = %v after waiting for %v, want the daemon's exit waited for once", err, waited)
	}
}

func TestADaemonThatStoppedServingAndDoesNotExitRefusesTheFork(t *testing.T) {
	cases := []struct {
		name string
		wait func(ctx context.Context) error
		text string
	}{
		{name: "within the bound", text: "did not exit within 20ms", wait: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}},
		{name: "as far as can be told", text: "database locked", wait: func(context.Context) error { return errors.New("database locked") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p, log, address := stopping(t, func(ctx context.Context, _ ids.WorkspaceID, _ string) error { return tc.wait(ctx) })
			p.deps.LeaveBound = 20 * time.Millisecond

			// Act
			err := p.Probe(context.Background(), address, parent)

			// Assert
			if !errors.Is(err, workspaceapi.ErrForkRefused) || errors.Is(err, workspaceapi.ErrForkParentMoved) || !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("Probe = %v, want a refusal saying %q", err, tc.text)
			}
			if records := log.Records(); len(records) != 1 || records[0].Level != "error" {
				t.Fatalf("records = %+v, want one error", records)
			}
		})
	}
}

func TestACallerThatLeavesWhileADaemonExitsIsNoFailure(t *testing.T) {
	// Arrange
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	p, _, address := stopping(t, func(ctx context.Context, _ ids.WorkspaceID, _ string) error {
		leave()
		<-ctx.Done()
		return ctx.Err()
	})

	// Act
	err := p.Probe(ctx, address, parent)

	// Assert
	if !errors.Is(err, context.Canceled) || errors.Is(err, workspaceapi.ErrForkRefused) || errors.Is(err, workspaceapi.ErrForkParentMoved) {
		t.Fatalf("Probe = %v, want the caller's own leaving", err)
	}
}

// olderServer is a daemon of a version without the fork point calls.
func olderServer(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func TestACallerThatLeavesIsNoFailure(t *testing.T) {
	cases := []struct {
		name string
		ask  func(p *Peers, ctx context.Context, address string) error
		want int
	}{
		{name: "probe", want: 1, ask: func(p *Peers, ctx context.Context, a string) error { return p.Probe(ctx, a, parent) }},
		{name: "await", want: 0, ask: func(p *Peers, ctx context.Context, a string) error { return p.Await(ctx, a, parent) }},
		{name: "hold", want: 1, ask: func(p *Peers, ctx context.Context, a string) error {
			return p.Hold(ctx, a, parent, func(context.Context, *conversationv1.ForkCut) error { return nil })
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			s, _ := newServer(t, nil)
			log := dlog.NewTestLogger()
			deps := daemonDeps()
			deps.Log = log
			ctx, leave := context.WithCancel(context.Background())
			leave()

			// Act
			err := tc.ask(newPeers(t, deps), ctx, s.address)

			// Assert
			if !errors.Is(err, context.Canceled) || errors.Is(err, workspaceapi.ErrForkRefused) {
				t.Fatalf("%s = %v, want the caller's own cancellation", tc.name, err)
			}
			records := log.Records()
			if len(records) != tc.want || tc.want == 1 && records[0].Level != "info" {
				t.Fatalf("records = %+v, want %d at info", records, tc.want)
			}
		})
	}
}

func TestHoldUsesThePointThenReleasesTheHold(t *testing.T) {
	// Arrange
	s, p := newServer(t, heldAnswer("hold-1"))
	var at int64
	var releasedBeforeUse int

	// Act
	err := p.Hold(context.Background(), s.address, parent, func(_ context.Context, cut *conversationv1.ForkCut) error {
		at, releasedBeforeUse = cut.GetThrough().GetAtMs(), len(s.released)
		return nil
	})

	// Assert
	if err != nil {
		t.Fatalf("Hold: %v", err)
	}
	if at != 77 || releasedBeforeUse != 0 || !slices.Equal(s.released, []string{"hold-1"}) {
		t.Fatalf("used at %d after %d releases, released = %v", at, releasedBeforeUse, s.released)
	}
}

func TestHoldAnswersTheUsesOwnFailureWithoutReleasing(t *testing.T) {
	// Arrange
	s, p := newServer(t, heldAnswer("hold-1"))
	boom := errors.New("boom")

	// Act
	err := p.Hold(context.Background(), s.address, parent, func(context.Context, *conversationv1.ForkCut) error { return boom })

	// Assert: ending the call is what lets the hold go, at once.
	<-s.ended
	if !errors.Is(err, boom) || len(s.released) != 0 {
		t.Fatalf("Hold = %v, released = %v, want the use's failure and no release", err, s.released)
	}
}

func TestHoldRefusesAForkWhoseReleaseDidNotProveTheHold(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(*server)
		text    string
	}{
		{name: "the hold lapsed", arrange: func(s *server) {
			s.releaseAnswer = &zettelv1.ReleaseForkPointResponse{Result: &zettelv1.ReleaseForkPointResponse_Error{
				Error: &zettelv1.ReleaseForkPointError{Cause: &zettelv1.ReleaseForkPointError_Lapsed{Lapsed: &zettelv1.ReleaseForkPointLapsed{}}},
			}}
		}, text: "the parent's hold or its fork point lapsed"},
		{name: "the release could not be made", arrange: func(s *server) {
			s.releaseErr = connect.NewError(connect.CodeUnavailable, errors.New("going away"))
		}, text: "going away"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			s, p := newServer(t, heldAnswer("hold-1"))
			tc.arrange(s)

			// Act
			err := p.Hold(context.Background(), s.address, parent, func(context.Context, *conversationv1.ForkCut) error { return nil })

			// Assert
			if !errors.Is(err, workspaceapi.ErrForkRefused) || !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("Hold = %v, want a refusal saying %q", err, tc.text)
			}
		})
	}
}

func TestAReleaseNotAnsweredWithinTheBoundRefusesTheFork(t *testing.T) {
	// Arrange: the bound is shortened only once the point is held, so it is the
	// release alone that runs out of it.
	s, p := newServer(t, heldAnswer("hold-1"))
	s.releaseSilent = true

	// Act
	err := p.Hold(context.Background(), s.address, parent, func(context.Context, *conversationv1.ForkCut) error {
		p.deps.AnswerBound = 20 * time.Millisecond
		return nil
	})

	// Assert
	if !errors.Is(err, workspaceapi.ErrForkRefused) || !strings.Contains(err.Error(), "did not answer within 20ms") {
		t.Fatalf("Hold = %v, want a refusal naming the bound", err)
	}
}

func TestAnAnswerBoundIsDefaulted(t *testing.T) {
	cases := []struct {
		name string
		set  time.Duration
		want time.Duration
	}{
		{name: "unset", want: DefaultAnswerBound},
		{name: "set", set: time.Minute, want: time.Minute},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			deps := daemonDeps()
			deps.AnswerBound = tc.set

			// Act
			p := newPeers(t, deps)

			// Assert
			if p.deps.AnswerBound != tc.want {
				t.Fatalf("AnswerBound = %v, want %v", p.deps.AnswerBound, tc.want)
			}
		})
	}
}
