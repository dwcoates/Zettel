package promptroute

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"syscall"
	"testing"

	"connectrpc.com/connect"

	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/promptapi"
	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/proto/zettel/v1/zettelv1connect"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/daemonpeers"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
)

const (
	ws     = ids.WorkspaceID("ws-alice")
	notice = conversationv1.PromptOrigin_PROMPT_ORIGIN_WORKSPACE_NOTICE
)

// fakeLocal is this daemon's own prompt handler.
type fakeLocal struct {
	err     error
	onCall  func()
	submits int
}

func (f *fakeLocal) Submit(context.Context, ids.WorkspaceID, *conversationv1.UserSaid, string, conversationv1.PromptOrigin, *ids.WorkspaceID, promptstate.Delivery, *feedid.Ref) (promptapi.Outcome, error) {
	f.submits++
	if f.onCall != nil {
		f.onCall()
	}
	return promptapi.Outcome{Turn: "turn-here"}, f.err
}

// fakeServing is this daemon's standing toward the workspace.
type fakeServing struct {
	standing  deployapi.Standing
	adopted   deployapi.Standing
	awaitErr  error
	awaits    int
	successor string
	// moveEnds are what each wait for a move's end does before it answers, in
	// order; past the last a wait answers at once. settleErr is each one's error.
	moveEnds  []func(*fakeServing)
	settleErr error
	settles   int
}

func (f *fakeServing) Standing(ids.WorkspaceID) deployapi.Standing { return f.standing }

func (f *fakeServing) AwaitAdopted(context.Context, ids.WorkspaceID) (deployapi.Standing, error) {
	f.awaits++
	return f.adopted, f.awaitErr
}

func (f *fakeServing) AwaitMoveSettled(context.Context, ids.WorkspaceID) (deployapi.Standing, error) {
	f.settles++
	if len(f.moveEnds) > 0 {
		end := f.moveEnds[0]
		f.moveEnds = f.moveEnds[1:]
		end(f)
	}
	return f.standing, f.settleErr
}

func (f *fakeServing) SuccessorAddress() string { return f.successor }

// other is another daemon answering SubmitPrompt.
type other struct {
	address string
	answer  *zettelv1.SubmitPromptResponse
	asked   []*zettelv1.SubmitPromptRequest
	headers []http.Header
}

func turnAnswer(turn string) *zettelv1.SubmitPromptResponse {
	return &zettelv1.SubmitPromptResponse{Result: &zettelv1.SubmitPromptResponse_Success{Success: &zettelv1.SubmitPromptSuccess{
		Outcome: &zettelv1.SubmitPromptSuccess_Turn{Turn: &zettelv1.SubmitPromptTurn{Turn: &conversationv1.TurnId{Value: turn}}},
	}}}
}

func refusedAnswer(e *zettelv1.SubmitPromptError) *zettelv1.SubmitPromptResponse {
	return &zettelv1.SubmitPromptResponse{Result: &zettelv1.SubmitPromptResponse_Error{Error: e}}
}

func newOther(t *testing.T, answer *zettelv1.SubmitPromptResponse) *other {
	t.Helper()
	o := &other{answer: answer}
	mux := http.NewServeMux()
	mux.Handle(zettelv1connect.ZettelSubmitPromptProcedure, connect.NewUnaryHandler(zettelv1connect.ZettelSubmitPromptProcedure,
		func(_ context.Context, req *connect.Request[zettelv1.SubmitPromptRequest]) (*connect.Response[zettelv1.SubmitPromptResponse], error) {
			o.asked = append(o.asked, req.Msg)
			o.headers = append(o.headers, req.Header())
			return connect.NewResponse(o.answer), nil
		}))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	o.address = strings.TrimPrefix(srv.URL, "http://")
	return o
}

