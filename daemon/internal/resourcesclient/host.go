package resourcesclient

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"syscall"

	"connectrpc.com/connect"

	rmv1 "zettel/proto/resourcemanager/v1"
	"zettel/proto/resourcemanager/v1/resourcemanagerv1connect"

	"zettel/daemon/internal/daemonpeers"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/logging/clock"
)

// Emacs answers the pid of the Emacs whose WatchDaemon stream stands
// (runtimemetrics.Surface.EmacsPID).
type Emacs interface {
	EmacsPID() (int, bool)
}

// Pages answers the workspace of every page view whose web content process
// Emacs reported, by pid (pageheld.Table).
type Pages interface {
	Processes() map[int]ids.WorkspaceID
}

// Peers answers the private address of every other live daemon of this state
// root (daemonpeers.Peers).
type Peers interface {
	Addresses() []string
}

// Host serves resourcemanager.v1.ResourceManagerHost, the daemon's one verb
// for the Resource Manager: the daemon's own pid, its standing Emacs, and
// each page view's web content process.
type Host struct {
	// Self is this daemon's pid.
	Self  int
	Emacs Emacs
	Pages Pages
	// Peers are the other live daemons, each of which holds what Emacs
	// reported of the pages of the workspaces it serves.
	Peers Peers
	// Dial is the client another daemon is asked on: h2c to its private
	// address.
	Dial *http.Client
	Log  dlog.Logger
}

var _ resourcemanagerv1connect.ResourceManagerHostHandler = Host{}

// opHostProcesses is the operation HostProcesses's records carry.
const opHostProcesses = "daemon.resourcesclient.host_processes"

// HostProcesses answers the daemon's pid, its standing Emacs and each page
// view's process, ordered by pid.
//
// EVERY LIVE DAEMON'S PAGES ARE IN THE ONE ANSWER. Emacs reports a page to the
// daemon serving its workspace, and during a handover that is an older daemon
// for each workspace still busy there, so this daemon asks the others. A call
// another daemon made is answered from this one's own table. A daemon that is
// gone holds no page; one that fails is recorded at ERROR and its pages are
// left out of this answer.
func (h Host) HostProcesses(ctx context.Context, req *connect.Request[rmv1.HostProcessesRequest]) (*connect.Response[rmv1.HostProcessesResponse], error) {
	resp := &rmv1.HostProcessesResponse{DaemonPid: int64(h.Self)}
	if pid, standing := h.Emacs.EmacsPID(); standing {
		resp.EmacsStanding, resp.EmacsPid = true, int64(pid)
	}
	pages := map[uint32]string{}
	if req.Header().Get(daemonpeers.ForwardedHeader) == "" {
		for _, address := range h.Peers.Addresses() {
			for _, page := range h.peerPages(ctx, address) {
				pages[page.GetPid()] = page.GetWorkspace()
			}
		}
	}
	// THIS DAEMON'S OWN REPORT WINS a pid both name: a page's process is
	// reported here once its workspace moved here.
	for pid, ws := range h.Pages.Processes() {
		pages[uint32(pid)] = string(ws)
	}
	for _, pid := range slices.Sorted(maps.Keys(pages)) {
		resp.PageProcesses = append(resp.PageProcesses, &rmv1.HostPageProcess{Pid: pid, Workspace: pages[pid]})
	}
	return connect.NewResponse(resp), nil
}

// peerPages asks the daemon at ADDRESS for the page processes it holds.
func (h Host) peerPages(caller context.Context, address string) []*rmv1.HostPageProcess {
	ctx, cancel := clock.System{}.WithTimeout(caller, daemonpeers.CallBound)
	defer cancel()
	req := connect.NewRequest(&rmv1.HostProcessesRequest{})
	req.Header().Set(daemonpeers.ForwardedHeader, "1")
	resp, err := resourcemanagerv1connect.NewResourceManagerHostClient(h.Dial, "http://"+address).HostProcesses(ctx, req)
	if err != nil {
		fields := dlog.WithCause(dlog.Context{"target": address, "bound": daemonpeers.CallBound.String()}, err)
		switch {
		case errors.Is(err, syscall.ECONNREFUSED):
			h.Log.Debug(opHostProcesses, "a daemon to ask for its pages' processes no longer runs", fields)
		case caller.Err() != nil:
			h.Log.Info(opHostProcesses, "the caller left before another daemon answered its pages' processes", fields)
		default:
			h.Log.Error(opHostProcesses, "another daemon did not answer its pages' processes; they are left out of this answer", fields)
		}
		return nil
	}
	return resp.Msg.GetPageProcesses()
}
