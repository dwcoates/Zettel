package daemonpeers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	rmv1 "zettel/proto/resourcemanager/v1"
	"zettel/proto/resourcemanager/v1/resourcemanagerv1connect"
)

// askBound bounds an answered ask in these tests: a loopback unary to an idle
// server, which CallBound's measurement puts under 85ms at its worst.
const askBound = CallBound

// peer is a daemon answering HostProcesses with ANSWER, and its address.
func peer(t *testing.T, answer func(context.Context, *connect.Request[rmv1.HostProcessesRequest]) (*connect.Response[rmv1.HostProcessesResponse], error)) string {
	t.Helper()
	procedure := resourcemanagerv1connect.ResourceManagerHostHostProcessesProcedure
	mux := http.NewServeMux()
	mux.Handle(procedure, connect.NewUnaryHandler(procedure, answer))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func ask(address string, bound time.Duration, marks ...string) (*rmv1.HostProcessesResponse, error) {
	return Ask[rmv1.HostProcessesRequest, rmv1.HostProcessesResponse](context.Background(), http.DefaultClient, address,
		resourcemanagerv1connect.ResourceManagerHostHostProcessesProcedure, bound, &rmv1.HostProcessesRequest{}, marks...)
}

func TestAskMarksTheCallAsAnotherDaemons(t *testing.T) {
	// Arrange
	headers := make(chan http.Header, 1)
	address := peer(t, func(_ context.Context, req *connect.Request[rmv1.HostProcessesRequest]) (*connect.Response[rmv1.HostProcessesResponse], error) {
		headers <- req.Header()
		return connect.NewResponse(&rmv1.HostProcessesResponse{DaemonPid: 7}), nil
	})

	// Act
	resp, err := ask(address, askBound, "Zettel-Mark")

	// Assert
	if err != nil || resp.GetDaemonPid() != 7 {
		t.Fatalf("Ask = %v, %v; want the peer's answer", resp, err)
	}
	if got := <-headers; got.Get(ForwardedHeader) != "1" || got.Get("Zettel-Mark") != "1" {
		t.Fatalf("headers = %v, want the call marked forwarded and with its own mark", got)
	}
}

func TestAskAnswersThePeersError(t *testing.T) {
	// Arrange
	address := peer(t, func(context.Context, *connect.Request[rmv1.HostProcessesRequest]) (*connect.Response[rmv1.HostProcessesResponse], error) {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("not now"))
	})

	// Act
	resp, err := ask(address, askBound)

	// Assert
	if resp != nil || connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("Ask = %v, %v; want the peer's failed_precondition", resp, err)
	}
}

func TestAskEndsAtItsBound(t *testing.T) {
	// Arrange: a peer that answers only once its caller has left.
	address := peer(t, func(ctx context.Context, _ *connect.Request[rmv1.HostProcessesRequest]) (*connect.Response[rmv1.HostProcessesResponse], error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})

	// Act
	_, err := ask(address, time.Millisecond)

	// Assert
	if connect.CodeOf(err) != connect.CodeDeadlineExceeded {
		t.Fatalf("Ask = %v, want its bound's end", err)
	}
}
