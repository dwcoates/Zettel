// The daemon's client of the persistent-wifi service
// (persistentwifi.v1.PersistentWifi), whose server the service holds
// (src/services/wifi/internal/wifirpc). The daemon passes the topbar's mode
// change through to it and follows the standing it publishes.
package wifirpc

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"connectrpc.com/connect"

	persistentwifiv1 "zettel/proto/persistentwifi/v1"
	"zettel/proto/persistentwifi/v1/persistentwifiv1connect"

	"zettel/logging/clock"
	"zettel/shared/dlog"
	"zettel/shared/h2cclient"
	"zettel/shared/publish"
	"zettel/shared/servicewatch"
)

// EnvSocket overrides the service socket's default path (the service's own
// constant, the wifi service's wifirpc.EnvSocket, spells the same name): the
// daemon's --wifi-socket beats it. It is stated here too so the daemon's
// closure never imports the service.
const EnvSocket = "ZETTEL_PERSISTENT_WIFI_SOCKET"

// SocketFile names the service's socket among Zettel's (zettelhome.Home.Socket),
// as the service's own SocketFile does.
const SocketFile = "persistent-wifi.sock"

// Operations the client's records carry.
const (
	opClientUpdate = "daemon.wifirpc.client.update"
	opClientWatch  = "daemon.wifirpc.client.watch"
)

// ErrUnavailable is a call that never reached the service or never came
// back: the service is down, restarting, or its socket is absent.
var ErrUnavailable = errors.New("wifirpc: the persistent-wifi service is unavailable")

// Deps are the client's collaborators.
type Deps struct {
	// RPC is the service's Connect client. REQUIRED.
	RPC persistentwifiv1connect.PersistentWifiClient
	// CloseIdle closes the idle connections RPC holds, so the next call dials
	// fresh: a connection that ended is never reused, since the service behind
	// it may be the one that is going away (Dial answers it). REQUIRED.
	CloseIdle func()
	// Log is the daemon's canonical logger. REQUIRED.
	Log dlog.Logger
	// OnStanding is handed every standing the service publishes, and every
	// service-unreachable standing the client publishes in its place, after
	// the client's own topic holds it: the topbar takes the standing through
	// it and the views follow its quiet state. REQUIRED.
	OnStanding func(*persistentwifiv1.PersistentWifiState)
	// Clock times the watch's waits (servicewatch.Watch.Clock). REQUIRED.
	Clock clock.Source
}

// Client is the daemon's view of the persistent-wifi service: the mode change
// passes through to it, and the standing it publishes is followed.
//
// THE DAEMON NEVER HOLDS A STANDING THE SERVICE DID NOT SERVE ON THE
// CONNECTION IT HOLDS. The client publishes a service-unreachable standing
// (zettel.v1.PersistentWifiState.service_unreachable) from its start (Start)
// until the first connection serves, and the moment a connection that served
// ends, before reopening, so the chip and the views never show a standing
// from before a restart or a crash. Nothing holds the machine quiet while the
// service is unreachable, so the unreachable standing carries no quiet state
// and the daemon's views lift.
//
// The watch is followed as every service's is (servicewatch). The daemon dials
// only after its boot's standalone step has ensured the service's socket holder
// (cmd/zettel gates the loop), so the one dial that finds no socket is a holder
// that could not be installed. A connection the service serves nothing on within
// servicewatch.FirstBound is recorded at ERROR once and kept, still unreachable.
type Client struct {
	rpc        persistentwifiv1connect.PersistentWifiClient
	closeIdle  func()
	log        dlog.Logger
	onStanding func(*persistentwifiv1.PersistentWifiState)
	clock      clock.Source
	topic      publish.Topic[*persistentwifiv1.PersistentWifiState]
}

