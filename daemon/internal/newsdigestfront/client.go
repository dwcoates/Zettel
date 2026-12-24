// Package newsdigestfront is the daemon's side of the news digest service
// (cmd/zettel-newsdigest, newsdigest.v1.NewsDigest): a PASSTHROUGH. The
// daemon holds no digest logic. It follows the service's standing digest and
// translates it into the frontends' own message (frontend.v1.NewsDigestOverlay
// inside zettel.v1.NewsDigestStanding), and passes the dismissal, the refresh
// and the redisplay through, each translated one to one. The service imports no
// core proto; every translation is here, and every one has a unit test.
package newsdigestfront

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"connectrpc.com/connect"

	newsdigestv1 "zettel/proto/newsdigest/v1"
	"zettel/proto/newsdigest/v1/newsdigestv1connect"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/h2cclient"
	"zettel/daemon/internal/publish"
	"zettel/daemon/internal/servicewatch"
	"zettel/logging/clock"
)

// EnvSocket overrides the service socket's default path (the service's own
// constant, newsdigestrpc.EnvSocket, spells the same name): the daemon's
// --newsdigest-socket beats it. It is stated here too so the daemon's closure
// never imports the service's server.
const EnvSocket = "ZETTEL_NEWS_DIGEST_SOCKET"

// Operations the client's records carry.
const (
	opDismiss   = "daemon.newsdigestfront.dismiss"
	opRefresh   = "daemon.newsdigestfront.refresh"
	opRedisplay = "daemon.newsdigestfront.redisplay"
	opWatch     = "daemon.newsdigestfront.watch"
)

// ErrUnavailable is a call that never reached the service or never came back:
// the service is down, restarting, or its socket is absent.
var ErrUnavailable = errors.New("newsdigestfront: the news digest service is unavailable")

// Deps are the client's collaborators.
type Deps struct {
	// RPC is the service's Connect client. REQUIRED.
	RPC newsdigestv1connect.NewsDigestClient
	// CloseIdle closes the idle connections RPC holds, so the next call dials
	// fresh: a connection that ended is never reused, since the service behind
	// it may be the one that is going away (Dial answers it). REQUIRED.
	CloseIdle func()
	// Log is the daemon's canonical logger. REQUIRED.
	Log dlog.Logger
	// Clock times the watch's waits (servicewatch.Watch.Clock). REQUIRED.
	Clock clock.Source
	// SDKVersion answers the Agent SDK version Zettel runs, as the shim
	// last reported it; false when none has. The service does not know it, so
	// the daemon states it on every digest it translates. REQUIRED.
	SDKVersion func() (string, bool)
}

// Client is the daemon's view of the news digest service.
//
// THE DAEMON NEVER DRAWS A DIGEST THE SERVICE DID NOT SERVE ON THE CONNECTION IT
// HOLDS. The client publishes no standing until the first connection serves,
// and the moment a connection that served ends, before reopening, it publishes
// that none stands and records the service's absence at ERROR, so the webviews
// never keep drawing a digest of a service that is gone. Each reopened
// connection begins with the service's current standing, so the digest returns
// the moment the service does.
//
// The watch is followed as every service's is (servicewatch).
type Client struct {
	rpc        newsdigestv1connect.NewsDigestClient
	closeIdle  func()
	log        dlog.Logger
	clock      clock.Source
	sdkVersion func() (string, bool)
	topic      publish.Topic[*zettelv1.NewsDigestStanding]
}

// New answers a client over deps.
func New(d Deps) (*Client, error) {
	switch {
	case d.RPC == nil:
		return nil, errors.New("newsdigestfront: a service client is required")
	case d.CloseIdle == nil:
		return nil, errors.New("newsdigestfront: a way to close idle connections is required")
	case d.Log == nil:
		return nil, errors.New("newsdigestfront: a logger is required")
	case d.Clock == nil:
		return nil, errors.New("newsdigestfront: a clock is required")
	case d.SDKVersion == nil:
		return nil, errors.New("newsdigestfront: an SDK version answer is required")
	}
	return &Client{rpc: d.RPC, closeIdle: d.CloseIdle, log: d.Log, clock: d.Clock, sdkVersion: d.SDKVersion}, nil
}

