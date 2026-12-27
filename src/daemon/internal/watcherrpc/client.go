// The daemon's client of the Watcher service (watcher.v1.Watcher), whose server
// the service holds (src/services/watcher/internal/watcherrpc). The service's
// socket is a socket holder's (com.zettel.sockethold.watcher), so a call made
// while the service restarts queues until it accepts.
package watcherrpc

import (
	"net/http"

	"zettel/proto/watcher/v1/watcherv1connect"

	"zettel/shared/h2cclient"
)

// EnvSocket overrides the service socket's default path (the service's own
// constant spells the same name): the daemon's --watcher-socket beats it. It is
// stated here too so the daemon's closure never imports the service.
const EnvSocket = "ZETTEL_WATCHER_SOCKET"

// Dial answers the daemon's client of the service on its socket, and the
// function that closes its idle connections.
func Dial(socketPath string) (watcherv1connect.WatcherClient, func()) {
	transport := h2cclient.UnixTransport(socketPath, nil)
	return watcherv1connect.NewWatcherClient(&http.Client{Transport: transport}, "http://watcher.uds"), transport.CloseIdleConnections
}
