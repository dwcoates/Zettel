package server

import "connectrpc.com/connect"

// withoutCompression leaves gzip, which Connect offers by default, out of a
// service's handler: no answer is compressed, and a request sent as gzip is
// refused as unimplemented.
//
// EVERY CLIENT OF THIS STORE IS ON THIS MACHINE, at the other end of a unix
// socket, where bytes cost nothing to carry and compressing them costs CPU on
// both ends. A client that asks for nothing still accepts gzip, since that is
// connect-go's and connect-node's default, so the store compressed answers
// nobody wanted compressed. Measured 2026-12-24 on the live store: 24% of all it
// had ever allocated, 18 of its 61 MB of live heap and 4.4% of its CPU time. No
// client compresses what it sends, which is every client library's default.
func withoutCompression() connect.HandlerOption {
	return connect.WithCompression("gzip", nil, nil)
}
