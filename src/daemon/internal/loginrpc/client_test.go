package loginrpc

import (
	"context"
	"errors"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"zettel/proto/login/v1/loginv1connect"

	"zettel/services/login/loginfixture"
	"zettel/services/login/loginfixture/loginfake"
	"zettel/shared/dlog"
	"zettel/shared/h2cclient/h2cclienttest"
	"zettel/shared/heldlistenertest"
	"zettel/shared/tempdirs/tempdirstest"
)

// awaitBound is a FAILURE bound on every wait below, never a synchronization
// device: each assertion waits on a channel.
const awaitBound = 15 * time.Second

// served starts the service's own server over manager and flows on a held unix
// socket and answers the socket's path, the held listener and the server.
func served(t *testing.T, manager loginfixture.Manager, flows *loginfixture.Flows, log dlog.Logger) (string, *heldlistenertest.Listener, *loginfixture.Server) {
	t.Helper()
	held := heldlistenertest.Listen(t, filepath.Join(tempdirstest.ShortDir(t, "lr"), "l.sock"))
	srv := loginfixture.NewServer(manager, flows, log)
	held.Serve(srv.Serve)
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	return held.Addr().String(), held, srv
}

// clientFor answers a Client of the service at socket, over a logger.
func clientFor(t *testing.T, socket string, log dlog.Logger) *Client {
	t.Helper()
	rpc, closeIdle := Dial(socket)
	c, err := NewClient(rpc, closeIdle, log)
	if err != nil {
		t.Fatalf("NewClient() = %v", err)
	}
	return c
}

// recorder is a FlowObserver that signals each event.
type recorder struct{ events chan string }

func newRecorder() *recorder { return &recorder{events: make(chan string, 32)} }

func (r *recorder) LoginOpened(dir string) { r.events <- "opened " + dir }
func (r *recorder) LoginEnded(dir string)  { r.events <- "ended " + dir }

func (r *recorder) await(t *testing.T, want string) {
	t.Helper()
	select {
	case got := <-r.events:
		if got != want {
			t.Fatalf("event = %q, want %q", got, want)
		}
	case <-time.After(awaitBound):
		t.Fatalf("no event %q within %v", want, awaitBound)
	}
}

func TestServerOpenAnswersSuccessAndSpawnFailure(t *testing.T) {
	tests := []struct {
		name       string
		openErr    error
		wantDetail string
	}{
		{name: "a started flow answers success"},
		{name: "a spawn that fails answers spawn_failed with the failure's text", openErr: errors.New("fork/exec /no/such/claude: no such file"), wantDetail: "/no/such/claude"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			manager := &loginfake.Manager{OpenErr: tt.openErr}
			socket, _, _ := served(t, manager, loginfixture.NewFlows(), dlog.NewTestLogger())
			client := clientFor(t, socket, dlog.NewTestLogger())

			// Act.
			err := client.Open(context.Background(), "/roots/a")

			// Assert.
			if tt.wantDetail == "" {
				if err != nil {
					t.Fatalf("Open() = %v, want nil", err)
				}
				if len(manager.Opened()) != 1 || manager.Opened()[0] != "/roots/a" {
					t.Fatalf("manager opened %v, want [/roots/a]", manager.Opened())
				}
				return
			}
			var failed *SpawnFailed
			if !errors.As(err, &failed) || failed.Detail != tt.openErr.Error() {
				t.Fatalf("Open() = %v, want SpawnFailed carrying %q", err, tt.openErr)
			}
		})
	}
}