// goneAddress is a loopback address nothing listens on any longer.
func goneAddress(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

type fixture struct {
	router  *Router
	local   *fakeLocal
	serving *fakeServing
	log     *dlog.TestLogger
	// row is the address of the daemon the serving row names, empty for none.
	row    string
	rowErr error
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{local: &fakeLocal{}, serving: &fakeServing{}, log: dlog.NewTestLogger()}
	router, err := New(Deps{
		Local: f.local, Serving: f.serving, Client: http.DefaultClient, Log: f.log,
		ServingElsewhere: func(context.Context, ids.WorkspaceID) (string, bool, error) {
			return f.row, f.row != "", f.rowErr
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	f.router = router
	return f
}

func (f *fixture) submit() (promptapi.Outcome, error) {
	said := &conversationv1.UserSaid{}
	return f.router.Submit(context.Background(), ws, said, "key-1", notice, nil, promptstate.DeliveryDeferred, nil)
}

func TestAPromptGoesToTheDaemonThatServesItsWorkspace(t *testing.T) {
	tests := []struct {
		name       string
		standing   deployapi.Standing
		adopted    deployapi.Standing
		row        bool
		successor  bool
		wantTurn   ids.TurnID
		wantAwaits int
	}{
		{name: "a workspace this daemon serves is submitted here", standing: deployapi.StandingOwned, wantTurn: "turn-here"},
		{name: "a workspace an older daemon still serves is submitted there", standing: deployapi.StandingNotYetAdopted, row: true, wantTurn: "turn-there"},
		{name: "a workspace whose adoption is under way here is submitted here once it lands", standing: deployapi.StandingNotYetAdopted, adopted: deployapi.StandingOwned, wantTurn: "turn-here", wantAwaits: 1},
		{name: "a workspace handed on is submitted to the daemon its row names", standing: deployapi.StandingTransferringAway, row: true, wantTurn: "turn-there"},
		{name: "a workspace handed on and not yet claimed is submitted to the successor", standing: deployapi.StandingTransferringAway, successor: true, wantTurn: "turn-there"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			there := newOther(t, turnAnswer("turn-there"))
			f.serving.standing, f.serving.adopted = tt.standing, tt.adopted
			if tt.row {
				f.row = there.address
			}
			if tt.successor {
				f.serving.successor = there.address
			}

			// Act
			got, err := f.submit()

			// Assert
			if err != nil || got.Turn != tt.wantTurn {
				t.Fatalf("Submit = %+v, %v; want turn %s", got, err, tt.wantTurn)
			}
			if f.local.submits+len(there.asked) != 1 {
				t.Fatalf("submitted %d times here and %d there, want once in all", f.local.submits, len(there.asked))
			}
			if f.serving.awaits != tt.wantAwaits {
				t.Fatalf("adoption awaited %d times, want %d", f.serving.awaits, tt.wantAwaits)
			}
		})
	}
}

func TestAForwardedPromptCarriesWhatWasSubmitted(t *testing.T) {
	// Arrange
	f := newFixture(t)
	there := newOther(t, turnAnswer("turn-there"))
	f.serving.standing, f.row = deployapi.StandingNotYetAdopted, there.address

	// Act
	if _, err := f.submit(); err != nil {
		t.Fatalf("Submit: %v", err)
	}

	// Assert
	req, header := there.asked[0], there.headers[0]
	if req.GetWorkspace().GetId() != string(ws) || req.GetIdempotencyKey() != "key-1" || req.GetOrigin() != notice ||
		req.GetDelivery() != zettelv1.SubmitPromptDelivery_SUBMIT_PROMPT_DELIVERY_DEFERRED {
		t.Fatalf("request = %v, want the workspace, key, origin and delivery submitted", req)
	}
	if header.Get(daemonpeers.ForwardedHeader) == "" || header.Get(DaemonPromptHeader) == "" {
		t.Fatalf("headers = %v, want the forwarded and daemon-prompt marks", header)
	}
	if _, ok := dlog.FindRecord(f.log.Records(), dlog.RecordQuery{Level: "info", Operation: op,
		Message: "submitted the daemon's prompt to the daemon that serves its workspace"}); !ok {
		t.Fatalf("records = %+v, want the forward recorded", f.log.Records())
	}
}

func TestAPromptWhoseWorkspaceMovedOnTheWayFollowsIt(t *testing.T) {
	notAdopted := refusedAnswer(&zettelv1.SubmitPromptError{Reason: &zettelv1.SubmitPromptError_NotYetAdopted{NotYetAdopted: &zettelv1.SubmitPromptNotYetAdopted{}}})
	t.Run("the move sealed this daemon's queue", func(t *testing.T) {
		// Arrange
		f := newFixture(t)
		there := newOther(t, turnAnswer("turn-there"))
		f.local.err = bounce.ErrMovedAway
		f.local.onCall = func() { f.serving.standing, f.serving.successor = deployapi.StandingTransferringAway, there.address }

		// Act
		got, err := f.submit()

		// Assert
		if err != nil || got.Turn != "turn-there" || there.asked[0].GetIdempotencyKey() != "key-1" {
			t.Fatalf("Submit = %+v, %v; want the successor's turn under the same key", got, err)
		}
	})
	for _, tt := range []struct {
		name  string
		first func(t *testing.T) string
	}{
		{name: "the daemon asked does not serve it", first: func(t *testing.T) string { return newOther(t, notAdopted).address }},
		{name: "the daemon asked is gone", first: goneAddress},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the row names FIRST on the first read, THERE after.
			there := newOther(t, turnAnswer("turn-there"))
			rows := []string{tt.first(t), there.address}
			f := newFixture(t)
			f.serving.standing = deployapi.StandingTransferringAway
			f.router.deps.ServingElsewhere = func(context.Context, ids.WorkspaceID) (string, bool, error) {
				row := rows[0]
				rows = rows[1:]
				return row, true, nil
			}

			// Act
			got, err := f.submit()

			// Assert
			if err != nil || got.Turn != "turn-there" {
				t.Fatalf("Submit = %+v, %v; want the turn of the daemon it moved to", got, err)
			}
		})
	}
}

func TestAPromptNoDaemonTakesIsAnError(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name    string
		arrange func(t *testing.T, f *fixture)
		want    string
		is      error
		logged  bool
	}{
		{name: "the one daemon named does not serve it", is: ErrServedElsewhere, want: "transferring_away", arrange: func(t *testing.T, f *fixture) {
			f.serving.standing = deployapi.StandingNotYetAdopted
			f.row = newOther(t, refusedAnswer(&zettelv1.SubmitPromptError{Reason: &zettelv1.SubmitPromptError_TransferringAway{TransferringAway: &zettelv1.SubmitPromptTransferringAway{}}})).address
		}},
		{name: "the serving daemon refused it", want: "refused: unknown_workspace", arrange: func(t *testing.T, f *fixture) {
			f.serving.standing = deployapi.StandingNotYetAdopted
			f.row = newOther(t, refusedAnswer(&zettelv1.SubmitPromptError{Reason: &zettelv1.SubmitPromptError_UnknownWorkspace{UnknownWorkspace: &zettelv1.SubmitPromptUnknownWorkspace{}}})).address
		}},
		{name: "the workspace is disabled where it is served", is: promptapi.ErrWorkspaceDisabled, want: "refused:", arrange: func(t *testing.T, f *fixture) {
			f.serving.standing = deployapi.StandingNotYetAdopted
			f.row = newOther(t, refusedAnswer(&zettelv1.SubmitPromptError{Reason: &zettelv1.SubmitPromptError_WorkspaceDisabled{WorkspaceDisabled: &zettelv1.SubmitPromptWorkspaceDisabled{}}})).address
		}},
		{name: "the serving daemon's answer names no turn", want: "names no turn", arrange: func(t *testing.T, f *fixture) {
			f.serving.standing = deployapi.StandingNotYetAdopted
			f.row = newOther(t, &zettelv1.SubmitPromptResponse{}).address
		}},
		{name: "this daemon's own handler failed", is: boom, want: "boom", arrange: func(_ *testing.T, f *fixture) { f.local.err = boom }},
		{name: "the serving row could not be read", is: boom, want: "route", logged: true, arrange: func(_ *testing.T, f *fixture) {
			f.serving.standing, f.rowErr = deployapi.StandingNotYetAdopted, boom
		}},
		{name: "the adoption never landed", is: boom, want: "route", logged: true, arrange: func(_ *testing.T, f *fixture) {
			f.serving.standing, f.serving.awaitErr = deployapi.StandingNotYetAdopted, boom
		}},
		{name: "handed on with no successor named", want: "no successor is named", logged: true, arrange: func(_ *testing.T, f *fixture) {
			f.serving.standing = deployapi.StandingTransferringAway
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			tt.arrange(t, f)

			// Act
			_, err := f.submit()

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) || (tt.is != nil && !errors.Is(err, tt.is)) {
				t.Fatalf("Submit error = %v, want one naming %q", err, tt.want)
			}
			_, logged := dlog.FindRecord(f.log.Records(), dlog.RecordQuery{Level: "error", Operation: op})
			if logged != tt.logged {
				t.Fatalf("recorded at ERROR = %v, want %v: %+v", logged, tt.logged, f.log.Records())
			}
		})
	}
}

