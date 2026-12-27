// Package watcherfixture hands the Watcher service's server to the tests of its
// client (src/daemon/internal/watcherrpc), so the client is driven against the real
// server. Only tests import it.
package watcherfixture

import "zettel/services/watcher/internal/watcherrpc"

// Server is the service's server.
type Server = watcherrpc.Server

// NewServer is the service's own constructor.
var NewServer = watcherrpc.NewServer