// New answers a client over deps.
func New(d Deps) (*Client, error) {
	switch {
	case d.RPC == nil:
		return nil, fmt.Errorf("wifirpc: a service client is required")
	case d.CloseIdle == nil:
		return nil, fmt.Errorf("wifirpc: a way to close idle connections is required")
	case d.Log == nil:
		return nil, fmt.Errorf("wifirpc: a logger is required")
	case d.OnStanding == nil:
		return nil, fmt.Errorf("wifirpc: an OnStanding function is required")
	case d.Clock == nil:
		return nil, fmt.Errorf("wifirpc: a clock is required")
	}
	return &Client{rpc: d.RPC, closeIdle: d.CloseIdle, log: d.Log, onStanding: d.OnStanding, clock: d.Clock}, nil
}

// Dial answers a service client over the unix socket at socketPath, and the
// function that closes its idle connections. Nothing is dialed until the first
// call.
func Dial(socketPath string) (persistentwifiv1connect.PersistentWifiClient, func()) {
	transport := h2cclient.UnixTransport(socketPath, nil)
	return persistentwifiv1connect.NewPersistentWifiClient(&http.Client{Transport: transport}, "http://persistent-wifi.uds"), transport.CloseIdleConnections
}

// Topic is the standing the service last published, or the unreachable
// standing that replaced it, replayed to every subscriber (the Emacs
// WatchDaemon streams).
func (c *Client) Topic() *publish.Topic[*persistentwifiv1.PersistentWifiState] { return &c.topic }

// Start publishes the service-unreachable standing, so the boot serves a
// standing without waiting on the service: the first connection that serves
// replaces it.
func (c *Client) Start() {
	c.unreachable("the persistent-wifi service has not answered since this daemon started")
}

// Update passes one validated mode change through to the service and answers
// its response whole. A call that cannot reach the service is recorded and
// answered as ErrUnavailable wrapped in an Unavailable Connect error.
func (c *Client) Update(ctx context.Context, req *persistentwifiv1.UpdatePersistentWifiModeRequest) (*persistentwifiv1.UpdatePersistentWifiModeResponse, error) {
	resp, err := c.rpc.UpdateMode(ctx, connect.NewRequest(&persistentwifiv1.UpdateModeRequest{Request: req}))
	if err != nil {
		c.log.Error(opClientUpdate, "the persistent-wifi service could not change the mode", dlog.Context{"cause": err.Error(), "code": connect.CodeOf(err).String()})
		return nil, connect.NewError(connect.CodeUnavailable, fmt.Errorf("%w: %v", ErrUnavailable, err))
	}
	return resp.Msg.GetResponse(), nil
}

// Run follows the service's standing until ctx ends, and ends with an error when
// a connection never reached the service (servicewatch.Watch.Follow).
func (c *Client) Run(ctx context.Context) error {
	return servicewatch.Watch[persistentwifiv1.WatchStandingResponse]{
		Name:      "the persistent-wifi service's standing watch",
		Open:      servicewatch.Opening(c.rpc.WatchStanding),
		CloseIdle: c.closeIdle,
		Take:      func(msg *persistentwifiv1.WatchStandingResponse) { c.take(msg.GetStanding()) },
		Ended: func(end servicewatch.End) {
			if end.Reached() {
				c.unreachable("the persistent-wifi service's standing watch ended: " + end.Cause())
			}
		},
		FirstBound:  servicewatch.FirstBound,
		Unavailable: ErrUnavailable,
		Clock:       c.clock, Log: c.log, Operation: opClientWatch,
	}.Follow(ctx)
}

// unreachable publishes the service-unreachable standing, with detail.
func (c *Client) unreachable(detail string) {
	c.take(&persistentwifiv1.PersistentWifiState{
		ServiceUnreachable: &persistentwifiv1.PersistentWifiServiceUnreachable{Detail: detail},
	})
}

// take publishes one standing and hands it to the receiver.
func (c *Client) take(standing *persistentwifiv1.PersistentWifiState) {
	c.topic.Publish(standing)
	c.onStanding(standing)
}
