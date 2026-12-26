package wifirpc

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"connectrpc.com/connect"

	persistentwifiv1 "zettel/proto/persistentwifi/v1"
	"zettel/proto/persistentwifi/v1/persistentwifiv1connect"

	"zettel/services/wifi/wififixture/wififake"
	"zettel/shared/dlog"
	"zettel/shared/h2cclient"
	"zettel/shared/heldlistenertest"
	"zettel/shared/tempdirs/tempdirstest"
)

// shortDir is a directory whose path fits a unix socket's length limit.
func shortDir(t *testing.T) string { return tempdirstest.ShortDir(t, "wr") }

// dialRPC is a raw client of the service on its socket.
func dialRPC(socket string) persistentwifiv1connect.PersistentWifiClient {
	transport := h2cclient.UnixTransport(socket, nil)
	return persistentwifiv1connect.NewPersistentWifiClient(&http.Client{Transport: transport}, "http://persistent-wifi.uds")
}

// served starts a Server over controller on a held unix socket and answers the
// socket's path and the server.
func served(t *testing.T, controller Controller, log dlog.Logger) (string, *Server) {
	t.Helper()
	held := heldlistenertest.Listen(t, filepath.Join(shortDir(t), "w.sock"))
	srv := NewServer(controller, log, NewPeers())
	held.Serve(srv.Serve)
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	return held.Addr().String(), srv
}

func TestServerUpdateModePassesTheRequestThroughAndAnswersTheControllersResponse(t *testing.T) {
	// Arrange
	controller := &wififake.Controller{Response: &persistentwifiv1.UpdatePersistentWifiModeResponse{Result: &persistentwifiv1.UpdatePersistentWifiModeResponse_Success{
		Success: &persistentwifiv1.UpdatePersistentWifiModeSuccess{State: wififake.Standing(true)}}}}
	socket, _ := served(t, controller, dlog.NewTestLogger())
	rpc := dialRPC(socket)

	// Act
	resp, err := rpc.UpdateMode(context.Background(), connect.NewRequest(&persistentwifiv1.UpdateModeRequest{Request: wififake.TurnOn()}))

	// Assert
	if err != nil {
		t.Fatalf("UpdateMode() error = %v", err)
	}
	if resp.Msg.GetResponse().GetSuccess().GetState().GetOn() == nil {
		t.Fatalf("response = %v, want the controller's success", resp.Msg)
	}
	if len(controller.Requests()) != 1 || controller.Requests()[0].GetOn() == nil {
		t.Fatalf("controller saw %v, want the one on request", controller.Requests())
	}
}

func TestServerUpdateModeRefusesARequestWithNoActionAndRecordsIt(t *testing.T) {
	// Arrange
	controller := &wififake.Controller{}
	log := dlog.NewTestLogger()
	socket, _ := served(t, controller, log)

	// Act
	_, err := dialRPC(socket).UpdateMode(context.Background(), connect.NewRequest(&persistentwifiv1.UpdateModeRequest{Request: &persistentwifiv1.UpdatePersistentWifiModeRequest{}}))

	// Assert
	var cerr *connect.Error
	if !errors.As(err, &cerr) || cerr.Code() != connect.CodeInvalidArgument {
		t.Fatalf("error = %v, want InvalidArgument", err)
	}
	if len(controller.Requests()) != 0 {
		t.Fatalf("the controller was handed %v, want nothing", controller.Requests())
	}
	if got := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opUpdate}); len(got) != 1 {
		t.Fatalf("ERROR records = %+v, want the one refusal", got)
	}
}

func TestServerWatchStandingSendsTheCurrentStandingThenEveryChange(t *testing.T) {
	// Arrange
	controller := &wififake.Controller{}
	controller.Topic().Publish(wififake.Standing(false))
	socket, _ := served(t, controller, dlog.NewTestLogger())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := dialRPC(socket).WatchStanding(ctx, connect.NewRequest(&persistentwifiv1.WatchStandingRequest{}))
	if err != nil {
		t.Fatalf("WatchStanding() error = %v", err)
	}
	defer func() { cancel(); _ = stream.Close() }()

	// Act
	first := stream.Receive()
	firstOff := stream.Msg().GetStanding().GetOff() != nil
	controller.Topic().Publish(wififake.Standing(true))
	second := stream.Receive()

	// Assert
	if !first || !firstOff {
		t.Fatalf("first message: received %v, off %v; want the current standing, off", first, firstOff)
	}
	if !second || stream.Msg().GetStanding().GetOn() == nil {
		t.Fatalf("second message: received %v, standing %v; want the change, on", second, stream.Msg().GetStanding())
	}
}