func TestSendInputCarriesKeystrokesAndResizesAndTypesAnAbsentLogin(t *testing.T) {
	tests := []struct {
		name    string
		sendErr error
		send    func(c *Client) error
		wantErr error
		check   func(t *testing.T, m *loginfake.Manager)
	}{
		{name: "keystrokes reach the manager under the account root",
			send: func(c *Client) error { return c.SendKeystrokes(context.Background(), "/roots/a", []byte("y")) },
			check: func(t *testing.T, m *loginfake.Manager) {
				if len(m.Keys()) != 1 || m.Keys()[0] != "/roots/a:y" {
					t.Fatalf("manager keys = %v, want [/roots/a:y]", m.Keys())
				}
			}},
		{name: "a resize reaches the manager with its rows and columns",
			send: func(c *Client) error {
				return c.SendResize(context.Background(), "/roots/a", Resize{Rows: 50, Cols: 200})
			},
			check: func(t *testing.T, m *loginfake.Manager) {
				if len(m.Resizes()) != 1 || m.Resizes()[0].Rows != 50 || m.Resizes()[0].Cols != 200 {
					t.Fatalf("manager resizes = %v, want 50x200", m.Resizes())
				}
			}},
		{name: "keystrokes to an absent login are ErrNoLoginOpen",
			sendErr: loginfixture.ErrNoSession, wantErr: ErrNoLoginOpen,
			send: func(c *Client) error { return c.SendKeystrokes(context.Background(), "/roots/a", []byte("y")) }},
		{name: "a resize of an absent login is ErrNoLoginOpen",
			sendErr: loginfixture.ErrNoSession, wantErr: ErrNoLoginOpen,
			send: func(c *Client) error { return c.SendResize(context.Background(), "/roots/a", Resize{Rows: 1, Cols: 1}) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			manager := &loginfake.Manager{SendErr: tt.sendErr}
			socket, _, _ := served(t, manager, loginfixture.NewFlows(), dlog.NewTestLogger())
			client := clientFor(t, socket, dlog.NewTestLogger())

			// Act.
			err := tt.send(client)

			// Assert.
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("send = %v, want %v", err, tt.wantErr)
			}
			if tt.check != nil {
				tt.check(t, manager)
			}
		})
	}
}

func TestSendInputOfAFailingPtyIsAnErrorAndNotNoLoginOpen(t *testing.T) {
	// Arrange.
	manager := &loginfake.Manager{SendErr: errors.New("write /dev/ptmx: input/output error")}
	socket, _, _ := served(t, manager, loginfixture.NewFlows(), dlog.NewTestLogger())
	client := clientFor(t, socket, dlog.NewTestLogger())

	// Act.
	err := client.SendKeystrokes(context.Background(), "/roots/a", []byte("y"))

	// Assert.
	if err == nil || errors.Is(err, ErrNoLoginOpen) {
		t.Fatalf("SendKeystrokes() = %v, want a failure that is not ErrNoLoginOpen", err)
	}
}

func TestCloseAnAbsentLoginIsSuccessAndAFailureIsAnError(t *testing.T) {
	tests := []struct {
		name     string
		closeErr error
		wantErr  bool
	}{
		{name: "a closed flow is success"},
		{name: "an absent flow is success", closeErr: loginfixture.ErrNoSession},
		{name: "a close that fails is an error naming the failure", closeErr: errors.New("kill: no such process"), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			manager := &loginfake.Manager{CloseErr: tt.closeErr}
			socket, _, _ := served(t, manager, loginfixture.NewFlows(), dlog.NewTestLogger())
			client := clientFor(t, socket, dlog.NewTestLogger())

			// Act.
			err := client.Close(context.Background(), "/roots/a")

			// Assert.
			if (err != nil) != tt.wantErr {
				t.Fatalf("Close() = %v, wantErr %v", err, tt.wantErr)
			}
			if len(manager.Closed()) != 1 || manager.Closed()[0] != "/roots/a" {
				t.Fatalf("manager closed %v, want [/roots/a]", manager.Closed())
			}
		})
	}
}

func TestWatchStreamsBytesThenTheClosedFrameAndEnds(t *testing.T) {
	// Arrange.
	out := make(chan loginfixture.Output, 3)
	out <- loginfixture.Output{Bytes: []byte("hello")}
	out <- loginfixture.Output{Bytes: []byte(" world")}
	out <- loginfixture.Output{Closed: true}
	socket, _, _ := served(t, &loginfake.Manager{WatchOut: out}, loginfixture.NewFlows(), dlog.NewTestLogger())
	client := clientFor(t, socket, dlog.NewTestLogger())

	// Act.
	frames, err := client.Watch(context.Background(), "/roots/a")

	// Assert.
	if err != nil {
		t.Fatalf("Watch() = %v", err)
	}
	want := []Output{{Bytes: []byte("hello")}, {Bytes: []byte(" world")}, {Closed: true}}
	for i, w := range want {
		select {
		case got := <-frames:
			if string(got.Bytes) != string(w.Bytes) || got.Closed != w.Closed {
				t.Fatalf("frame %d = %+v, want %+v", i, got, w)
			}
		case <-time.After(awaitBound):
			t.Fatalf("no frame %d within %v", i, awaitBound)
		}
	}
	select {
	case _, ok := <-frames:
		if ok {
			t.Fatal("a frame followed the closed frame")
		}
	case <-time.After(awaitBound):
		t.Fatal("the channel stayed open after the closed frame")
	}
}

