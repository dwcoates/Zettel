package resourcesclient

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	rmv1 "zettel/proto/resourcemanager/v1"
	"zettel/proto/resourcemanager/v1/resourcemanagerv1connect"

	"zettel/daemon/internal/daemonpeers"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

type standing struct {
	pid int
	ok  bool
}

func (s standing) EmacsPID() (int, bool) { return s.pid, s.ok }

type pages map[int]ids.WorkspaceID

func (p pages) Processes() map[int]ids.WorkspaceID { return p }

func TestHostProcessesAnswersTheDaemonAndItsEmacs(t *testing.T) {
	for _, tc := range []struct {
		name  string
		emacs standing
		pages pages
		want  *rmv1.HostProcessesResponse
	}{
		{"an Emacs stands", standing{pid: 20, ok: true}, nil, &rmv1.HostProcessesResponse{DaemonPid: 10, EmacsStanding: true, EmacsPid: 20}},
		{"no Emacs stands", standing{}, nil, &rmv1.HostProcessesResponse{DaemonPid: 10}},
		{"page views name their processes, ordered by pid", standing{}, pages{57: "ws-b", 41: "ws-a"}, &rmv1.HostProcessesResponse{DaemonPid: 10,
			PageProcesses: []*rmv1.HostPageProcess{{Pid: 41, Workspace: "ws-a"}, {Pid: 57, Workspace: "ws-b"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := Host{Self: 10, Emacs: tc.emacs, Pages: tc.pages, Peers: peers(nil)}

			// Act
			resp, err := h.HostProcesses(context.Background(), connect.NewRequest(&rmv1.HostProcessesRequest{}))

			// Assert
			if err != nil || !proto.Equal(resp.Msg, tc.want) {
				t.Fatalf("HostProcesses = (%v, %v), want %v", resp, err, tc.want)
			}
		})
	}
}

type peers []string

func (p peers) Addresses() []string { return p }

// servedHost is another daemon's private address, serving HOST until the test
// ends.
func servedHost(t *testing.T, host resourcemanagerv1connect.ResourceManagerHostHandler) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle(resourcemanagerv1connect.NewResourceManagerHostHandler(host))
	daemon := httptest.NewServer(mux)
	t.Cleanup(daemon.Close)
	return strings.TrimPrefix(daemon.URL, "http://")
}

// refusedAddress is an address nothing listens on.
func refusedAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}

// failingHost fails every HostProcesses, after ON runs.
type failingHost struct{ on func() }

func (f failingHost) HostProcesses(context.Context, *connect.Request[rmv1.HostProcessesRequest]) (*connect.Response[rmv1.HostProcessesResponse], error) {
	f.on()
	return nil, connect.NewError(connect.CodeInternal, errors.New("the table is broken"))
}

func pageProcesses(pages ...*rmv1.HostPageProcess) *rmv1.HostProcessesResponse {
	return &rmv1.HostProcessesResponse{DaemonPid: 10, PageProcesses: pages}
}

func TestHostProcessesNamesThePagesEveryLiveDaemonHolds(t *testing.T) {
	// Arrange: the elder still holds a page here since moved (57).
	elder := servedHost(t, Host{Self: 11, Emacs: standing{}, Pages: pages{41: "ws-a", 57: "ws-old"}, Peers: peers(nil)})
	h := Host{Self: 10, Emacs: standing{}, Pages: pages{57: "ws-b"}, Peers: peers{elder}, Dial: http.DefaultClient, Log: dlog.NewTestLogger()}

	// Act
	resp, err := h.HostProcesses(context.Background(), connect.NewRequest(&rmv1.HostProcessesRequest{}))

	// Assert
	want := pageProcesses(&rmv1.HostPageProcess{Pid: 41, Workspace: "ws-a"}, &rmv1.HostPageProcess{Pid: 57, Workspace: "ws-b"})
	if err != nil || !proto.Equal(resp.Msg, want) {
		t.Fatalf("HostProcesses = (%v, %v), want %v", resp, err, want)
	}
}

func TestHostProcessesAnswersAnotherDaemonFromItsOwnTableAlone(t *testing.T) {
	// Arrange
	elder := servedHost(t, Host{Self: 11, Emacs: standing{}, Pages: pages{41: "ws-a"}, Peers: peers(nil)})
	h := Host{Self: 10, Emacs: standing{}, Pages: pages{57: "ws-b"}, Peers: peers{elder}, Dial: http.DefaultClient, Log: dlog.NewTestLogger()}
	req := connect.NewRequest(&rmv1.HostProcessesRequest{})
	req.Header().Set(daemonpeers.ForwardedHeader, "1")

	// Act
	resp, err := h.HostProcesses(context.Background(), req)

	// Assert
	want := pageProcesses(&rmv1.HostPageProcess{Pid: 57, Workspace: "ws-b"})
	if err != nil || !proto.Equal(resp.Msg, want) {
		t.Fatalf("HostProcesses = (%v, %v), want %v", resp, err, want)
	}
}

func TestADaemonThatAnswersNoPagesIsRecordedAndLeftOut(t *testing.T) {
	cases := []struct {
		name  string
		level string
		// daemon is the address asked; cancel ends the caller.
		daemon func(t *testing.T, cancel context.CancelFunc) string
	}{
		{name: "one that no longer runs", level: "debug", daemon: func(t *testing.T, _ context.CancelFunc) string { return refusedAddress(t) }},
		{name: "one that fails", level: "error", daemon: func(t *testing.T, _ context.CancelFunc) string {
			return servedHost(t, failingHost{on: func() {}})
		}},
		{name: "one whose asker's own caller left", level: "info", daemon: func(t *testing.T, cancel context.CancelFunc) string {
			return servedHost(t, failingHost{on: cancel})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			log := dlog.NewTestLogger()
			address := tc.daemon(t, cancel)
			h := Host{Self: 10, Emacs: standing{}, Pages: pages{57: "ws-b"}, Peers: peers{address}, Dial: http.DefaultClient, Log: log}

			// Act
			resp, err := h.HostProcesses(ctx, connect.NewRequest(&rmv1.HostProcessesRequest{}))

			// Assert
			want := pageProcesses(&rmv1.HostPageProcess{Pid: 57, Workspace: "ws-b"})
			if err != nil || !proto.Equal(resp.Msg, want) {
				t.Fatalf("HostProcesses = (%v, %v), want this daemon's own pages", resp, err)
			}
			logged := log.Records()
			if len(logged) != 1 || logged[0].Level != tc.level || logged[0].Operation != opHostProcesses || logged[0].Context["target"] != address {
				t.Fatalf("records = %+v, want one at %s naming the daemon asked", logged, tc.level)
			}
		})
	}
}
