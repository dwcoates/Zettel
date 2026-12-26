package watcherrpc

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"connectrpc.com/connect"

	watcherv1 "zettel/proto/watcher/v1"
	"zettel/proto/watcher/v1/watcherv1connect"

	"zettel/services/watcher/watcherfixture"
	"zettel/shared/dlog"
	"zettel/shared/heldlistenertest"
	"zettel/shared/tempdirs/tempdirstest"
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

// served starts the service's own server over HANDLER on a held unix socket.
func served(t *testing.T, handler watcherv1connect.WatcherHandler) (string, *heldlistenertest.Listener, *watcherfixture.Server) {
	t.Helper()
	held := heldlistenertest.Listen(t, filepath.Join(tempdirstest.ShortDir(t, "wt"), "w.sock"))
	srv := watcherfixture.NewServer(handler, dlog.NewTestLogger())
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
	next := watcherfixture.NewServer(statusHandler{subscriptions: 2}, dlog.NewTestLogger())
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
