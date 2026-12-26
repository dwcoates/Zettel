package watcherrpc

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"connectrpc.com/connect"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"

	watcherv1 "zettel/proto/watcher/v1"
	"zettel/proto/watcher/v1/watcherv1connect"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/h2cserver"
	"zettel/daemon/internal/heldlistenertest"
	"zettel/daemon/internal/servicemain"
	"zettel/daemon/internal/tempdirs/tempdirstest"
)

// statusHandler answers GetSlackStatus with as many subscriptions as it
// names, which tells one server from another; every other rpc is
// unimplemented.
type statusHandler struct {
	watcherv1connect.UnimplementedWatcherHandler
	subscriptions int
}

func (h statusHandler) GetSlackStatus(context.Context, *connect.Request[watcherv1.GetSlackStatusRequest]) (*connect.Response[watcherv1.GetSlackStatusResponse], error) {
	return connect.NewResponse(&watcherv1.GetSlackStatusResponse{Result: &watcherv1.GetSlackStatusResponse_Success{Success: &watcherv1.GetSlackStatusSuccess{
		Subscriptions: make([]*watcherv1.SlackThreadSubscription, h.subscriptions)}}}), nil
}

// queuedCallBound bounds the call queued across the restart, from its send
// to its answer: measured worst 1.3ms over 7 runs (2026-11-30, idle host),
// plus a gate's 20ms goroutine stall (the persistent-wifi service's
// measurement, 2026-11-26), and the bound is two and a half times that.
const queuedCallBound = 55 * time.Millisecond

// served starts a Server over HANDLER on a held unix socket.
func served(t *testing.T, handler watcherv1connect.WatcherHandler) (string, *heldlistenertest.Listener, *Server) {
	t.Helper()
	held := heldlistenertest.Listen(t, filepath.Join(tempdirstest.ShortDir(t, "wt"), "w.sock"))
	srv := NewServer(handler, dlog.NewTestLogger())
	held.Serve(srv.Serve)
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	return held.Addr().String(), held, srv
}

func TestTheDaemonsClientReachesTheServiceOnItsSocket(t *testing.T) {
	// Arrange
	socket, _, _ := served(t, statusHandler{subscriptions: 1})
	rpc, closeIdle := Dial(socket)
	defer closeIdle()

	// Act
	resp, err := rpc.GetSlackStatus(context.Background(), connect.NewRequest(&watcherv1.GetSlackStatusRequest{}))

	// Assert
	if err != nil || len(resp.Msg.GetSuccess().GetSubscriptions()) != 1 {
		t.Fatalf("GetSlackStatus = %v, %v; want the service's answer", resp, err)
	}
}

func TestACallMadeWhileTheServiceRestartsIsServedByTheNextServer(t *testing.T) {
	// Arrange: the first server stops, and the held socket keeps the call.
	socket, held, first := served(t, statusHandler{subscriptions: 1})
	if err := first.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	rpc, closeIdle := Dial(socket)
	defer closeIdle()
	answered := make(chan int, 1)
	go func() {
		resp, err := rpc.GetSlackStatus(context.Background(), connect.NewRequest(&watcherv1.GetSlackStatusRequest{}))
		if err != nil {
			answered <- -1
			return
		}
		answered <- len(resp.Msg.GetSuccess().GetSubscriptions())
	}()

	// Act
	next := NewServer(statusHandler{subscriptions: 2}, dlog.NewTestLogger())
	held.Serve(next.Serve)
	t.Cleanup(func() { _ = next.Shutdown(context.Background()) })

	// Assert
	select {
	case got := <-answered:
		if got != 2 {
			t.Fatalf("the queued call answered %d subscriptions, want the next server's 2", got)
		}
	case <-time.After(queuedCallBound):
		t.Fatalf("the queued call was not answered within %v", queuedCallBound)
	}
}

