package workspaceapi

import (
	"zettel/daemon/internal/dlog"
)

// FoldRequester is who asked for a fold: the rpc it came by, and the request
// id its client sent with it (empty when the client sent none). Every fold's
// records carry it, so a fold that stood sessions down is never anonymous.
type FoldRequester struct {
	RPC       string
	RequestID string
}

// Context is the requester as a fold's records carry it.
func (r FoldRequester) Context() dlog.Context {
	return dlog.Context{"requested_by_rpc": r.RPC, "request_id": r.RequestID}
}