func TestWatchOfAnAbsentLoginIsErrNoLoginOpen(t *testing.T) {
	// Arrange.
	socket, _, _ := served(t, &loginfake.Manager{WatchErr: loginfixture.ErrNoSession}, loginfixture.NewFlows(), dlog.NewTestLogger())
	client := clientFor(t, socket, dlog.NewTestLogger())

	// Act.
	frames, err := client.Watch(context.Background(), "/roots/a")

	// Assert.
	if !errors.Is(err, ErrNoLoginOpen) || frames != nil {
		t.Fatalf("Watch() = (%v, %v), want ErrNoLoginOpen", frames, err)
	}
}

func TestWatchEndsWhenTheCallersContextEnds(t *testing.T) {
	// Arrange.
	out := make(chan loginfixture.Output, 1)
	out <- loginfixture.Output{Bytes: []byte("x")}
	socket, _, _ := served(t, &loginfake.Manager{WatchOut: out}, loginfixture.NewFlows(), dlog.NewTestLogger())
	client := clientFor(t, socket, dlog.NewTestLogger())
	ctx, cancel := context.WithCancel(context.Background())
	frames, err := client.Watch(ctx, "/roots/a")
	if err != nil {
		t.Fatalf("Watch() = %v", err)
	}
	<-frames

	// Act.
	cancel()

	// Assert.
	select {
	case _, ok := <-frames:
		if ok {
			t.Fatal("a frame arrived after the context ended")
		}
	case <-time.After(awaitBound):
		t.Fatal("the channel stayed open after the context ended")
	}
}

func TestACallThatCannotReachTheServiceIsRecordedOnceAndUnavailable(t *testing.T) {
	// Arrange: a socket nothing listens on.
	log := dlog.NewTestLogger()
	client := clientFor(t, filepath.Join(tempdirstest.ShortDir(t, "lr"), "none.sock"), log)

	// Act.
	err := client.Open(context.Background(), "/roots/a")

	// Assert.
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Open() = %v, want ErrUnavailable", err)
	}
	got := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opClientOpen})
	if len(got) != 1 || got[0].Context["config_dir"] != "/roots/a" {
		t.Fatalf("ERROR %s records = %+v, want one naming the account root", opClientOpen, got)
	}
}

func TestNewClientRefusesAMissingCollaborator(t *testing.T) {
	rpc, closeIdle := Dial("/nowhere.sock")
	tests := []struct {
		name string
		make func() (*Client, error)
	}{
		{"no service client", func() (*Client, error) { return NewClient(nil, closeIdle, dlog.NewTestLogger()) }},
		{"no way to close idle connections", func() (*Client, error) { return NewClient(rpc, nil, dlog.NewTestLogger()) }},
		{"no logger", func() (*Client, error) { return NewClient(rpc, closeIdle, nil) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := tt.make(); err == nil {
				t.Fatal("NewClient() = nil error, want a refusal")
			}
		})
	}
}

func TestFollowFlowsTellsTheStandingThenEachOpeningAndEnding(t *testing.T) {
	// Arrange: one flow is open before the follow connects.
	flows := loginfixture.NewFlows()
	flows.LoginOpened("/roots/a")
	socket, _, _ := served(t, &loginfake.Manager{}, flows, dlog.NewTestLogger())
	client := clientFor(t, socket, dlog.NewTestLogger())
	observer := newRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- client.FollowFlows(ctx, observer) }()

	// Act / Assert.
	observer.await(t, "opened /roots/a")
	flows.LoginOpened("/roots/b")
	observer.await(t, "opened /roots/b")
	flows.LoginEnded("/roots/a")
	observer.await(t, "ended /roots/a")
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("FollowFlows() = %v after its context ended, want nil", err)
	}
}

