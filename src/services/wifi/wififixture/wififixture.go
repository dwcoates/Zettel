// Package wififixture hands the persistent-wifi service's server to the tests
// of its client (src/daemon/internal/wifirpc), so the client is driven against the
// real server. Only tests import it.
package wififixture

import (
	"zettel/services/wifi/internal/persistentwifi"
	"zettel/services/wifi/internal/wifirpc"
)

// The environment the integration harness points the service at its fakes with.
const (
	EnvHotspot     = persistentwifi.EnvHotspot
	EnvLid         = persistentwifi.EnvLid
	EnvPowerSource = persistentwifi.EnvPowerSource
)

// The service's types a client test names.
type (
	Server     = wifirpc.Server
	Controller = wifirpc.Controller
)

// NewServer and NewPeers are the service's own constructors.
var (
	NewServer = wifirpc.NewServer
	NewPeers  = wifirpc.NewPeers
)
