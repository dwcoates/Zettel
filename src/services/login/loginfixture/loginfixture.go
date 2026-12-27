// Package loginfixture hands the Login service's server to the tests of its
// client (src/daemon/internal/loginrpc), so the client is driven against the real
// server. Only tests import it.
package loginfixture

import (
	"zettel/services/login/internal/loginpty"
	"zettel/services/login/internal/loginrpc"
)

// The service's types a client test names.
type (
	Server  = loginrpc.Server
	Flows   = loginrpc.Flows
	Manager = loginpty.Manager
	Output  = loginpty.Output
	Resize  = loginpty.Resize
)

// ErrNoSession is the pty manager's answer for an account root with no flow.
var ErrNoSession = loginpty.ErrNoSession

// NewServer and NewFlows are the service's own constructors.
var (
	NewServer = loginrpc.NewServer
	NewFlows  = loginrpc.NewFlows
)