// Dial answers a service client over the unix socket at socketPath, and the
// function that closes its idle connections. Nothing is dialed until the first
// call.
func Dial(socketPath string) (newsdigestv1connect.NewsDigestClient, func()) {
	transport := h2cclient.UnixTransport(socketPath, nil)
	return newsdigestv1connect.NewNewsDigestClient(&http.Client{Transport: transport}, "http://news-digest.uds"), transport.CloseIdleConnections
}

// Topic is the standing the service last published, translated, replayed to
// every subscriber (the Emacs WatchDaemon streams).
func (c *Client) Topic() *publish.Topic[*zettelv1.NewsDigestStanding] { return &c.topic }

// Dismiss passes the dismissal through. A call that cannot reach the service
// is recorded and answered as ErrUnavailable.
func (c *Client) Dismiss(ctx context.Context, req *zettelv1.DismissNewsDigestRequest) (*zettelv1.DismissNewsDigestResponse, error) {
	resp, err := c.rpc.DismissDigest(ctx, connect.NewRequest(dismissToService(req)))
	if err != nil {
		return nil, c.unavailable(opDismiss, err)
	}
	out, err := dismissToFrontend(resp.Msg)
	if err != nil {
		c.log.Error(opDismiss, "the news digest service's answer was a failure", dlog.Context{"cause": err.Error()})
	}
	return out, err
}

// Refresh passes the refresh through.
func (c *Client) Refresh(ctx context.Context) (*zettelv1.RefreshNewsDigestResponse, error) {
	resp, err := c.rpc.RefreshDigest(ctx, connect.NewRequest(&newsdigestv1.RefreshDigestRequest{}))
	if err != nil {
		return nil, c.unavailable(opRefresh, err)
	}
	out, err := refreshToFrontend(resp.Msg)
	if err != nil {
		c.log.Error(opRefresh, "the news digest service's answer was a failure", dlog.Context{"cause": err.Error()})
	}
	return out, err
}

// Redisplay passes a full Emacs restart's redisplay through. The standing it
// may stand again reaches the webviews through the watch, not through this
// answer.
func (c *Client) Redisplay(ctx context.Context) error {
	resp, err := c.rpc.RedisplayDigest(ctx, connect.NewRequest(&newsdigestv1.RedisplayDigestRequest{}))
	if err != nil {
		return c.unavailable(opRedisplay, err)
	}
	if err := redisplayResult(resp.Msg); err != nil {
		c.log.Error(opRedisplay, "the news digest service's redisplay answer was a failure", dlog.Context{"cause": err.Error()})
		return err
	}
	return nil
}

// unavailable records a call that never reached the service and answers it as
// ErrUnavailable wrapped in an Unavailable Connect error.
func (c *Client) unavailable(op string, err error) error {
	c.log.Error(op, "the news digest service could not be reached", dlog.Context{
		"cause": err.Error(), "code": connect.CodeOf(err).String()})
	return connect.NewError(connect.CodeUnavailable, fmt.Errorf("%w: %v", ErrUnavailable, err))
}

// Run follows the service's standing until ctx ends, and ends with an error when
// a connection never reached the service (servicewatch.Watch.Follow).
func (c *Client) Run(ctx context.Context) error {
	return servicewatch.Watch[newsdigestv1.WatchDigestResponse]{
		Name:      "the news digest service's watch",
		Open:      servicewatch.Opening(c.rpc.WatchDigest),
		CloseIdle: c.closeIdle,
		Take:      c.take,
		Ended: func(end servicewatch.End) {
			if end.Reached() {
				c.topic.Publish(noneStanding())
			}
		},
		FirstBound:  servicewatch.FirstBound,
		Unavailable: ErrUnavailable,
		Clock:       c.clock, Log: c.log, Operation: opWatch,
	}.Follow(ctx)
}

// take translates and publishes one standing.
func (c *Client) take(msg *newsdigestv1.WatchDigestResponse) {
	version, _ := c.sdkVersion()
	standing, err := standingToFrontend(msg, version)
	if err != nil {
		c.log.Error(opWatch, "the news digest service served a standing that does not translate; it is not drawn", dlog.Context{"cause": err.Error()})
		return
	}
	c.topic.Publish(standing)
}