func TestServerShutdownEndsAStandingWatchInFlight(t *testing.T) {
	// Arrange
	controller := &wififake.Controller{}
	controller.Topic().Publish(wififake.Standing(false))
	socket, srv := served(t, controller, dlog.NewTestLogger())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := dialRPC(socket).WatchStanding(ctx, connect.NewRequest(&persistentwifiv1.WatchStandingRequest{}))
	if err != nil {
		t.Fatalf("WatchStanding() error = %v", err)
	}
	defer func() { cancel(); _ = stream.Close() }()
	if !stream.Receive() {
		t.Fatalf("the watch served no standing: %v", stream.Err())
	}

	// Act
	shutdown := make(chan error, 1)
	go func() { shutdown <- srv.Shutdown(context.Background()) }()
	ended := !stream.Receive()

	// Assert
	if !ended {
		t.Fatal("the watch was told another standing instead of ending")
	}
	if err := <-shutdown; err != nil {
		t.Fatalf("Shutdown() error = %v", err)
	}
}

// awaitPeers waits, on the set's own change signal, until pred holds of its
// pids, or fails the test when ctx ends first.
func awaitPeers(t *testing.T, ctx context.Context, peers *Peers, what string, pred func([]int) bool) {
	t.Helper()
	for {
		changed := peers.Changed()
		if pred(peers.PIDs()) {
			return
		}
		select {
		case <-changed:
		case <-ctx.Done():
			t.Fatalf("never saw %s; the peers were %v", what, peers.PIDs())
		}
	}
}

func TestServerHoldsTheKernelRecordedPidOfEveryConnectedPeerWhileItsConnectionLives(t *testing.T) {
	// Arrange: a server whose peer set we watch, and a client of this process.
	peers := NewPeers()
	ln, err := net.Listen("unix", filepath.Join(shortDir(t), "p.sock"))
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := NewServer(&wififake.Controller{Response: &persistentwifiv1.UpdatePersistentWifiModeResponse{}}, dlog.NewTestLogger(), peers)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	transport := h2cclient.UnixTransport(ln.Addr().String(), nil)
	rpc := persistentwifiv1connect.NewPersistentWifiClient(&http.Client{Transport: transport}, "http://persistent-wifi.uds")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Act: one call opens the connection.
	if _, err := rpc.UpdateMode(ctx, connect.NewRequest(&persistentwifiv1.UpdateModeRequest{Request: wififake.TurnOn()})); err != nil {
		t.Fatalf("UpdateMode() error = %v", err)
	}

	// Assert: this process is the connected peer, until its connection ends.
	awaitPeers(t, ctx, peers, "this process connected", func(p []int) bool { return len(p) == 1 && p[0] == os.Getpid() })
	transport.CloseIdleConnections()
	awaitPeers(t, ctx, peers, "the peer gone once its connection ended", func(p []int) bool { return len(p) == 0 })
}

func TestServerRefusesAConnectionWhosePeerPidCannotBeReadAndRecordsIt(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	peers := NewPeers()
	ln, err := net.Listen("unix", filepath.Join(shortDir(t), "q.sock"))
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := NewServer(&wififake.Controller{}, log, peers)
	srv.peerPID = func(net.Conn) (int, error) { return 0, errors.New("the kernel names no peer") }
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	rpc := dialRPC(ln.Addr().String())

	// Act
	_, err = rpc.UpdateMode(context.Background(), connect.NewRequest(&persistentwifiv1.UpdateModeRequest{Request: wififake.TurnOn()}))

	// Assert
	if err == nil {
		t.Fatal("UpdateMode() was served over a connection whose peer is unnamed")
	}
	if got := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opServe}); len(got) == 0 {
		t.Fatalf("ERROR records = %+v, want the refused connection recorded", got)
	}
	if pids := peers.PIDs(); len(pids) != 0 {
		t.Fatalf("peers = %v, want none held for a refused connection", pids)
	}
}

func TestServerRefusesAStandingWatchAskedWhileItDrains(t *testing.T) {
	// Arrange: a server that has begun to drain, its listener still accepting.
	controller := &wififake.Controller{}
	controller.Topic().Publish(wififake.Standing(false))
	socket, srv := served(t, controller, dlog.NewTestLogger())
	srv.h2c.BeginDrain()

	// Act
	ctx, cancel := context.WithCancel(context.Background())
	stream, err := dialRPC(socket).WatchStanding(ctx, connect.NewRequest(&persistentwifiv1.WatchStandingRequest{}))
	if err != nil {
		t.Fatalf("WatchStanding() error = %v", err)
	}
	defer func() { cancel(); _ = stream.Close() }()
	received := stream.Receive()

	// Assert: an answer from the service, Unavailable, and no standing.
	var cerr *connect.Error
	if received || !errors.As(stream.Err(), &cerr) || cerr.Code() != connect.CodeUnavailable {
		t.Fatalf("received %v, error %v; want no standing and an Unavailable refusal", received, stream.Err())
	}
	if len(stream.ResponseHeader()) == 0 {
		t.Fatal("the refusal carried no response headers, so a caller cannot tell it from a failed dial")
	}
}