func TestShutdownClosesEveryConnectionStillOpen(t *testing.T) {
	// Arrange
	socket, _, srv := served(t, statusHandler{subscriptions: 1})
	rpc, closeIdle := Dial(socket)
	defer closeIdle()
	if _, err := rpc.GetSlackStatus(context.Background(), connect.NewRequest(&watcherv1.GetSlackStatusRequest{})); err != nil {
		t.Fatal(err)
	}

	// Act
	err := srv.Shutdown(context.Background())

	// Assert
	open := srv.h2c.OpenConns()
	if err != nil || open != 0 {
		t.Fatalf("Shutdown = %v with %d connections open, want none", err, open)
	}
}

// hostHandler answers SubmitNotice with turn.
type hostHandler struct {
	watcherv1connect.UnimplementedWatcherHostHandler
	turn string
}

func (h hostHandler) SubmitNotice(context.Context, *connect.Request[watcherv1.SubmitNoticeRequest]) (*connect.Response[watcherv1.SubmitNoticeResponse], error) {
	return connect.NewResponse(&watcherv1.SubmitNoticeResponse{Result: &watcherv1.SubmitNoticeResponse_Success{Success: &watcherv1.SubmitNoticeSuccess{Turn: h.turn}}}), nil
}

// daemonAt serves the host service on loopback and writes its address as
// daemon.addr, answering the file's path.
func daemonAt(t *testing.T, turn string) string {
	t.Helper()
	return daemonServing(t, hostHandler{turn: turn})
}

