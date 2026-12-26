// Package h2cclienttest is an h2c transport whose dials a test refuses, so a
// client's answer to a dial failure is tested without provoking a real one.
package h2cclienttest

import (
	"context"
	"net"
	"net/http"
	"os"
	"sync/atomic"

	"zettel/daemon/internal/h2cclient"
)

// RefusedDials answers an http.Client whose first REFUSALS dials of the unix
// socket fail with CAUSE, as a refused socket(2) does, and whose later dials
// connect. The func it answers closes its idle connections.
func RefusedDials(socket string, refusals int64, cause error) (*http.Client, func()) {
	var dials atomic.Int64
	transport := h2cclient.DialTransport(func(ctx context.Context) (net.Conn, error) {
		if dials.Add(1) <= refusals {
			return nil, &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("socket", cause)}
		}
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	})
	return &http.Client{Transport: transport}, transport.CloseIdleConnections
}
