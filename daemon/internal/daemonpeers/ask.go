package daemonpeers

import (
	"context"
	"net/http"
	"time"

	"connectrpc.com/connect"

	"zettel/logging/clock"
	"zettel/protohelpers/carry"
)

// Ask makes one unary call this daemon makes of another on its own behalf: MSG
// to the rpc at PROCEDURE of the daemon at ADDRESS, within BOUND. The call is
// marked ForwardedHeader, so that daemon answers it from its own state, and
// with each of MARKS. The error is the call's own: the caller records it.
func Ask[Req, Resp any](ctx context.Context, client *http.Client, address, procedure string, bound time.Duration, msg *Req, marks ...string) (*Resp, error) {
	ctx, cancel := clock.System{}.WithTimeout(ctx, bound)
	defer cancel()
	req := connect.NewRequest(msg)
	req.Header().Set(ForwardedHeader, "1")
	for _, mark := range marks {
		req.Header().Set(mark, "1")
	}
	resp, err := carry.NewClient[Req, Resp](client, "http://"+address+procedure).CallUnary(ctx, req)
	if err != nil {
		return nil, err
	}
	return resp.Msg, nil
}