func TestAPromptThatIsNotTheDaemonsOwnIsRefused(t *testing.T) {
	sender := ids.WorkspaceID("ws-bob")
	tests := []struct {
		name   string
		sentBy *ids.WorkspaceID
		target *feedid.Ref
	}{
		{name: "one an agent sent", sentBy: &sender},
		{name: "one addressed to a sub-feed", target: &feedid.Ref{WS: ws}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)

			// Act
			_, err := f.router.Submit(context.Background(), ws, &conversationv1.UserSaid{}, "k", notice, tt.sentBy, promptstate.DeliveryDeferred, tt.target)

			// Assert
			if err == nil || f.local.submits != 0 {
				t.Fatalf("Submit = %v with %d submissions, want a refusal and none", err, f.local.submits)
			}
			if _, ok := dlog.FindRecord(f.log.Records(), dlog.RecordQuery{Level: "error", Operation: op, Message: "refused a prompt that is not the daemon's own"}); !ok {
				t.Fatalf("records = %+v, want the refusal at ERROR", f.log.Records())
			}
		})
	}
}

func TestNewRefusesEachMissingCollaborator(t *testing.T) {
	whole := func() Deps {
		return Deps{Local: &fakeLocal{}, Serving: &fakeServing{}, Client: http.DefaultClient, Log: dlog.NewTestLogger(),
			ServingElsewhere: func(context.Context, ids.WorkspaceID) (string, bool, error) { return "", false, nil }}
	}
	tests := map[string]func(*Deps){
		"local":   func(d *Deps) { d.Local = nil },
		"serving": func(d *Deps) { d.Serving = nil },
		"row":     func(d *Deps) { d.ServingElsewhere = nil },
		"client":  func(d *Deps) { d.Client = nil },
		"log":     func(d *Deps) { d.Log = nil },
	}
	for name, drop := range tests {
		t.Run(name, func(t *testing.T) {
			// Arrange
			deps := whole()
			drop(&deps)

			// Act
			_, err := New(deps)

			// Assert
			if err == nil {
				t.Fatal("New answered no error")
			}
		})
	}
}