// daemonServing is daemonAt for any host handler.
func daemonServing(t *testing.T, handler watcherv1connect.WatcherHostHandler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	path, h := watcherv1connect.NewWatcherHostHandler(handler)
	mux.Handle(path, h)
	srv := h2cserver.New(mux, servicemain.ReadHeaderTimeout, nil)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	addrPath := filepath.Join(t.TempDir(), "daemon.addr")
	if err := os.WriteFile(addrPath, []byte(ln.Addr().String()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return addrPath
}

func TestTheHostClientReachesTheDaemonDaemonAddrNames(t *testing.T) {
	// Arrange
	host, closeIdle := DialHost(daemonAt(t, "turn-9"))
	defer closeIdle()

	// Act
	resp, err := host.SubmitNotice(context.Background(), &watcherv1.SubmitNoticeRequest{})

	// Assert
	if err != nil || resp.GetSuccess().GetTurn() != "turn-9" {
		t.Fatalf("SubmitNotice = %v, %v; want the daemon's answer", resp, err)
	}
}

func TestAHostCallWhileNoDaemonIsAdvertisedFails(t *testing.T) {
	// Arrange
	addrPath := filepath.Join(t.TempDir(), "daemon.addr")
	if err := os.WriteFile(addrPath, []byte("\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	host, closeIdle := DialHost(addrPath)
	defer closeIdle()

	// Act
	_, err := host.SubmitNotice(context.Background(), &watcherv1.SubmitNoticeRequest{})

	// Assert
	if !errors.Is(err, ErrNoDaemon) {
		t.Fatalf("SubmitNotice = %v, want ErrNoDaemon", err)
	}
}

func TestAHostCallTheDaemonRefusesAnswersItsError(t *testing.T) {
	// Arrange: the host serves no SupersedeNotice.
	host, closeIdle := DialHost(daemonAt(t, "turn-9"))
	defer closeIdle()

	// Act
	resp, err := host.SupersedeNotice(context.Background(), &watcherv1.SupersedeNoticeRequest{})

	// Assert
	if resp != nil || connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Fatalf("SupersedeNotice = %v, %v; want the daemon's error alone", resp, err)
	}
}

// hotspotHandler serves WatchHotspot as the readings it names, then ends the
// stream cleanly.
type hotspotHandler struct {
	watcherv1connect.UnimplementedWatcherHostHandler
	readings []bool
}

func (h hotspotHandler) WatchHotspot(_ context.Context, _ *connect.Request[watcherv1.WatchHotspotRequest], stream *connect.ServerStream[watcherv1.WatchHotspotResponse]) error {
	for _, on := range h.readings {
		resp := &watcherv1.WatchHotspotResponse{Reading: &watcherv1.WatchHotspotResponse_Off{Off: &watcherv1.WatchHotspotOff{}}}
		if on {
			resp = &watcherv1.WatchHotspotResponse{Reading: &watcherv1.WatchHotspotResponse_On{On: &watcherv1.WatchHotspotOn{}}}
		}
		if err := stream.Send(resp); err != nil {
			return err
		}
	}
	return nil
}

func TestWatchHotspotHandsEveryReadingThenReportsTheCleanEnd(t *testing.T) {
	// Arrange
	host, closeIdle := DialHost(daemonServing(t, hotspotHandler{readings: []bool{false, true, false}}))
	defer closeIdle()
	var got []bool

	// Act
	err := host.WatchHotspot(context.Background(), func(on bool) { got = append(got, on) })

	// Assert
	if !errors.Is(err, ErrHotspotWatchEnded) {
		t.Fatalf("WatchHotspot = %v, want ErrHotspotWatchEnded", err)
	}
	if len(got) != 3 || got[0] || !got[1] || got[2] {
		t.Fatalf("readings = %v, want [false true false]", got)
	}
}

func TestWatchHotspotAnswersTheDaemonsRefusal(t *testing.T) {
	// Arrange: the host serves no WatchHotspot.
	host, closeIdle := DialHost(daemonAt(t, "turn-9"))
	defer closeIdle()
	called := false

	// Act
	err := host.WatchHotspot(context.Background(), func(bool) { called = true })

	// Assert
	if connect.CodeOf(err) != connect.CodeUnimplemented || called {
		t.Fatalf("WatchHotspot = %v (readings handed: %v), want the daemon's Unimplemented and no reading", err, called)
	}
}

func TestWatchHotspotWhileNoDaemonIsAdvertisedFails(t *testing.T) {
	// Arrange
	addrPath := filepath.Join(t.TempDir(), "daemon.addr")
	if err := os.WriteFile(addrPath, []byte("\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	host, closeIdle := DialHost(addrPath)
	defer closeIdle()

	// Act
	err := host.WatchHotspot(context.Background(), func(bool) {})

	// Assert
	if !errors.Is(err, ErrNoDaemon) {
		t.Fatalf("WatchHotspot = %v, want ErrNoDaemon", err)
	}
}

func TestDaemonAbsent(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "daemon.addr names none", err: connect.NewError(connect.CodeUnavailable, ErrNoDaemon), want: true},
		{name: "nothing listens", err: connect.NewError(connect.CodeUnavailable, syscall.ECONNREFUSED), want: true},
		{name: "a call the daemon reset", err: connect.NewError(connect.CodeUnavailable, syscall.ECONNRESET)},
		{name: "a daemon that does not accept", err: connect.NewError(connect.CodeUnavailable, syscall.ETIMEDOUT)},
		{name: "a daemon's refusal", err: connect.NewError(connect.CodeUnimplemented, errors.New("no such verb"))},
		{name: "a daemon's clean end", err: ErrHotspotWatchEnded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act and Assert
			if got := DaemonAbsent(tt.err); got != tt.want {
				t.Fatalf("DaemonAbsent(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestDaemonLeft(t *testing.T) {
	// Arrange: a daemon that takes the connection and resets it unanswered.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		// The client's first bytes are left unread, and no time is given to
		// send what is unsent, so the close is a reset.
		_, _ = conn.Read(make([]byte, 1))
		_ = conn.(*net.TCPConn).SetLinger(0)
		_ = conn.Close()
	}()
	addrPath := filepath.Join(t.TempDir(), "daemon.addr")
	if err := os.WriteFile(addrPath, []byte(ln.Addr().String()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	host, closeIdle := DialHost(addrPath)
	defer closeIdle()

	// Act
	err = host.WatchHotspot(context.Background(), func(bool) {})

	// Assert
	if !DaemonLeft(err) || DaemonAbsent(err) {
		t.Fatalf("WatchHotspot = %v, want the reset told apart from an absent daemon", err)
	}
	if !DaemonLeft(connect.NewError(connect.CodeUnavailable, syscall.EPIPE)) {
		t.Fatal("a write after the reset does not read as the reset")
	}
	if DaemonLeft(ErrNoDaemon) {
		t.Fatal("no daemon reads as one that left")
	}
}

func TestAHostCallWithNoDaemonUpReadsAsAbsent(t *testing.T) {
	tests := []struct {
		name string
		// advertise leaves daemon.addr at ADDRPATH as the case has it.
		advertise func(t *testing.T, addrPath string)
	}{
		{name: "daemon.addr was withdrawn", advertise: func(*testing.T, string) {}},
		{name: "daemon.addr names an address nothing listens at", advertise: func(t *testing.T, addrPath string) {
			// Port 1 is privileged and outside the range the kernel hands
			// out, so no other test's listener is ever at it.
			if err := os.WriteFile(addrPath, []byte("127.0.0.1:1\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			addrPath := filepath.Join(t.TempDir(), "daemon.addr")
			tt.advertise(t, addrPath)
			host, closeIdle := DialHost(addrPath)
			defer closeIdle()

			// Act
			err := host.WatchHotspot(context.Background(), func(bool) {})

			// Assert
			if !DaemonAbsent(err) {
				t.Fatalf("WatchHotspot = %v, want the daemon read as absent", err)
			}
		})
	}
}

func TestAHostCallWhoseAdvertisementCannotBeReadIsNotAbsence(t *testing.T) {
	// Arrange: daemon.addr is a directory.
	host, closeIdle := DialHost(t.TempDir())
	defer closeIdle()

	// Act
	err := host.WatchHotspot(context.Background(), func(bool) {})

	// Assert
	if err == nil || DaemonAbsent(err) {
		t.Fatalf("WatchHotspot = %v, want the unreadable advertisement as a failure of its own", err)
	}
}

// standingDownHost answers every intake with a stand-down.
type standingDownHost struct {
	watcherv1connect.UnimplementedWatcherHostHandler
}

func (standingDownHost) CreateIntake(context.Context, *connect.Request[watcherv1.CreateIntakeRequest]) (*connect.Response[watcherv1.CreateIntakeResponse], error) {
	return nil, StandingDown(errors.New("handing over"))
}

func TestAStandDownReadsBackAcrossTheWire(t *testing.T) {
	// Arrange
	_, handler := watcherv1connect.NewWatcherHostHandler(standingDownHost{})
	served := httptest.NewServer(handler)
	defer served.Close()
	host := NewHostClient(watcherv1connect.NewWatcherHostClient(served.Client(), served.URL))

	// Act
	_, err := host.CreateIntake(context.Background(), &watcherv1.CreateIntakeRequest{})

	// Assert
	if !DaemonStandingDown(err) || DaemonAbsent(err) || DaemonLeft(err) {
		t.Fatalf("CreateIntake = %v, want the daemon's own stand-down", err)
	}
	if DaemonStandingDown(connect.NewError(connect.CodeUnavailable, errors.New("busy"))) || DaemonStandingDown(nil) {
		t.Fatal("an answer that says no stand-down reads as one")
	}
}

func TestADaemonThatDiesMidCallReadsAsLeft(t *testing.T) {
	// Arrange: a daemon whose connection closes while it works on the call.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h2c.NewHandler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_ = r.Context().Value(connKey{}).(net.Conn).Close()
		<-r.Context().Done()
	}), &http2.Server{}), ConnContext: func(ctx context.Context, c net.Conn) context.Context { return context.WithValue(ctx, connKey{}, c) }}
	served := make(chan struct{})
	go func() { defer close(served); _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close(); <-served }()
	addrPath := filepath.Join(t.TempDir(), "daemon.addr")
	if err := os.WriteFile(addrPath, []byte(ln.Addr().String()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	host, closeIdle := DialHost(addrPath)
	defer closeIdle()

	// Act
	_, err = host.CreateIntake(context.Background(), &watcherv1.CreateIntakeRequest{})

	// Assert
	if !DaemonLeft(err) || DaemonAbsent(err) {
		t.Fatalf("CreateIntake = %v, want a daemon that left", err)
	}
	if !DaemonLeft(connect.NewError(connect.CodeUnavailable, http2.GoAwayError{})) {
		t.Fatal("a GOAWAY does not read as a daemon that left")
	}
}

// connKey carries a request's connection.
type connKey struct{}