func TestFollowFlowsAfterAServiceRestartTellsTheEndingOfEveryFlowItLost(t *testing.T) {
	// Arrange: a flow stands, then the service restarts. Its ptys died with it,
	// so the next service starts with no flow: its standing is empty.
	first := loginfixture.NewFlows()
	first.LoginOpened("/roots/a")
	socket, held, firstServer := served(t, &loginfake.Manager{}, first, dlog.NewTestLogger())
	client := clientFor(t, socket, dlog.NewTestLogger())
	observer := newRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.FollowFlows(ctx, observer) }()
	observer.await(t, "opened /roots/a")

	// Act: the first service stops, and a second one serves the held socket.
	if err := firstServer.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown() = %v", err)
	}
	second := loginfixture.NewServer(&loginfake.Manager{}, loginfixture.NewFlows(), dlog.NewTestLogger())
	held.Serve(second.Serve)
	t.Cleanup(func() { _ = second.Shutdown(context.Background()) })

	// Assert: the follow, reconnected, learns the lost flow ended.
	observer.await(t, "ended /roots/a")
	cancel()
	<-done
}

func TestFollowFlowsEndsWithAnErrorWhenNoServiceEverServed(t *testing.T) {
	// Arrange: nothing listens, so a reopen would only spin.
	log := dlog.NewTestLogger()
	client := clientFor(t, filepath.Join(tempdirstest.ShortDir(t, "lr"), "none.sock"), log)

	// Act.
	err := client.FollowFlows(context.Background(), newRecorder())

	// Assert.
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("FollowFlows() = %v, want ErrUnavailable", err)
	}
	if got := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opClientWatchFlows}); len(got) != 1 {
		t.Fatalf("ERROR %s records = %+v, want the one", opClientWatchFlows, got)
	}
}

func TestReconcileTellsEndingsBeforeOpeningsAndOnlyTheDifference(t *testing.T) {
	tests := []struct {
		name     string
		known    []string
		standing []string
		want     []string
	}{
		{name: "an empty standing against nothing known tells nothing"},
		{name: "a root open now that was unknown is an opening", standing: []string{"/a"}, want: []string{"opened /a"}},
		{name: "a root known that is absent is an ending", known: []string{"/a"}, want: []string{"ended /a"}},
		{name: "a root in both is told nothing", known: []string{"/a"}, standing: []string{"/a"}},
		{name: "an ending is told before an opening", known: []string{"/a"}, standing: []string{"/b"}, want: []string{"ended /a", "opened /b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			open := map[string]struct{}{}
			for _, dir := range tt.known {
				open[dir] = struct{}{}
			}
			observer := newRecorder()

			// Act.
			reconcile(observer, open, tt.standing)

			// Assert.
			close(observer.events)
			var got []string
			for e := range observer.events {
				got = append(got, e)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("events = %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("events = %v, want %v", got, tt.want)
				}
			}
			if len(open) != len(tt.standing) {
				t.Fatalf("known roots = %v, want the standing %v", open, tt.standing)
			}
		})
	}
}

func TestFollowFlowsOutlivesAShortageAtItsDial(t *testing.T) {
	// Arrange: the host has no descriptor for the first dial.
	flows := loginfixture.NewFlows()
	flows.LoginOpened("/roots/a")
	socket, _, _ := served(t, &loginfake.Manager{}, flows, dlog.NewTestLogger())
	httpClient, closeIdle := h2cclienttest.RefusedDials(socket, 1, syscall.ENFILE)
	log := dlog.NewTestLogger()
	client, err := NewClient(loginv1connect.NewLoginClient(httpClient, "http://login.uds"), closeIdle, log)
	if err != nil {
		t.Fatalf("NewClient() = %v", err)
	}
	observer := newRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)

	// Act
	go func() { done <- client.FollowFlows(ctx, observer) }()
	observer.await(t, "opened /roots/a")
	cancel()

	// Assert
	if err := <-done; err != nil {
		t.Fatalf("FollowFlows() = %v, want it to outlive the shortage", err)
	}
	if got := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opClientWatchFlows}); len(got) != 1 {
		t.Fatalf("ERROR records = %+v, want the one refusal", got)
	}
}