// fakeQueue counts the supersessions that reach the queue.
type fakeQueue struct{ asked int }

func (q *fakeQueue) Supersede(context.Context, ids.WorkspaceID, ids.TurnID) (bool, error) {
	q.asked++
	return true, nil
}

func TestOnlyAServedWorkspacesNoticeIsRetired(t *testing.T) {
	tests := []struct {
		name     string
		standing deployapi.Standing
		want     bool
	}{
		{name: "served here", standing: deployapi.StandingOwned, want: true},
		{name: "still an older daemon's", standing: deployapi.StandingNotYetAdopted},
		{name: "handed on", standing: deployapi.StandingTransferringAway},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			queue, log := &fakeQueue{}, dlog.NewTestLogger()
			holds := NewHolds(queue, &fakeServing{standing: tt.standing}, log)

			// Act
			got, err := holds.Supersede(context.Background(), ws, "turn-1")

			// Assert
			if err != nil || got != tt.want || (queue.asked == 1) != tt.want {
				t.Fatalf("Supersede = %v, %v asking the queue %d times; want %v", got, err, queue.asked, tt.want)
			}
			if _, left := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Operation: op}); left == tt.want {
				t.Fatalf("records = %+v, want the notice left standing recorded exactly when it was", log.Records())
			}
		})
	}
}

func TestTargetGoneReadsARefusedConnection(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "a refused connection, as Connect wraps it", err: connect.NewError(connect.CodeUnavailable, &url.Error{Op: "Post", URL: "http://127.0.0.1:1", Err: syscall.ECONNREFUSED}), want: true},
		{name: "a target's own unavailable answer", err: connect.NewError(connect.CodeUnavailable, errors.New("the workspace is standing down"))},
		{name: "a cancelled call", err: context.Canceled},
		{name: "no error", err: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := TargetGone(tc.err); got != tc.want {
				t.Fatalf("TargetGone(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestRouteNamesTheDaemonThatServesAWorkspace(t *testing.T) {
	boom := errors.New("boom")
	cases := []struct {
		name     string
		serving  fakeServing
		elder    string
		readErr  error
		want     string
		wantErr  bool
		wantRead int
	}{
		{name: "owned is served here without a row read", serving: fakeServing{standing: deployapi.StandingOwned}},
		{name: "not adopted and a row naming an elder", serving: fakeServing{standing: deployapi.StandingNotYetAdopted}, elder: "elder:1", want: "elder:1", wantRead: 1},
		{name: "not adopted and released is waited for", serving: fakeServing{standing: deployapi.StandingNotYetAdopted, adopted: deployapi.StandingOwned}, wantRead: 1},
		{name: "a failed adoption wait", serving: fakeServing{standing: deployapi.StandingNotYetAdopted, awaitErr: boom}, wantErr: true, wantRead: 1},
		{name: "handed on and a row naming a newer daemon", serving: fakeServing{standing: deployapi.StandingTransferringAway, successor: "successor:1"}, elder: "newer:1", want: "newer:1", wantRead: 1},
		{name: "handed on and released is the successor's", serving: fakeServing{standing: deployapi.StandingTransferringAway, successor: "successor:1"}, want: "successor:1", wantRead: 1},
		{name: "handed on with no successor", serving: fakeServing{standing: deployapi.StandingTransferringAway}, wantErr: true, wantRead: 1},
		{name: "an unreadable row", serving: fakeServing{standing: deployapi.StandingTransferringAway}, readErr: boom, wantErr: true, wantRead: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			reads := 0
			read := func(context.Context, ids.WorkspaceID) (string, bool, error) {
				reads++
				return tc.elder, tc.elder != "", tc.readErr
			}
			serving := tc.serving

			// Act
			got, err := Route(context.Background(), &serving, read, "ws-1")

			// Assert
			if got != tc.want || (err != nil) != tc.wantErr || reads != tc.wantRead {
				t.Fatalf("Route = %q, %v after %d reads, want %q, error = %t, %d reads", got, err, reads, tc.want, tc.wantErr, tc.wantRead)
			}
		})
	}
}
